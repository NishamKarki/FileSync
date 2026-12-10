// Author: Rabindra Neupane
//
// The peer client sends metadata and file data through the supported transfer endpoints. It
// converts receiver outcomes into transfer results and handles the requests used to fetch peer
// data.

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

// selectTransferClient reports an optional caller-provided HTTP client when available, otherwise
// it falls back to FileSync's shared transfer client.
func selectTransferClient(optionalHTTPClients []*http.Client) *http.Client {
	if len(optionalHTTPClients) > 0 && optionalHTTPClients[0] != nil {
		return optionalHTTPClients[0]
	}

	return transferHTTPClient
}

// StartChunkTransfer begins an incremental transfer with the receiver.
//
// File metadata is validated locally first, then sent to /transfer/start.
// The receiver responds with a TransferPlan containing a transfer ID and the
// exact chunk indexes that still need to be uploaded.
func StartChunkTransfer(
	operationRequestContext context.Context,
	requestedNetworkAddress string,
	proposedFileMetadata FileMetadata,
	optionalHTTPClients ...*http.Client,
) (*TransferPlan, error) {
	if currentOperationError := validateFileMetadata(proposedFileMetadata); currentOperationError != nil {
		return nil, currentOperationError
	}

	// Check the advertised chunk size against the transfer protocol's upper bound before
	// proceeding.
	if proposedFileMetadata.FixedChunkSize > maxTransferChunkSize {
		return nil, fmt.Errorf("chunk size exceeds 16 MiB transfer limit")
	}

	// Serialize the file metadata used by the receiver to compare chunk hashes.
	requestPayloadBytes, jsonEncodingError := json.Marshal(proposedFileMetadata)
	if jsonEncodingError != nil {
		return nil, jsonEncodingError
	}

	// Restrict transfer negotiation separately from the caller's larger operation.
	startupRuntimeContext, cancelOperationContext := context.WithTimeout(operationRequestContext, time.Minute)
	defer cancelOperationContext()

	var chunkTransferPlan TransferPlan

	requestHTTPClient := selectTransferClient(optionalHTTPClients)

	if currentOperationError := transferRequestWithClient(
		startupRuntimeContext,
		requestHTTPClient,
		requestedNetworkAddress,
		"/transfer/start",
		"application/json",
		requestPayloadBytes,
		&chunkTransferPlan,
	); currentOperationError != nil {
		return nil, currentOperationError
	}

	// A usable transfer plan must contain both an ID and a chunk-index list.
	if chunkTransferPlan.StagedTransferID == "" || chunkTransferPlan.MissingChunkIndexes == nil {
		return nil, fmt.Errorf("invalid transfer plan")
	}

	/*
		Check each chunk index returned by the receiver before using it. This rejects
		out-of-range indexes as well as duplicate requests for the same chunk.
	*/
	seenEntryKeys := make(map[int]bool, len(chunkTransferPlan.MissingChunkIndexes))

	for _, currentChunkIndex := range chunkTransferPlan.MissingChunkIndexes {
		if currentChunkIndex < 0 ||
			currentChunkIndex >= len(proposedFileMetadata.OrderedChunkDigests) ||
			seenEntryKeys[currentChunkIndex] {
			return nil, fmt.Errorf("invalid needed chunk index")
		}

		seenEntryKeys[currentChunkIndex] = true
	}

	return &chunkTransferPlan, nil
}

// httpStatusError preserves an HTTP response status code together with the
// receiver's bounded error message so retry logic can inspect the failure.
type httpStatusError struct {
	ResponseStatusCode   int    `json:"StatusCode"`
	ResponseErrorMessage string `json:"Message"`
}

// Error provides Go's error interface for HTTP transfer failures.
func (reportedErrorDetails *httpStatusError) Error() string {
	return reportedErrorDetails.ResponseErrorMessage
}

