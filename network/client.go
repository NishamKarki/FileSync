// Author: Rabindra Neupane
//
// Client-side networking helpers for FileSync.
// This file starts incremental chunk transfers, uploads individual chunks,
// completes staged transfers, performs whole-file sends, queries peers, and
// verifies downloaded chunk data before returning it to the application.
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
func selectTransferClient(clients []*http.Client) *http.Client {
	if len(clients) > 0 && clients[0] != nil {
		return clients[0]
	}

	return transferHTTPClient
}

// StartChunkTransfer begins an incremental transfer with the receiver.
//
// File metadata is validated locally first, then sent to /transfer/start.
// The receiver responds with a TransferPlan containing a transfer ID and the
// exact chunk indexes that still need to be uploaded.
func StartChunkTransfer(
	ctx context.Context,
	addr string,
	meta FileMetadata,
	clients ...*http.Client,
) (*TransferPlan, error) {
	if err := validateFileMetadata(meta); err != nil {
		return nil, err
	}

	if meta.ChunkSize > maxTransferChunkSize {
		return nil, fmt.Errorf("chunk size exceeds 16 MiB transfer limit")
	}

	// Serialize the file metadata used by the receiver to compare chunk hashes.
	payload, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}

	// Bound transfer negotiation separately from the caller's larger operation.
	startCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	var plan TransferPlan

	httpClient := selectTransferClient(clients)

	if err := transferRequestWithClient(
		startCtx,
		httpClient,
		addr,
		"/transfer/start",
		"application/json",
		payload,
		&plan,
	); err != nil {
		return nil, err
	}

	// A usable transfer plan must contain both an ID and a chunk-index list.
	if plan.TransferID == "" || plan.NeededChunks == nil {
		return nil, fmt.Errorf("invalid transfer plan")
	}

	/*
		Validate every chunk index returned by the receiver before using it.
		This rejects out-of-range indexes as well as duplicate requests for the
		same chunk.
	*/
	seen := make(map[int]bool, len(plan.NeededChunks))

	for _, idx := range plan.NeededChunks {
		if idx < 0 ||
			idx >= len(meta.ChunkHashes) ||
			seen[idx] {
			return nil, fmt.Errorf("invalid needed chunk index")
		}

		seen[idx] = true
	}

	return &plan, nil
}

// httpStatusError preserves an HTTP response status code together with the
// receiver's bounded error message so retry logic can inspect the failure.
type httpStatusError struct {
	StatusCode int
	Message    string
}

// Error implements Go's error interface for HTTP transfer failures.
func (e *httpStatusError) Error() string {
	return e.Message
}

// SendTransferChunk uploads one chunk to an existing staged transfer.
//
// Failed requests are retried up to three times when the error appears
// temporary or the receiver returns one of the retryable HTTP status codes.
func SendTransferChunk(
	ctx context.Context,
	addr string,
	transferID string,
	chunkIndex int,
	chunkData []byte,
	clients ...*http.Client,
) error {
	params := url.Values{
		"transferId": {transferID},
		"chunkIndex": {fmt.Sprint(chunkIndex)},
	}

	endpoint := "/transfer/chunk?" + params.Encode()
	httpClient := selectTransferClient(clients)

	var lastErr error

	for try := 0; try < 3; try++ {
		// Give each individual upload attempt a short timeout.
		reqCtx, cancel := context.WithTimeout(
			ctx,
			15*time.Second,
		)

		lastErr = transferRequestWithClient(
			reqCtx,
			httpClient,
			addr,
			endpoint,
			"application/octet-stream",
			chunkData,
			nil,
		)

		cancel()

		if lastErr == nil {
			return nil
		}

		/*
			Network failures may be temporary. Server errors can also be retried,
			and Bad Request is included because the receiver may reject a chunk
			during a transient staged-transfer condition.
		*/
		var netErr net.Error
		var statusErr *httpStatusError

		canRetry :=
			errors.As(lastErr, &netErr) ||
				(errors.As(lastErr, &statusErr) &&
					(statusErr.StatusCode == http.StatusBadRequest ||
						statusErr.StatusCode >= http.StatusInternalServerError))

		if !canRetry || try == 2 {
			if !canRetry {
				return lastErr
			}

			break
		}

		// Increase the delay slightly before each retry.
		backoff := time.NewTimer(
			time.Duration(try+1) *
				250 *
				time.Millisecond,
		)

		select {
		case <-ctx.Done():
			backoff.Stop()
			return ctx.Err()

		case <-backoff.C:
		}
	}

	return fmt.Errorf(
		"chunk request failed after 3 attempts: %w",
		lastErr,
	)
}

