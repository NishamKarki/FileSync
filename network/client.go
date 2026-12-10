// Author: Rabindra Neupane

// Peer HTTP calls upload requested blocks, ask for verification, and fetch missing content.
// The caller’s context and per-request deadlines bound work when a peer disappears.

package network

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The shared pooled HTTP transfer client in this section was implemented by Santosh Tripathee.
//
// Reusing HTTP connections avoids repeatedly opening new TCP connections during
// transfers with many chunks and helps prevent ephemeral-port exhaustion.
var transferHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	},
	Timeout: 2 * time.Minute,

	// Transfer requests do not automatically follow redirects to another host.
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// selectTransferClient returns an optional caller-provided HTTP client when
// available, otherwise it falls back to FileSync's shared transfer client.
func selectTransferClient(transferClientClients []*http.Client) *http.Client {
	if len(transferClientClients) > 0 && transferClientClients[0] != nil {
		return transferClientClients[0]
	}

	return transferHTTPClient
}

// StartChunkTransfer begins an incremental transfer with the receiver.
//
// File metadata is validated locally first, then sent to /transfer/start.
// The receiver responds with a TransferPlan containing a transfer ID and the
// exact chunk indexes that still need to be uploaded.
func StartChunkTransfer(
	activeRequestContext context.Context,
	chunkTransferAddr string,
	chunkTransferMeta FileMetadata,
	chunkTransferClients ...*http.Client,
) (*TransferPlan, error) {
	if validateFileError := validateFileMetadata(chunkTransferMeta); validateFileError != nil {
		return nil, validateFileError
	}

	if chunkTransferMeta.ChunkSize > maxChunkSize {
		return nil, fmt.Errorf("chunk size exceeds 16 MiB transfer limit")
	}

	// Serialize the file metadata used by the receiver to compare chunk hashes.
	currentRequestPayload, jsonEncodingError := json.Marshal(chunkTransferMeta)
	if jsonEncodingError != nil {
		return nil, jsonEncodingError
	}

	// Bound transfer negotiation separately from the caller's larger operation.
	activeStartCtx, cancelActiveRequest := context.WithTimeout(activeRequestContext, time.Minute)
	defer cancelActiveRequest()

	var chunkTransferPlan TransferPlan

	activeHTTPClient := selectTransferClient(chunkTransferClients)

	if sendTransferError := sendTransferRequest(
		activeStartCtx,
		activeHTTPClient,
		chunkTransferAddr,
		"/transfer/start",
		"application/json",
		currentRequestPayload,
		&chunkTransferPlan,
	); sendTransferError != nil {
		return nil, sendTransferError
	}

	// A usable transfer plan must contain both an ID and a chunk-index list.
	if chunkTransferPlan.TransferID == "" || chunkTransferPlan.NeededChunks == nil {
		return nil, fmt.Errorf("invalid transfer plan")
	}

	/*
		Validate every chunk index returned by the receiver before using it.
		This rejects out-of-range indexes as well as duplicate requests for the
		same chunk.
	*/
	chunkTransferSeen := make(map[int]bool, len(chunkTransferPlan.NeededChunks))

	for _, currentChunkIndex := range chunkTransferPlan.NeededChunks {
		if currentChunkIndex < 0 ||
			currentChunkIndex >= len(chunkTransferMeta.ChunkHashes) ||
			chunkTransferSeen[currentChunkIndex] {
			return nil, fmt.Errorf("invalid needed chunk index")
		}

		chunkTransferSeen[currentChunkIndex] = true
	}

	return &chunkTransferPlan, nil
}

// httpStatusError preserves an HTTP response status code together with the
// receiver's bounded error message so retry logic can inspect the failure.
type httpStatusError struct {
	StatusCode int
	Message    string
}

// Error implements Go's error interface for HTTP transfer failures.
func (caughtOperationError *httpStatusError) Error() string {
	return caughtOperationError.Message
}