// SendTransferChunk uploads one chunk to an existing staged transfer.
//
// Failed requests are retried up to three times when the error appears
// temporary or the receiver returns one of the retryable HTTP status codes.
func SendTransferChunk(
	operationRequestContext context.Context,
	requestedNetworkAddress string,
	activeTransferID string,
	requestedChunkIndex int,
	currentChunkBytes []byte,
	optionalHTTPClients ...*http.Client,
) error {
	queryParametersMap := url.Values{
		"transferId": {activeTransferID},
		"chunkIndex": {fmt.Sprint(requestedChunkIndex)},
	}

	targetEndpointURL := "/transfer/chunk?" + queryParametersMap.Encode()
	requestHTTPClient := selectTransferClient(optionalHTTPClients)

	var lastOperationError error

	for currentRetryAttempt := 0; currentRetryAttempt < 3; currentRetryAttempt++ {
		// Give each individual upload attempt a short timeout.
		outgoingRequestContext, cancelOperationContext := context.WithTimeout(
			operationRequestContext,
			15*time.Second,
		)

		lastOperationError = transferRequestWithClient(
			outgoingRequestContext,
			requestHTTPClient,
			requestedNetworkAddress,
			targetEndpointURL,
			"application/octet-stream",
			currentChunkBytes,
			nil,
		)

		cancelOperationContext()

		if lastOperationError == nil {
			return nil
		}

		/*
			Network failures may be temporary. Server errors can also be retried,
			and Bad Request is included because the receiver may reject a chunk
			during a transient staged-transfer condition.
		*/
		var networkRequestError net.Error
		var httpStatusFailure *httpStatusError

		canRetryRegistration :=
			errors.As(lastOperationError, &networkRequestError) ||
				(errors.As(lastOperationError, &httpStatusFailure) &&
					(httpStatusFailure.ResponseStatusCode == http.StatusBadRequest ||
						httpStatusFailure.ResponseStatusCode >= http.StatusInternalServerError))

		if !canRetryRegistration || currentRetryAttempt == 2 {
			if !canRetryRegistration {
				return lastOperationError
			}

			break
		}

		// Increase the delay slightly before each retry.
		registrationRetryBackoff := time.NewTimer(
			time.Duration(currentRetryAttempt+1) *
				250 *
				time.Millisecond,
		)

		select {
		// Exit this wait when the context is canceled or reaches its deadline.
		case <-operationRequestContext.Done():
			registrationRetryBackoff.Stop()
			return operationRequestContext.Err()

		case <-registrationRetryBackoff.C:
		}
	}

	return fmt.Errorf(
		"chunk request failed after 3 attempts: %w",
		lastOperationError,
	)
}

// CompleteChunkTransfer tells the receiver that all requested chunks have
// been uploaded and validates its final transfer result.
//
// PreserveConflictingRevisions and keep-local responses are translated into FileSync's dedicated
// error types so higher-level synchronization logic can handle them normally.
func CompleteChunkTransfer(
	operationRequestContext context.Context,
	requestedNetworkAddress string,
	activeTransferID string,
	expectedSHA256Digest string,
	optionalHTTPClients ...*http.Client,
) error {
	requestBodyBytes, jsonEncodingError := json.Marshal(struct {
		CompletedTransferID string `json:"transferId"`
	}{
		activeTransferID,
	})

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	// Reconstruction and final verification may take longer than chunk upload.
	serverShutdownContext, cancelOperationContext := context.WithTimeout(
		operationRequestContext,
		2*time.Minute,
	)
	defer cancelOperationContext()

	var currentSyncOutcome TransferCompletion

	requestHTTPClient := selectTransferClient(optionalHTTPClients)

	if currentOperationError := transferRequestWithClient(
		serverShutdownContext,
		requestHTTPClient,
		requestedNetworkAddress,
		"/transfer/complete",
		"application/json",
		requestBodyBytes,
		&currentSyncOutcome,
	); currentOperationError != nil {
		return currentOperationError
	}

	/*
		A successful completion must refer to the same transfer and confirm the
		expected final file hash. Expected synchronization decisions such as
		keep-local or conflict are returned as their specialized error types.
	*/
	switch {
	case currentSyncOutcome.CompletedTransferID == activeTransferID &&
		!currentSyncOutcome.IsTransferComplete &&
		currentSyncOutcome.KeptLocalRevision:

		return &KeepLocalError{}

	case currentSyncOutcome.CompletedTransferID == activeTransferID &&
		!currentSyncOutcome.IsTransferComplete &&
		currentSyncOutcome.SavedConflictFile != "":

		return &SyncConflictError{
			SavedConflictFile: currentSyncOutcome.SavedConflictFile,
		}

	case currentSyncOutcome.CompletedTransferID != activeTransferID ||
		!currentSyncOutcome.IsTransferComplete ||
		currentSyncOutcome.VerifiedFileDigest != expectedSHA256Digest:

		return fmt.Errorf(
			"receiver did not confirm completion",
		)

	default:
		return nil
	}
}