// CompleteChunkTransfer tells the receiver that all requested chunks have
// been uploaded and validates its final transfer result.
//
// Conflict and keep-local responses are translated into FileSync's dedicated
// error types so higher-level synchronization logic can handle them normally.
func CompleteChunkTransfer(
	ctx context.Context,
	addr string,
	transferID string,
	expectedHash string,
	clients ...*http.Client,
) error {
	body, err := json.Marshal(struct {
		TransferID string `json:"transferId"`
	}{
		transferID,
	})

	if err != nil {
		return err
	}

	// Reconstruction and final verification may take longer than chunk upload.
	doneCtx, cancel := context.WithTimeout(
		ctx,
		2*time.Minute,
	)
	defer cancel()

	var outcome TransferCompletion

	httpClient := selectTransferClient(clients)

	if err := transferRequestWithClient(
		doneCtx,
		httpClient,
		addr,
		"/transfer/complete",
		"application/json",
		body,
		&outcome,
	); err != nil {
		return err
	}

	/*
		A successful completion must refer to the same transfer and confirm the
		expected final file hash. Expected synchronization decisions such as
		keep-local or conflict are returned as their specialized error types.
	*/
	switch {
	case outcome.TransferID == transferID &&
		!outcome.Completed &&
		outcome.KeepLocal:

		return &KeepLocalError{}

	case outcome.TransferID == transferID &&
		!outcome.Completed &&
		outcome.ConflictFile != "":

		return &SyncConflictError{
			ConflictFile: outcome.ConflictFile,
		}

	case outcome.TransferID != transferID ||
		!outcome.Completed ||
		outcome.FileHash != expectedHash:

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
	ctx context.Context,
	client *http.Client,
	addr string,
	path string,
	contentType string,
	body []byte,
	out interface{},
) error {
	// Metadata/control requests have a smaller limit than raw chunk uploads.
	maxReqBytes := 8 << 20

	if contentType == "application/octet-stream" {
		maxReqBytes = maxTransferChunkSize
	}

	if len(body) > maxReqBytes {
		return fmt.Errorf(
			"transfer request exceeds size limit",
		)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"https://"+addr+path,
		bytes.NewReader(body),
	)

	if err != nil {
		return err
	}

	req.Header.Set(
		"Content-Type",
		contentType,
	)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf(
			"transfer request: %w",
			err,
		)
	}

	defer resp.Body.Close()

	// Preserve receiver error details instead of treating every failure equally.
	if resp.StatusCode != http.StatusOK {
		return parseBoundedHTTPError(resp)
	}

	// Chunk-upload requests do not require a response body.
	if out == nil {
		return nil
	}

	/*
		Bound JSON responses before decoding them so an unexpected peer cannot
		cause the sender to allocate an unlimited amount of response data.
	*/
	raw, err := io.ReadAll(
		io.LimitReader(
			resp.Body,
			(8<<20)+1,
		),
	)

	if err != nil {
		return err
	}

	if len(raw) > 8<<20 {
		return fmt.Errorf(
			"transfer response exceeds size limit",
		)
	}

	// Reject unknown JSON fields rather than silently accepting malformed data.
	dec := json.NewDecoder(
		bytes.NewReader(raw),
	)

	dec.DisallowUnknownFields()

	if err := dec.Decode(out); err != nil {
		return err
	}

	// Transfer responses must contain exactly one JSON value.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf(
			"expected one transfer response",
		)
	}

	return nil
}

