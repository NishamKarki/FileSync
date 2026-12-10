// Author: Rabindra Neupane
//
// Outgoing HTTPS/mTLS client routines for chunked transfer negotiation, chunk
// upload retries, whole-file benchmark sends, peer discovery pings, and pulls.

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

// transferHTTPClient pools TLS connections across multi-chunk transfers.
// Author: Santosh Tripathee
var transferHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	},
	Timeout: 2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type httpStatusError struct {
	StatusCode int
	Message    string
}

// Error returns the bounded HTTP error description from the remote peer.
func (statusErrPtr *httpStatusError) Error() string {
	return statusErrPtr.Message
}

// selectTransferClient returns the caller-supplied HTTP client or the shared pool.
func selectTransferClient(optionalClients []*http.Client) *http.Client {
	if len(optionalClients) > 0 && optionalClients[0] != nil {
		return optionalClients[0]
	}
	return transferHTTPClient
}

// parseTransferError reads up to 4 KiB of error body text from failedResp.
func parseTransferError(failedResp *http.Response) error {
	const maxErrSnippet = 4096
	snippetBytes, readBodyErr := io.ReadAll(io.LimitReader(failedResp.Body, maxErrSnippet+1))
	if readBodyErr != nil {
		return fmt.Errorf("transfer request failed: %s (cannot read receiver error: %v)", failedResp.Status, readBodyErr)
	}

	wasTruncated := len(snippetBytes) > maxErrSnippet
	if wasTruncated {
		snippetBytes = snippetBytes[:maxErrSnippet]
	}
	trimmedErrMsg := strings.TrimSpace(string(snippetBytes))
	if wasTruncated {
		trimmedErrMsg += " [truncated]"
	}

	if trimmedErrMsg == "" {
		return &httpStatusError{
			StatusCode: failedResp.StatusCode,
			Message:    fmt.Sprintf("transfer request failed: %s", failedResp.Status),
		}
	}
	return &httpStatusError{
		StatusCode: failedResp.StatusCode,
		Message:    fmt.Sprintf("transfer request failed: %s: %s", failedResp.Status, trimmedErrMsg),
	}
}

// sendTransferRequest posts a size-bounded payload to endpointPath on peerAddr
// and optionally decodes one strict JSON response into responseTarget.
func sendTransferRequest(
	callerCancelCtx context.Context,
	mtlsHttpClient *http.Client,
	peerEndpointAddr string,
	endpointPath string,
	contentMimeType string,
	bodyByteSlice []byte,
	responseTarget interface{},
) error {
	maxPayloadCap := 8 << 20
	if contentMimeType == "application/octet-stream" {
		maxPayloadCap = maxChunkSize
	}
	if len(bodyByteSlice) > maxPayloadCap {
		return fmt.Errorf("transfer request exceeds size limit")
	}

	outboundReq, reqBuildErr := http.NewRequestWithContext(callerCancelCtx, http.MethodPost, "https://"+peerEndpointAddr+endpointPath, bytes.NewReader(bodyByteSlice))
	if reqBuildErr != nil {
		return reqBuildErr
	}
	outboundReq.Header.Set("Content-Type", contentMimeType)

	peerResp, reqDoErr := mtlsHttpClient.Do(outboundReq)
	if reqDoErr != nil {
		return fmt.Errorf("transfer request: %w", reqDoErr)
	}
	defer peerResp.Body.Close()

	if peerResp.StatusCode != http.StatusOK {
		return parseTransferError(peerResp)
	}
	if responseTarget == nil {
		return nil
	}

	respBodyBytes, bodyReadErr := io.ReadAll(io.LimitReader(peerResp.Body, (8<<20)+1))
	if bodyReadErr != nil {
		return bodyReadErr
	}
	if len(respBodyBytes) > 8<<20 {
		return fmt.Errorf("transfer response exceeds size limit")
	}

	strictJsonDec := json.NewDecoder(bytes.NewReader(respBodyBytes))
	strictJsonDec.DisallowUnknownFields()
	if decodeErr := strictJsonDec.Decode(responseTarget); decodeErr != nil {
		return decodeErr
	}
	if trailingErr := strictJsonDec.Decode(&struct{}{}); trailingErr != io.EOF {
		return fmt.Errorf("expected one transfer response")
	}
	return nil
}