// transferRequestWithClient performs a bounded HTTPS POST request to one of
// FileSync's transfer endpoints and optionally decodes a JSON response.
func transferRequestWithClient(
	operationRequestContext context.Context,
	activeHTTPClient *http.Client,
	requestedNetworkAddress string,
	currentFilePath string,
	requestContentType string,
	requestBodyBytes []byte,
	decodedResponseTarget interface{},
) error {
	// Metadata/control requests have a smaller limit than raw chunk uploads.
	maxReqBytes := 8 << 20

	if requestContentType == "application/octet-stream" {
		maxReqBytes = maxTransferChunkSize
	}

	// Check the serialized length so the request stays within the receiver's metadata limit.
	if len(requestBodyBytes) > maxReqBytes {
		return fmt.Errorf(
			"transfer request exceeds size limit",
		)
	}

	outboundHTTPRequest, httpRequestCreationError := http.NewRequestWithContext(
		operationRequestContext,
		http.MethodPost,
		"https://"+requestedNetworkAddress+currentFilePath,
		bytes.NewReader(requestBodyBytes),
	)

	if httpRequestCreationError != nil {
		return httpRequestCreationError
	}

	outboundHTTPRequest.Header.Set(
		"Content-Type",
		requestContentType,
	)

	receivedHTTPResponse, httpRequestCreationError := activeHTTPClient.Do(outboundHTTPRequest)
	if httpRequestCreationError != nil {
		return fmt.Errorf(
			"transfer request: %w",
			httpRequestCreationError,
		)
	}

	defer receivedHTTPResponse.Body.Close()

	// Preserve receiver error details instead of treating every failure equally.
	if receivedHTTPResponse.StatusCode != http.StatusOK {
		return parseBoundedHTTPError(receivedHTTPResponse)
	}

	// Chunk-upload requests do not require a response body.
	if decodedResponseTarget == nil {
		return nil
	}

	/*
		Restrict JSON responses before decoding them so an unexpected peer cannot cause the
		sender to allocate an unlimited amount of response data.
	*/
	rawInputBytes, httpRequestCreationError := io.ReadAll(
		io.LimitReader(
			receivedHTTPResponse.Body,
			(8<<20)+1,
		),
	)

	if httpRequestCreationError != nil {
		return httpRequestCreationError
	}

	if len(rawInputBytes) > 8<<20 {
		return fmt.Errorf(
			"transfer response exceeds size limit",
		)
	}

	// Refuse unknown JSON fields rather than silently accepting malformed data.
	responseJSONDecoder := json.NewDecoder(
		bytes.NewReader(rawInputBytes),
	)

	responseJSONDecoder.DisallowUnknownFields()

	if jsonDecodingError := responseJSONDecoder.Decode(decodedResponseTarget); jsonDecodingError != nil {
		return jsonDecodingError
	}

	// Transfer responses must contain exactly one JSON value.
	if jsonDecodingError := responseJSONDecoder.Decode(&struct{}{}); jsonDecodingError != io.EOF {
		return fmt.Errorf(
			"expected one transfer response",
		)
	}

	return nil
}