// SendTransferChunk uploads one chunk to an existing staged transfer.
//
// Failed requests are retried up to three times when the error appears
// temporary or the receiver returns one of the retryable HTTP status codes.
func SendTransferChunk(
	activeRequestContext context.Context,
	transferChunkAddr string,
	activeTransferID string,
	activeChunkIndex int,
	activeChunkData []byte,
	transferChunkClients ...*http.Client,
) error {
	transferChunkParams := url.Values{
		"transferId": {activeTransferID},
		"chunkIndex": {fmt.Sprint(activeChunkIndex)},
	}

	transferChunkEndpoint := "/transfer/chunk?" + transferChunkParams.Encode()
	activeHTTPClient := selectTransferClient(transferChunkClients)

	var activeLastErr error

	for transferChunkTry := 0; transferChunkTry < 3; transferChunkTry++ {
		// Give each individual upload attempt a short timeout.
		activeReqCtx, cancelActiveRequest := context.WithTimeout(
			activeRequestContext,
			15*time.Second,
		)

		activeLastErr = sendTransferRequest(
			activeReqCtx,
			activeHTTPClient,
			transferChunkAddr,
			transferChunkEndpoint,
			"application/octet-stream",
			activeChunkData,
			nil,
		)

		cancelActiveRequest()

		if activeLastErr == nil {
			return nil
		}

		/*
			Network failures may be temporary. Server errors can also be retried,
			and Bad Request is included because the receiver may reject a chunk
			during a transient staged-transfer condition.
		*/
		var activeNetErr net.Error
		var activeStatusErr *httpStatusError

		activeCanRetry :=
			errors.As(activeLastErr, &activeNetErr) ||
				(errors.As(activeLastErr, &activeStatusErr) &&
					(activeStatusErr.StatusCode == http.StatusBadRequest ||
						activeStatusErr.StatusCode >= http.StatusInternalServerError))

		if !activeCanRetry || transferChunkTry == 2 {
			if !activeCanRetry {
				return activeLastErr
			}

			break
		}

		// Increase the delay slightly before each retry.
		newTimerBackoff := time.NewTimer(
			time.Duration(transferChunkTry+1) *
				250 *
				time.Millisecond,
		)

		select {
		case <-activeRequestContext.Done():
			newTimerBackoff.Stop()
			return activeRequestContext.Err()

		case <-newTimerBackoff.C:
		}
	}

	return fmt.Errorf(
		"chunk request failed after 3 attempts: %w",
		activeLastErr,
	)
}

// CompleteChunkTransfer tells the receiver that all requested chunks have
// been uploaded and validates its final transfer result.
//
// Conflict and keep-local responses are translated into FileSync's dedicated
// error types so higher-level synchronization logic can handle them normally.
func CompleteChunkTransfer(
	activeRequestContext context.Context,
	chunkTransferAddr string,
	activeTransferID string,
	activeExpectedHash string,
	chunkTransferClients ...*http.Client,
) error {
	chunkTransferBody, jsonEncodingError := json.Marshal(struct {
		TransferID string `json:"transferId"`
	}{
		activeTransferID,
	})

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	// Reconstruction and final verification may take longer than chunk upload.
	activeDoneCtx, cancelActiveRequest := context.WithTimeout(
		activeRequestContext,
		2*time.Minute,
	)
	defer cancelActiveRequest()

	var chunkTransferOutcome TransferCompletion

	activeHTTPClient := selectTransferClient(chunkTransferClients)

	if sendTransferError := sendTransferRequest(
		activeDoneCtx,
		activeHTTPClient,
		chunkTransferAddr,
		"/transfer/complete",
		"application/json",
		chunkTransferBody,
		&chunkTransferOutcome,
	); sendTransferError != nil {
		return sendTransferError
	}

	/*
		A successful completion must refer to the same transfer and confirm the
		expected final file hash. Expected synchronization decisions such as
		keep-local or conflict are returned as their specialized error types.
	*/
	switch {
	case chunkTransferOutcome.TransferID == activeTransferID &&
		!chunkTransferOutcome.Completed &&
		chunkTransferOutcome.KeepLocal:

		return &KeepLocalError{}

	case chunkTransferOutcome.TransferID == activeTransferID &&
		!chunkTransferOutcome.Completed &&
		chunkTransferOutcome.ConflictFile != "":

		return &SyncConflictError{
			ConflictFile: chunkTransferOutcome.ConflictFile,
		}

	case chunkTransferOutcome.TransferID != activeTransferID ||
		!chunkTransferOutcome.Completed ||
		chunkTransferOutcome.FileHash != activeExpectedHash:

		return fmt.Errorf(
			"receiver did not confirm completion",
		)

	default:
		return nil
	}
}