// StartChunkTransfer negotiates an incremental transfer session at /transfer/start
// and validates the receiver's list of needed chunk indices.
func StartChunkTransfer(callerCancelCtx context.Context, peerEndpointAddr string, metaSpecObj FileMetadata, optionalClients ...*http.Client) (*TransferPlan, error) {
	if metaValidErr := validateFileMetadata(metaSpecObj); metaValidErr != nil {
		return nil, metaValidErr
	}
	if metaSpecObj.ChunkSize > maxChunkSize {
		return nil, fmt.Errorf("chunk size exceeds 16 MiB transfer limit")
	}

	metaJsonBytes, marshalErr := json.Marshal(metaSpecObj)
	if marshalErr != nil {
		return nil, marshalErr
	}

	negotiateCtx, cancelNegFn := context.WithTimeout(callerCancelCtx, time.Minute)
	defer cancelNegFn()

	var sessionPlan TransferPlan
	mtlsHttpClient := selectTransferClient(optionalClients)
	if rpcErr := sendTransferRequest(negotiateCtx, mtlsHttpClient, peerEndpointAddr, "/transfer/start", "application/json", metaJsonBytes, &sessionPlan); rpcErr != nil {
		return nil, rpcErr
	}
	if sessionPlan.TransferID == "" || sessionPlan.NeededChunks == nil {
		return nil, fmt.Errorf("invalid transfer plan")
	}

	// Ensure every requested chunk index is unique and within bounds.
	seenIndexMap := make(map[int]bool, len(sessionPlan.NeededChunks))
	for _, blockIdx := range sessionPlan.NeededChunks {
		if blockIdx < 0 || blockIdx >= len(metaSpecObj.ChunkHashes) || seenIndexMap[blockIdx] {
			return nil, fmt.Errorf("invalid needed chunk index")
		}
		seenIndexMap[blockIdx] = true
	}
	return &sessionPlan, nil
}

// SendTransferChunk uploads one chunk to /transfer/chunk with up to three
// attempts on transient network, 400, or 5xx responses.
func SendTransferChunk(callerCancelCtx context.Context, peerEndpointAddr string, sessionIDStr string, blockIdx int, blockDataBytes []byte, optionalClients ...*http.Client) error {
	queryParams := url.Values{
		"transferId": {sessionIDStr},
		"chunkIndex": {fmt.Sprint(blockIdx)},
	}
	endpointPath := "/transfer/chunk?" + queryParams.Encode()
	mtlsHttpClient := selectTransferClient(optionalClients)

	var lastAttemptErr error
	for attemptIdx := 0; attemptIdx < 3; attemptIdx++ {
		attemptCtx, cancelAttemptFn := context.WithTimeout(callerCancelCtx, 15*time.Second)
		lastAttemptErr = sendTransferRequest(attemptCtx, mtlsHttpClient, peerEndpointAddr, endpointPath, "application/octet-stream", blockDataBytes, nil)
		cancelAttemptFn()
		if lastAttemptErr == nil {
			return nil
		}

		var netErrVal net.Error
		var statusErrPtr *httpStatusError
		isRetryable := errors.As(lastAttemptErr, &netErrVal) ||
			(errors.As(lastAttemptErr, &statusErrPtr) && (statusErrPtr.StatusCode == http.StatusBadRequest || statusErrPtr.StatusCode >= http.StatusInternalServerError))
		if !isRetryable || attemptIdx == 2 {
			if !isRetryable {
				return lastAttemptErr
			}
			break
		}

		backoffTimer := time.NewTimer(time.Duration(attemptIdx+1) * 250 * time.Millisecond)
		select {
		case <-callerCancelCtx.Done():
			backoffTimer.Stop()
			return callerCancelCtx.Err()
		case <-backoffTimer.C:
		}
	}
	return fmt.Errorf("chunk request failed after 3 attempts: %w", lastAttemptErr)
}