// parseBoundedHTTPError loads a limited amount of error text from a failed receiver response and
// wraps it together with the HTTP status code.
func parseBoundedHTTPError(
	receivedHTTPResponse *http.Response,
) error {
	const maxErrBytes = 4096

	rawInputBytes, bodyReadError := io.ReadAll(
		io.LimitReader(
			receivedHTTPResponse.Body,
			maxErrBytes+1,
		),
	)

	if bodyReadError != nil {
		return fmt.Errorf(
			"transfer request failed: %s (cannot read receiver error: %v)",
			receivedHTTPResponse.Status,
			bodyReadError,
		)
	}

	// Flag receiver messages that exceeded the local error-text limit.
	wasPreviewTruncated := len(rawInputBytes) > maxErrBytes

	if wasPreviewTruncated {
		rawInputBytes = rawInputBytes[:maxErrBytes]
	}

	statusMessageText := strings.TrimSpace(
		string(rawInputBytes),
	)

	if wasPreviewTruncated {
		statusMessageText += " [truncated]"
	}

	if statusMessageText == "" {
		return &httpStatusError{
			ResponseStatusCode: receivedHTTPResponse.StatusCode,
			ResponseErrorMessage: fmt.Sprintf(
				"transfer request failed: %s",
				receivedHTTPResponse.Status,
			),
		}
	}

	return &httpStatusError{
		ResponseStatusCode: receivedHTTPResponse.StatusCode,
		ResponseErrorMessage: fmt.Sprintf(
			"transfer request failed: %s: %s",
			receivedHTTPResponse.Status,
			statusMessageText,
		),
	}
}

// PingSyncPeerDevice queries a peer's /ping endpoint over HTTPS and returns its public
// FileSync identity information and CA fingerprint.
func PingSyncPeerDevice(
	requestedNetworkAddress string,
	optionalHTTPClients ...*http.Client,
) (*PingResponse, error) {
	var requestHTTPClient *http.Client

	/*
		Use a supplied authenticated client when available. Otherwise create a
		short-lived bootstrap TLS client suitable for the initial peer query.
	*/
	if len(optionalHTTPClients) > 0 && optionalHTTPClients[0] != nil {
		requestHTTPClient = optionalHTTPClients[0]
	} else {
		requestHTTPClient = bootstrapTLSHTTPClient(
			"",
			5*time.Second,
			nil,
		)

		defer requestHTTPClient.CloseIdleConnections()
	}

	receivedHTTPResponse, currentOperationError := requestHTTPClient.Get(
		"https://" + requestedNetworkAddress + "/ping",
	)

	if currentOperationError != nil {
		return nil, currentOperationError
	}

	defer receivedHTTPResponse.Body.Close()

	if receivedHTTPResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"device returned status: %s",
			receivedHTTPResponse.Status,
		)
	}

	var peerPingResponse PingResponse

	if currentOperationError := json.NewDecoder(
		receivedHTTPResponse.Body,
	).Decode(&peerPingResponse); currentOperationError != nil {
		return nil, currentOperationError
	}

	return &peerPingResponse, nil
}