// sendTransferRequest performs a bounded HTTPS POST request to one of
// FileSync's transfer endpoints and optionally decodes a JSON response.
func sendTransferRequest(
	activeRequestContext context.Context,
	activePeerClient *http.Client,
	transferRequestAddr string,
	candidateFilePath string,
	activeContentType string,
	transferRequestBody []byte,
	decodedResponseResult interface{},
) error {
	// Metadata/control requests have a smaller limit than raw chunk uploads.
	maxReqBytes := 8 << 20

	if activeContentType == "application/octet-stream" {
		maxReqBytes = maxChunkSize
	}

	if len(transferRequestBody) > maxReqBytes {
		return fmt.Errorf(
			"transfer request exceeds size limit",
		)
	}

	outboundHTTPRequest, httpRequestError := http.NewRequestWithContext(
		activeRequestContext,
		http.MethodPost,
		"https://"+transferRequestAddr+candidateFilePath,
		bytes.NewReader(transferRequestBody),
	)

	if httpRequestError != nil {
		return httpRequestError
	}

	outboundHTTPRequest.Header.Set(
		"Content-Type",
		activeContentType,
	)

	remoteHTTPResponse, httpRequestError := activePeerClient.Do(outboundHTTPRequest)
	if httpRequestError != nil {
		return fmt.Errorf(
			"transfer request: %w",
			httpRequestError,
		)
	}

	defer remoteHTTPResponse.Body.Close()

	// Preserve receiver error details instead of treating every failure equally.
	if remoteHTTPResponse.StatusCode != http.StatusOK {
		return parseTransferError(remoteHTTPResponse)
	}

	// Chunk-upload requests do not require a response body.
	if decodedResponseResult == nil {
		return nil
	}

	/*
		Bound JSON responses before decoding them so an unexpected peer cannot
		cause the sender to allocate an unlimited amount of response data.
	*/
	rawInputBytes, httpRequestError := io.ReadAll(
		io.LimitReader(
			remoteHTTPResponse.Body,
			(8<<20)+1,
		),
	)

	if httpRequestError != nil {
		return httpRequestError
	}

	if len(rawInputBytes) > 8<<20 {
		return fmt.Errorf(
			"transfer response exceeds size limit",
		)
	}

	// Reject unknown JSON fields rather than silently accepting malformed data.
	newDecoderDec := json.NewDecoder(
		bytes.NewReader(rawInputBytes),
	)

	newDecoderDec.DisallowUnknownFields()

	if payloadDecodingError := newDecoderDec.Decode(decodedResponseResult); payloadDecodingError != nil {
		return payloadDecodingError
	}

	// Transfer responses must contain exactly one JSON value.
	if operationDecodeError := newDecoderDec.Decode(&struct{}{}); operationDecodeError != io.EOF {
		return fmt.Errorf(
			"expected one transfer response",
		)
	}

	return nil
}

// parseTransferError reads a limited amount of error text from a failed
// receiver response and wraps it together with the HTTP status code.
func parseTransferError(
	remoteHTTPResponse *http.Response,
) error {
	const maxErrBytes = 4096

	rawInputBytes, payloadReadError := io.ReadAll(
		io.LimitReader(
			remoteHTTPResponse.Body,
			maxErrBytes+1,
		),
	)

	if payloadReadError != nil {
		return fmt.Errorf(
			"transfer request failed: %s (cannot read receiver error: %v)",
			remoteHTTPResponse.Status,
			payloadReadError,
		)
	}

	// Mark receiver messages that exceeded the local error-text limit.
	transferErrorTruncated := len(rawInputBytes) > maxErrBytes

	if transferErrorTruncated {
		rawInputBytes = rawInputBytes[:maxErrBytes]
	}

	transferErrorMsg := strings.TrimSpace(
		string(rawInputBytes),
	)

	if transferErrorTruncated {
		transferErrorMsg += " [truncated]"
	}

	if transferErrorMsg == "" {
		return &httpStatusError{
			StatusCode: remoteHTTPResponse.StatusCode,
			Message: fmt.Sprintf(
				"transfer request failed: %s",
				remoteHTTPResponse.Status,
			),
		}
	}

	return &httpStatusError{
		StatusCode: remoteHTTPResponse.StatusCode,
		Message: fmt.Sprintf(
			"transfer request failed: %s: %s",
			remoteHTTPResponse.Status,
			transferErrorMsg,
		),
	}
}