// CompleteChunkTransfer triggers receiver verification at /transfer/complete
// and translates KeepLocal or SyncConflict outcomes into typed Go errors.
func CompleteChunkTransfer(callerCancelCtx context.Context, peerEndpointAddr string, sessionIDStr string, expectedFileHash string, optionalClients ...*http.Client) error {
	reqBodyBytes, marshalErr := json.Marshal(struct {
		TransferID string `json:"transferId"`
	}{sessionIDStr})
	if marshalErr != nil {
		return marshalErr
	}

	verifyCtx, cancelVerifyFn := context.WithTimeout(callerCancelCtx, 2*time.Minute)
	defer cancelVerifyFn()

	var completionOutcome TransferCompletion
	mtlsHttpClient := selectTransferClient(optionalClients)
	if rpcErr := sendTransferRequest(verifyCtx, mtlsHttpClient, peerEndpointAddr, "/transfer/complete", "application/json", reqBodyBytes, &completionOutcome); rpcErr != nil {
		return rpcErr
	}

	switch {
	case completionOutcome.TransferID == sessionIDStr && !completionOutcome.Completed && completionOutcome.KeepLocal:
		return &KeepLocalError{}
	case completionOutcome.TransferID == sessionIDStr && !completionOutcome.Completed && completionOutcome.ConflictFile != "":
		return &SyncConflictError{ConflictFile: completionOutcome.ConflictFile}
	case completionOutcome.TransferID != sessionIDStr || !completionOutcome.Completed || completionOutcome.FileHash != expectedFileHash:
		return fmt.Errorf("receiver did not confirm completion")
	default:
		return nil
	}
}

// PingDevice queries /ping on peerEndpointAddr over HTTPS and decodes its
// public PingResponse metadata.
func PingDevice(peerEndpointAddr string, optionalClients ...*http.Client) (*PingResponse, error) {
	var httpClientInst *http.Client
	if len(optionalClients) > 0 && optionalClients[0] != nil {
		httpClientInst = optionalClients[0]
	} else {
		httpClientInst = bootstrapTLSHTTPClient("", 5*time.Second, nil)
		defer httpClientInst.CloseIdleConnections()
	}

	peerResp, getErr := httpClientInst.Get("https://" + peerEndpointAddr + "/ping")
	if getErr != nil {
		return nil, getErr
	}
	defer peerResp.Body.Close()

	if peerResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("device returned status: %s", peerResp.Status)
	}
	var pingReplyObj PingResponse
	if decodeErr := json.NewDecoder(peerResp.Body).Decode(&pingReplyObj); decodeErr != nil {
		return nil, decodeErr
	}
	return &pingReplyObj, nil
}

// SendFile uploads an entire file and its metadata in one multipart POST to
// /file for whole-file benchmark comparison.
func SendFile(callerCancelCtx context.Context, peerEndpointAddr string, metaSpecObj FileMetadata, wholeFileBytes []byte, optionalClients ...*http.Client) error {
	if metaValidErr := validateFileMetadata(metaSpecObj); metaValidErr != nil {
		return metaValidErr
	}

	var multipartBuf bytes.Buffer
	multipartBuilder := multipart.NewWriter(&multipartBuf)
	metaJsonBytes, marshalErr := json.Marshal(metaSpecObj)
	if marshalErr != nil {
		return marshalErr
	}
	if fieldErr := multipartBuilder.WriteField("metadata", string(metaJsonBytes)); fieldErr != nil {
		return fieldErr
	}

	fileFieldWriter, createPartErr := multipartBuilder.CreateFormFile("file", metaSpecObj.FileName)
	if createPartErr != nil {
		return createPartErr
	}
	if _, writeErr := fileFieldWriter.Write(wholeFileBytes); writeErr != nil {
		return writeErr
	}
	if closeErr := multipartBuilder.Close(); closeErr != nil {
		return closeErr
	}

	outboundReq, reqBuildErr := http.NewRequestWithContext(callerCancelCtx, http.MethodPost, "https://"+peerEndpointAddr+"/file", &multipartBuf)
	if reqBuildErr != nil {
		return reqBuildErr
	}
	outboundReq.Header.Set("Content-Type", multipartBuilder.FormDataContentType())

	peerResp, reqDoErr := selectTransferClient(optionalClients).Do(outboundReq)
	if reqDoErr != nil {
		return reqDoErr
	}
	defer peerResp.Body.Close()

	if peerResp.StatusCode != http.StatusOK {
		errSnippet, _ := io.ReadAll(io.LimitReader(peerResp.Body, 4096))
		return fmt.Errorf("whole-file transfer: %s: %s", peerResp.Status, strings.TrimSpace(string(errSnippet)))
	}

	var completionOutcome TransferCompletion
	if decodeErr := json.NewDecoder(io.LimitReader(peerResp.Body, 1<<20)).Decode(&completionOutcome); decodeErr != nil {
		return decodeErr
	}

	switch {
	case completionOutcome.KeepLocal && !completionOutcome.Completed:
		return &KeepLocalError{}
	case completionOutcome.ConflictFile != "" && !completionOutcome.Completed:
		return &SyncConflictError{ConflictFile: completionOutcome.ConflictFile}
	case !completionOutcome.Completed || completionOutcome.FileHash != metaSpecObj.FileHash:
		return fmt.Errorf("receiver did not verify the whole file")
	default:
		return nil
	}
}