// parseBoundedHTTPError reads a limited amount of error text from a failed
// receiver response and wraps it together with the HTTP status code.
func parseBoundedHTTPError(
	resp *http.Response,
) error {
	const maxErrBytes = 4096

	raw, err := io.ReadAll(
		io.LimitReader(
			resp.Body,
			maxErrBytes+1,
		),
	)

	if err != nil {
		return fmt.Errorf(
			"transfer request failed: %s (cannot read receiver error: %v)",
			resp.Status,
			err,
		)
	}

	// Mark receiver messages that exceeded the local error-text limit.
	truncated := len(raw) > maxErrBytes

	if truncated {
		raw = raw[:maxErrBytes]
	}

	msg := strings.TrimSpace(
		string(raw),
	)

	if truncated {
		msg += " [truncated]"
	}

	if msg == "" {
		return &httpStatusError{
			StatusCode: resp.StatusCode,
			Message: fmt.Sprintf(
				"transfer request failed: %s",
				resp.Status,
			),
		}
	}

	return &httpStatusError{
		StatusCode: resp.StatusCode,
		Message: fmt.Sprintf(
			"transfer request failed: %s: %s",
			resp.Status,
			msg,
		),
	}
}

// PingDevice queries a peer's /ping endpoint over HTTPS and returns its public
// FileSync identity information and CA fingerprint.
func PingDevice(
	addr string,
	clients ...*http.Client,
) (*PingResponse, error) {
	var httpClient *http.Client

	/*
		Use a supplied authenticated client when available. Otherwise create a
		short-lived bootstrap TLS client suitable for the initial peer query.
	*/
	if len(clients) > 0 && clients[0] != nil {
		httpClient = clients[0]
	} else {
		httpClient = bootstrapTLSHTTPClient(
			"",
			5*time.Second,
			nil,
		)

		defer httpClient.CloseIdleConnections()
	}

	resp, err := httpClient.Get(
		"https://" + addr + "/ping",
	)

	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"device returned status: %s",
			resp.Status,
		)
	}

	var ping PingResponse

	if err := json.NewDecoder(
		resp.Body,
	).Decode(&ping); err != nil {
		return nil, err
	}

	return &ping, nil
}