// PingDevice queries a peer's /ping endpoint over HTTPS and returns its public
// FileSync identity information and CA fingerprint.
func PingDevice(
	pingDeviceAddr string,
	pingDeviceClients ...*http.Client,
) (*PingResponse, error) {
	var activeHTTPClient *http.Client

	/*
		Use a supplied authenticated client when available. Otherwise create a
		short-lived bootstrap TLS client suitable for the initial peer query.
	*/
	if len(pingDeviceClients) > 0 && pingDeviceClients[0] != nil {
		activeHTTPClient = pingDeviceClients[0]
	} else {
		activeHTTPClient = bootstrapTLSHTTPClient(
			"",
			5*time.Second,
			nil,
		)

		defer activeHTTPClient.CloseIdleConnections()
	}

	remoteHTTPResponse, operationGetError := activeHTTPClient.Get(
		"https://" + pingDeviceAddr + "/ping",
	)

	if operationGetError != nil {
		return nil, operationGetError
	}

	defer remoteHTTPResponse.Body.Close()

	if remoteHTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"device returned status: %s",
			remoteHTTPResponse.Status,
		)
	}

	var pingDevicePing PingResponse

	if payloadDecodingError := json.NewDecoder(
		remoteHTTPResponse.Body,
	).Decode(&pingDevicePing); payloadDecodingError != nil {
		return nil, payloadDecodingError
	}

	return &pingDevicePing, nil
}

// SendFile sends a complete file together with its metadata in a multipart
// request over the selected TLS HTTP client.
//
// This path is used for whole-file transfer/benchmark behavior rather than
// the normal incremental chunk-transfer protocol.
func SendFile(
	activeRequestContext context.Context,
	sendFileAddr string,
	sendFileMeta FileMetadata,
	activeFileData []byte,
	sendFileClients ...*http.Client,
) error {
	if validateFileError := validateFileMetadata(sendFileMeta); validateFileError != nil {
		return validateFileError
	}

	/*
		Construct one multipart payload containing both the serialized transfer
		metadata and the complete file contents.
	*/
	var fileReadBuffer bytes.Buffer

	newWriterMw := multipart.NewWriter(&fileReadBuffer)

	activeMetaJSON, jsonEncodingError := json.Marshal(sendFileMeta)
	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	if writeFieldError := newWriterMw.WriteField(
		"metadata",
		string(activeMetaJSON),
	); writeFieldError != nil {
		return writeFieldError
	}

	formFilePart, jsonEncodingError := newWriterMw.CreateFormFile(
		"file",
		sendFileMeta.FileName,
	)

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	if _, operationWriteError := formFilePart.Write(activeFileData); operationWriteError != nil {
		return operationWriteError
	}

	// Closing the multipart writer adds the final MIME boundary.
	if resourceCloseError := newWriterMw.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	outboundHTTPRequest, jsonEncodingError := http.NewRequestWithContext(
		activeRequestContext,
		http.MethodPost,
		"https://"+sendFileAddr+"/file",
		&fileReadBuffer,
	)

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	outboundHTTPRequest.Header.Set(
		"Content-Type",
		newWriterMw.FormDataContentType(),
	)

	remoteHTTPResponse, jsonEncodingError := selectTransferClient(
		sendFileClients,
	).Do(outboundHTTPRequest)

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	defer remoteHTTPResponse.Body.Close()

	if remoteHTTPResponse.StatusCode != http.StatusOK {
		readAllDetail, _ := io.ReadAll(
			io.LimitReader(
				remoteHTTPResponse.Body,
				4096,
			),
		)

		return fmt.Errorf(
			"whole-file transfer: %s: %s",
			remoteHTTPResponse.Status,
			strings.TrimSpace(
				string(readAllDetail),
			),
		)
	}

	/*
		The receiver still performs its normal verification/conflict processing
		and reports the resulting state through TransferCompletion.
	*/
	var sendFileOutcome TransferCompletion

	if payloadDecodingError := json.NewDecoder(
		io.LimitReader(
			remoteHTTPResponse.Body,
			1<<20,
		),
	).Decode(&sendFileOutcome); payloadDecodingError != nil {
		return payloadDecodingError
	}

	switch {
	case sendFileOutcome.KeepLocal &&
		!sendFileOutcome.Completed:

		return &KeepLocalError{}

	case sendFileOutcome.ConflictFile != "" &&
		!sendFileOutcome.Completed:

		return &SyncConflictError{
			ConflictFile: sendFileOutcome.ConflictFile,
		}

	case !sendFileOutcome.Completed ||
		sendFileOutcome.FileHash != sendFileMeta.FileHash:

		return fmt.Errorf(
			"receiver did not verify the whole file",
		)

	default:
		return nil
	}
}