// FetchFileMetadata downloads and validates current FileMetadata for targetFileName
// from peerEndpointAddr.
func FetchFileMetadata(callerCancelCtx context.Context, peerEndpointAddr string, targetFileName string, optionalClients ...*http.Client) (FileMetadata, error) {
	endpointUrl := "https://" + peerEndpointAddr + "/files/metadata?name=" + url.QueryEscape(targetFileName)
	outboundReq, reqBuildErr := http.NewRequestWithContext(callerCancelCtx, http.MethodGet, endpointUrl, nil)
	if reqBuildErr != nil {
		return FileMetadata{}, reqBuildErr
	}

	peerResp, reqDoErr := selectTransferClient(optionalClients).Do(outboundReq)
	if reqDoErr != nil {
		return FileMetadata{}, reqDoErr
	}
	defer peerResp.Body.Close()

	if peerResp.StatusCode != http.StatusOK {
		errSnippet, _ := io.ReadAll(io.LimitReader(peerResp.Body, 4096))
		return FileMetadata{}, fmt.Errorf("metadata request failed: %s: %s", peerResp.Status, strings.TrimSpace(string(errSnippet)))
	}

	var fetchedMetaObj FileMetadata
	if decodeErr := json.NewDecoder(io.LimitReader(peerResp.Body, 8<<20)).Decode(&fetchedMetaObj); decodeErr != nil {
		return FileMetadata{}, decodeErr
	}
	if metaValidErr := validateFileMetadata(fetchedMetaObj); metaValidErr != nil {
		return FileMetadata{}, metaValidErr
	}
	return fetchedMetaObj, nil
}

// FetchChunkFromAddress downloads one chunk by SHA-256 from peerEndpointAddr
// and verifies its digest before returning the payload.
func FetchChunkFromAddress(callerCancelCtx context.Context, peerEndpointAddr string, wantedHexDigest string, optionalClients ...*http.Client) ([]byte, error) {
	if !validLocationHash(wantedHexDigest) {
		return nil, fmt.Errorf("invalid chunk hash")
	}

	endpointUrl := "https://" + peerEndpointAddr + "/chunks/data?hash=" + url.QueryEscape(wantedHexDigest)
	outboundReq, reqBuildErr := http.NewRequestWithContext(callerCancelCtx, http.MethodGet, endpointUrl, nil)
	if reqBuildErr != nil {
		return nil, reqBuildErr
	}

	peerResp, reqDoErr := selectTransferClient(optionalClients).Do(outboundReq)
	if reqDoErr != nil {
		return nil, reqDoErr
	}
	defer peerResp.Body.Close()

	if peerResp.StatusCode != http.StatusOK {
		errSnippet, _ := io.ReadAll(io.LimitReader(peerResp.Body, 4096))
		return nil, fmt.Errorf("chunk fetch failed: %s: %s", peerResp.Status, strings.TrimSpace(string(errSnippet)))
	}

	chunkByteSlice, bodyReadErr := io.ReadAll(io.LimitReader(peerResp.Body, maxChunkSize+1))
	if bodyReadErr != nil {
		return nil, bodyReadErr
	}
	if len(chunkByteSlice) > maxChunkSize {
		return nil, fmt.Errorf("chunk exceeds transfer limit")
	}

	actualShaSum := sha256.Sum256(chunkByteSlice)
	if hex.EncodeToString(actualShaSum[:]) != wantedHexDigest {
		return nil, fmt.Errorf("downloaded chunk SHA-256 mismatch")
	}
	return chunkByteSlice, nil
}