// SendWholeFileToPeer transmits a complete file together with its metadata in a multipart request over the
// selected TLS HTTP client.
//
// This path is used for whole-file transfer/benchmark behavior rather than
// the normal incremental chunk-transfer protocol.
func SendWholeFileToPeer(
	operationRequestContext context.Context,
	requestedNetworkAddress string,
	proposedFileMetadata FileMetadata,
	receivedFileBytes []byte,
	optionalHTTPClients ...*http.Client,
) error {
	if currentOperationError := validateFileMetadata(proposedFileMetadata); currentOperationError != nil {
		return currentOperationError
	}

	/*
		Construct one multipart payload containing both the serialized transfer
		metadata and the complete file contents.
	*/
	var chunkReadBuffer bytes.Buffer

	uploadMultipartWriter := multipart.NewWriter(&chunkReadBuffer)

	encodedMetadataJSON, jsonEncodingError := json.Marshal(proposedFileMetadata)
	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	if currentOperationError := uploadMultipartWriter.WriteField(
		"metadata",
		string(encodedMetadataJSON),
	); currentOperationError != nil {
		return currentOperationError
	}

	currentMultipartPart, jsonEncodingError := uploadMultipartWriter.CreateFormFile(
		"file",
		proposedFileMetadata.RelativeFileName,
	)

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	// Surface a write failure before the caller treats this output as complete.
	if _, outputWriteError := currentMultipartPart.Write(receivedFileBytes); outputWriteError != nil {
		return outputWriteError
	}

	// Closing the multipart writer adds the final MIME boundary.
	if resourceCloseError := uploadMultipartWriter.Close(); resourceCloseError != nil {
		return resourceCloseError
	}

	outboundHTTPRequest, jsonEncodingError := http.NewRequestWithContext(
		operationRequestContext,
		http.MethodPost,
		"https://"+requestedNetworkAddress+"/file",
		&chunkReadBuffer,
	)

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	outboundHTTPRequest.Header.Set(
		"Content-Type",
		uploadMultipartWriter.FormDataContentType(),
	)

	receivedHTTPResponse, jsonEncodingError := selectTransferClient(
		optionalHTTPClients,
	).Do(outboundHTTPRequest)

	if jsonEncodingError != nil {
		return jsonEncodingError
	}

	defer receivedHTTPResponse.Body.Close()

	if receivedHTTPResponse.StatusCode != http.StatusOK {
		operationDetailText, _ := io.ReadAll(
			io.LimitReader(
				receivedHTTPResponse.Body,
				4096,
			),
		)

		return fmt.Errorf(
			"whole-file transfer: %s: %s",
			receivedHTTPResponse.Status,
			strings.TrimSpace(
				string(operationDetailText),
			),
		)
	}

	/*
		The receiver still performs its normal verification/conflict processing
		and reports the resulting state through TransferCompletion.
	*/
	var currentSyncOutcome TransferCompletion

	if currentOperationError := json.NewDecoder(
		io.LimitReader(
			receivedHTTPResponse.Body,
			1<<20,
		),
	).Decode(&currentSyncOutcome); currentOperationError != nil {
		return currentOperationError
	}

	switch {
	case currentSyncOutcome.KeptLocalRevision &&
		!currentSyncOutcome.IsTransferComplete:

		return &KeepLocalError{}

	case currentSyncOutcome.SavedConflictFile != "" &&
		!currentSyncOutcome.IsTransferComplete:

		return &SyncConflictError{
			SavedConflictFile: currentSyncOutcome.SavedConflictFile,
		}

	case !currentSyncOutcome.IsTransferComplete ||
		currentSyncOutcome.VerifiedFileDigest != proposedFileMetadata.WholeFileDigest:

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
	operationRequestContext context.Context,
	requestedNetworkAddress string,
	targetFileName string,
	optionalHTTPClients ...*http.Client,
) (FileMetadata, error) {
	targetEndpointURL :=
		"https://" +
			requestedNetworkAddress +
			"/files/metadata?name=" +
			url.QueryEscape(targetFileName)

	outboundHTTPRequest, httpRequestCreationError := http.NewRequestWithContext(
		operationRequestContext,
		http.MethodGet,
		targetEndpointURL,
		nil,
	)

	if httpRequestCreationError != nil {
		return FileMetadata{}, httpRequestCreationError
	}

	receivedHTTPResponse, httpRequestCreationError := selectTransferClient(
		optionalHTTPClients,
	).Do(outboundHTTPRequest)

	if httpRequestCreationError != nil {
		return FileMetadata{}, httpRequestCreationError
	}

	defer receivedHTTPResponse.Body.Close()

	if receivedHTTPResponse.StatusCode != http.StatusOK {
		operationDetailText, _ := io.ReadAll(
			io.LimitReader(
				receivedHTTPResponse.Body,
				4096,
			),
		)

		return FileMetadata{}, fmt.Errorf(
			"metadata request failed: %s: %s",
			receivedHTTPResponse.Status,
			strings.TrimSpace(
				string(operationDetailText),
			),
		)
	}

	// Restrict the metadata response before decoding it.
	var proposedFileMetadata FileMetadata

	if currentOperationError := json.NewDecoder(
		io.LimitReader(
			receivedHTTPResponse.Body,
			8<<20,
		),
	).Decode(&proposedFileMetadata); currentOperationError != nil {
		return FileMetadata{}, currentOperationError
	}

	// Do not trust peer metadata until it passes the normal validation rules.
	if currentOperationError := validateFileMetadata(proposedFileMetadata); currentOperationError != nil {
		return FileMetadata{}, currentOperationError
	}

	return proposedFileMetadata, nil
}

// FetchChunkFromAddress downloads one chunk identified by its SHA-256 digest
// and independently verifies that the received bytes produce that same hash.
func FetchChunkFromAddress(
	operationRequestContext context.Context,
	requestedNetworkAddress string,
	expectedChunkDigest string,
	optionalHTTPClients ...*http.Client,
) ([]byte, error) {
	// Refuse malformed hashes before placing them into the request URL.
	if !validLocationHash(expectedChunkDigest) {
		return nil, fmt.Errorf(
			"invalid chunk hash",
		)
	}

	targetEndpointURL :=
		"https://" +
			requestedNetworkAddress +
			"/chunks/data?hash=" +
			url.QueryEscape(expectedChunkDigest)

	outboundHTTPRequest, httpRequestCreationError := http.NewRequestWithContext(
		operationRequestContext,
		http.MethodGet,
		targetEndpointURL,
		nil,
	)

	if httpRequestCreationError != nil {
		return nil, httpRequestCreationError
	}

	receivedHTTPResponse, httpRequestCreationError := selectTransferClient(
		optionalHTTPClients,
	).Do(outboundHTTPRequest)

	if httpRequestCreationError != nil {
		return nil, httpRequestCreationError
	}

	defer receivedHTTPResponse.Body.Close()

	if receivedHTTPResponse.StatusCode != http.StatusOK {
		operationDetailText, _ := io.ReadAll(
			io.LimitReader(
				receivedHTTPResponse.Body,
				4096,
			),
		)

		return nil, fmt.Errorf(
			"chunk fetch failed: %s: %s",
			receivedHTTPResponse.Status,
			strings.TrimSpace(
				string(operationDetailText),
			),
		)
	}

	/*
		Read no more than one byte beyond the maximum legal chunk size so an
		oversized peer response can be detected without unbounded allocation.
	*/
	requestPayloadBytes, httpRequestCreationError := io.ReadAll(
		io.LimitReader(
			receivedHTTPResponse.Body,
			maxTransferChunkSize+1,
		),
	)

	if httpRequestCreationError != nil {
		return nil, httpRequestCreationError
	}

	if len(requestPayloadBytes) > maxTransferChunkSize {
		return nil, fmt.Errorf(
			"chunk exceeds transfer limit",
		)
	}

	/*
		The remote peer is not trusted solely because the HTTPS request
		succeeded. Recompute SHA-256 locally and require it to match the digest
		that was requested.
	*/
	computedDigestBytes := sha256.Sum256(requestPayloadBytes)

	if hex.EncodeToString(computedDigestBytes[:]) != expectedChunkDigest {
		return nil, fmt.Errorf(
			"downloaded chunk SHA-256 mismatch",
		)
	}

	return requestPayloadBytes, nil
}