// FetchFileMetadata retrieves the current metadata for a named file from an
// authorized peer and validates the returned metadata before using it.
func FetchFileMetadata(
	activeRequestContext context.Context,
	fileMetadataAddr string,
	workspaceFileName string,
	fileMetadataClients ...*http.Client,
) (FileMetadata, error) {
	fileMetadataEndpoint :=
		"https://" +
			fileMetadataAddr +
			"/files/metadata?name=" +
			url.QueryEscape(workspaceFileName)

	outboundHTTPRequest, httpRequestError := http.NewRequestWithContext(
		activeRequestContext,
		http.MethodGet,
		fileMetadataEndpoint,
		nil,
	)

	if httpRequestError != nil {
		return FileMetadata{}, httpRequestError
	}

	remoteHTTPResponse, httpRequestError := selectTransferClient(
		fileMetadataClients,
	).Do(outboundHTTPRequest)

	if httpRequestError != nil {
		return FileMetadata{}, httpRequestError
	}

	defer remoteHTTPResponse.Body.Close()

	if remoteHTTPResponse.StatusCode != http.StatusOK {
		readAllDetail, _ := io.ReadAll(
			io.LimitReader(
				remoteHTTPResponse.Body,
				4096,
			),
		)

		return FileMetadata{}, fmt.Errorf(
			"metadata request failed: %s: %s",
			remoteHTTPResponse.Status,
			strings.TrimSpace(
				string(readAllDetail),
			),
		)
	}

	// Bound the metadata response before decoding it.
	var fileMetadataMeta FileMetadata

	if payloadDecodingError := json.NewDecoder(
		io.LimitReader(
			remoteHTTPResponse.Body,
			8<<20,
		),
	).Decode(&fileMetadataMeta); payloadDecodingError != nil {
		return FileMetadata{}, payloadDecodingError
	}

	// Do not trust peer metadata until it passes the normal validation rules.
	if validateFileError := validateFileMetadata(fileMetadataMeta); validateFileError != nil {
		return FileMetadata{}, validateFileError
	}

	return fileMetadataMeta, nil
}

// FetchChunkFromAddress downloads one chunk identified by its SHA-256 digest
// and independently verifies that the received bytes produce that same hash.
func FetchChunkFromAddress(
	activeRequestContext context.Context,
	fromAddressAddr string,
	expectedChunkDigest string,
	fromAddressClients ...*http.Client,
) ([]byte, error) {
	// Reject malformed hashes before placing them into the request URL.
	if !validLocationHash(expectedChunkDigest) {
		return nil, fmt.Errorf(
			"invalid chunk hash",
		)
	}

	fromAddressEndpoint :=
		"https://" +
			fromAddressAddr +
			"/chunks/data?hash=" +
			url.QueryEscape(expectedChunkDigest)

	outboundHTTPRequest, httpRequestError := http.NewRequestWithContext(
		activeRequestContext,
		http.MethodGet,
		fromAddressEndpoint,
		nil,
	)

	if httpRequestError != nil {
		return nil, httpRequestError
	}

	remoteHTTPResponse, httpRequestError := selectTransferClient(
		fromAddressClients,
	).Do(outboundHTTPRequest)

	if httpRequestError != nil {
		return nil, httpRequestError
	}

	defer remoteHTTPResponse.Body.Close()

	if remoteHTTPResponse.StatusCode != http.StatusOK {
		readAllDetail, _ := io.ReadAll(
			io.LimitReader(
				remoteHTTPResponse.Body,
				4096,
			),
		)

		return nil, fmt.Errorf(
			"chunk fetch failed: %s: %s",
			remoteHTTPResponse.Status,
			strings.TrimSpace(
				string(readAllDetail),
			),
		)
	}

	/*
		Read no more than one byte beyond the maximum legal chunk size so an
		oversized peer response can be detected without unbounded allocation.
	*/
	currentRequestPayload, httpRequestError := io.ReadAll(
		io.LimitReader(
			remoteHTTPResponse.Body,
			maxChunkSize+1,
		),
	)

	if httpRequestError != nil {
		return nil, httpRequestError
	}

	if len(currentRequestPayload) > maxChunkSize {
		return nil, fmt.Errorf(
			"chunk exceeds transfer limit",
		)
	}

	/*
		The remote peer is not trusted solely because the HTTPS request
		succeeded. Recompute SHA-256 locally and require it to match the digest
		that was requested.
	*/
	computedChunkDigest := sha256.Sum256(currentRequestPayload)

	if hex.EncodeToString(computedChunkDigest[:]) != expectedChunkDigest {
		return nil, fmt.Errorf(
			"downloaded chunk SHA-256 mismatch",
		)
	}

	return currentRequestPayload, nil
}