// SendFile sends a complete file together with its metadata in a multipart
// request over the selected TLS HTTP client.
//
// This path is used for whole-file transfer/benchmark behavior rather than
// the normal incremental chunk-transfer protocol.
func SendFile(
	ctx context.Context,
	addr string,
	meta FileMetadata,
	fileData []byte,
	clients ...*http.Client,
) error {
	if err := validateFileMetadata(meta); err != nil {
		return err
	}

	/*
		Construct one multipart payload containing both the serialized transfer
		metadata and the complete file contents.
	*/
	var buf bytes.Buffer

	mw := multipart.NewWriter(&buf)

	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return err
	}

	if err := mw.WriteField(
		"metadata",
		string(metaJSON),
	); err != nil {
		return err
	}

	part, err := mw.CreateFormFile(
		"file",
		meta.FileName,
	)

	if err != nil {
		return err
	}

	if _, err := part.Write(fileData); err != nil {
		return err
	}

	// Closing the multipart writer adds the final MIME boundary.
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"https://"+addr+"/file",
		&buf,
	)

	if err != nil {
		return err
	}

	req.Header.Set(
		"Content-Type",
		mw.FormDataContentType(),
	)

	resp, err := selectTransferClient(
		clients,
	).Do(req)

	if err != nil {
		return err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(
			io.LimitReader(
				resp.Body,
				4096,
			),
		)

		return fmt.Errorf(
			"whole-file transfer: %s: %s",
			resp.Status,
			strings.TrimSpace(
				string(detail),
			),
		)
	}

	/*
		The receiver still performs its normal verification/conflict processing
		and reports the resulting state through TransferCompletion.
	*/
	var outcome TransferCompletion

	if err := json.NewDecoder(
		io.LimitReader(
			resp.Body,
			1<<20,
		),
	).Decode(&outcome); err != nil {
		return err
	}

	switch {
	case outcome.KeepLocal &&
		!outcome.Completed:

		return &KeepLocalError{}

	case outcome.ConflictFile != "" &&
		!outcome.Completed:

		return &SyncConflictError{
			ConflictFile: outcome.ConflictFile,
		}

	case !outcome.Completed ||
		outcome.FileHash != meta.FileHash:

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
	ctx context.Context,
	addr string,
	fileName string,
	clients ...*http.Client,
) (FileMetadata, error) {
	endpoint :=
		"https://" +
			addr +
			"/files/metadata?name=" +
			url.QueryEscape(fileName)

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		endpoint,
		nil,
	)

	if err != nil {
		return FileMetadata{}, err
	}

	resp, err := selectTransferClient(
		clients,
	).Do(req)

	if err != nil {
		return FileMetadata{}, err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(
			io.LimitReader(
				resp.Body,
				4096,
			),
		)

		return FileMetadata{}, fmt.Errorf(
			"metadata request failed: %s: %s",
			resp.Status,
			strings.TrimSpace(
				string(detail),
			),
		)
	}

	// Bound the metadata response before decoding it.
	var meta FileMetadata

	if err := json.NewDecoder(
		io.LimitReader(
			resp.Body,
			8<<20,
		),
	).Decode(&meta); err != nil {
		return FileMetadata{}, err
	}

	// Do not trust peer metadata until it passes the normal validation rules.
	if err := validateFileMetadata(meta); err != nil {
		return FileMetadata{}, err
	}

	return meta, nil
}

// FetchChunkFromAddress downloads one chunk identified by its SHA-256 digest
// and independently verifies that the received bytes produce that same hash.
func FetchChunkFromAddress(
	ctx context.Context,
	addr string,
	chunkHash string,
	clients ...*http.Client,
) ([]byte, error) {
	// Reject malformed hashes before placing them into the request URL.
	if !validLocationHash(chunkHash) {
		return nil, fmt.Errorf(
			"invalid chunk hash",
		)
	}

	endpoint :=
		"https://" +
			addr +
			"/chunks/data?hash=" +
			url.QueryEscape(chunkHash)

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		endpoint,
		nil,
	)

	if err != nil {
		return nil, err
	}

	resp, err := selectTransferClient(
		clients,
	).Do(req)

	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(
			io.LimitReader(
				resp.Body,
				4096,
			),
		)

		return nil, fmt.Errorf(
			"chunk fetch failed: %s: %s",
			resp.Status,
			strings.TrimSpace(
				string(detail),
			),
		)
	}

	/*
		Read no more than one byte beyond the maximum legal chunk size so an
		oversized peer response can be detected without unbounded allocation.
	*/
	payload, err := io.ReadAll(
		io.LimitReader(
			resp.Body,
			maxTransferChunkSize+1,
		),
	)

	if err != nil {
		return nil, err
	}

	if len(payload) > maxTransferChunkSize {
		return nil, fmt.Errorf(
			"chunk exceeds transfer limit",
		)
	}

	/*
		The remote peer is not trusted solely because the HTTPS request
		succeeded. Recompute SHA-256 locally and require it to match the digest
		that was requested.
	*/
	sum := sha256.Sum256(payload)

	if hex.EncodeToString(sum[:]) != chunkHash {
		return nil, fmt.Errorf(
			"downloaded chunk SHA-256 mismatch",
		)
	}

	return payload, nil
}
