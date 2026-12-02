// Author: Rabindra Neupane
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

// Santosh Tripathee
// Shared HTTP client with connection pooling to avoid ephemeral port exhaustion during large transfers.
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

func selectTransferClient(clients []*http.Client) *http.Client {
	if len(clients) > 0 && clients[0] != nil {
		return clients[0]
	}
	return transferHTTPClient
}

// StartChunkTransfer initiates a staged incremental transfer on the receiver and validates the returned chunk plan.
func StartChunkTransfer(ctx context.Context, addr string, meta FileMetadata, clients ...*http.Client) (*TransferPlan, error) {
	if err := validateFileMetadata(meta); err != nil {
		return nil, err
	}
	if meta.ChunkSize > maxTransferChunkSize {
		return nil, fmt.Errorf("chunk size exceeds 16 MiB transfer limit")
	}
	payload, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}

	startCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	var plan TransferPlan
	httpClient := selectTransferClient(clients)
	if err := transferRequestWithClient(startCtx, httpClient, addr, "/transfer/start", "application/json", payload, &plan); err != nil {
		return nil, err
	}
	if plan.TransferID == "" || plan.NeededChunks == nil {
		return nil, fmt.Errorf("invalid transfer plan")
	}

	seen := make(map[int]bool, len(plan.NeededChunks))
	for _, idx := range plan.NeededChunks {
		if idx < 0 || idx >= len(meta.ChunkHashes) || seen[idx] {
			return nil, fmt.Errorf("invalid needed chunk index")
		}
		seen[idx] = true
	}
	return &plan, nil
}

type httpStatusError struct {
	StatusCode int
	Message    string
}

func (e *httpStatusError) Error() string {
	return e.Message
}

// SendTransferChunk uploads a single chunk to the receiver's staging directory with bounded retries.
func SendTransferChunk(ctx context.Context, addr, transferID string, chunkIndex int, chunkData []byte, clients ...*http.Client) error {
	params := url.Values{"transferId": {transferID}, "chunkIndex": {fmt.Sprint(chunkIndex)}}
	endpoint := "/transfer/chunk?" + params.Encode()
	httpClient := selectTransferClient(clients)

	var lastErr error
	for try := 0; try < 3; try++ {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		lastErr = transferRequestWithClient(reqCtx, httpClient, addr, endpoint, "application/octet-stream", chunkData, nil)
		cancel()
		if lastErr == nil {
			return nil
		}

		var netErr net.Error
		var statusErr *httpStatusError
		canRetry := errors.As(lastErr, &netErr) ||
			(errors.As(lastErr, &statusErr) && (statusErr.StatusCode == http.StatusBadRequest || statusErr.StatusCode >= http.StatusInternalServerError))
		if !canRetry || try == 2 {
			if !canRetry {
				return lastErr
			}
			break
		}

		backoff := time.NewTimer(time.Duration(try+1) * 250 * time.Millisecond)
		select {
		case <-ctx.Done():
			backoff.Stop()
			return ctx.Err()
		case <-backoff.C:
		}
	}
	return fmt.Errorf("chunk request failed after 3 attempts: %w", lastErr)
}

// CompleteChunkTransfer finalizes a staged transfer on the receiver and translates conflict/keep-local outcomes.
func CompleteChunkTransfer(ctx context.Context, addr, transferID, expectedHash string, clients ...*http.Client) error {
	body, err := json.Marshal(struct {
		TransferID string `json:"transferId"`
	}{transferID})
	if err != nil {
		return err
	}

	doneCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	var outcome TransferCompletion
	httpClient := selectTransferClient(clients)
	if err := transferRequestWithClient(doneCtx, httpClient, addr, "/transfer/complete", "application/json", body, &outcome); err != nil {
		return err
	}
	switch {
	case outcome.TransferID == transferID && !outcome.Completed && outcome.KeepLocal:
		return &KeepLocalError{}
	case outcome.TransferID == transferID && !outcome.Completed && outcome.ConflictFile != "":
		return &SyncConflictError{ConflictFile: outcome.ConflictFile}
	case outcome.TransferID != transferID || !outcome.Completed || outcome.FileHash != expectedHash:
		return fmt.Errorf("receiver did not confirm completion")
	default:
		return nil
	}
}

// transferRequestWithClient executes a bounded HTTPS POST to a transfer endpoint and decodes optional JSON output.
func transferRequestWithClient(ctx context.Context, client *http.Client, addr, path, contentType string, body []byte, out interface{}) error {
	maxReqBytes := 8 << 20
	if contentType == "application/octet-stream" {
		maxReqBytes = maxTransferChunkSize
	}
	if len(body) > maxReqBytes {
		return fmt.Errorf("transfer request exceeds size limit")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("transfer request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return parseBoundedHTTPError(resp)
	}
	if out == nil {
		return nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 8<<20 {
		return fmt.Errorf("transfer response exceeds size limit")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("expected one transfer response")
	}
	return nil
}

func parseBoundedHTTPError(resp *http.Response) error {
	const maxErrBytes = 4096
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrBytes+1))
	if err != nil {
		return fmt.Errorf("transfer request failed: %s (cannot read receiver error: %v)", resp.Status, err)
	}
	truncated := len(raw) > maxErrBytes
	if truncated {
		raw = raw[:maxErrBytes]
	}
	msg := strings.TrimSpace(string(raw))
	if truncated {
		msg += " [truncated]"
	}
	if msg == "" {
		return &httpStatusError{StatusCode: resp.StatusCode, Message: fmt.Sprintf("transfer request failed: %s", resp.Status)}
	}
	return &httpStatusError{StatusCode: resp.StatusCode, Message: fmt.Sprintf("transfer request failed: %s: %s", resp.Status, msg)}
}

// PingDevice queries a peer's /ping endpoint over HTTPS to inspect its public identity and CA fingerprint.
func PingDevice(addr string, clients ...*http.Client) (*PingResponse, error) {
	var httpClient *http.Client
	if len(clients) > 0 && clients[0] != nil {
		httpClient = clients[0]
	} else {
		httpClient = bootstrapTLSHTTPClient("", 5*time.Second, nil)
		defer httpClient.CloseIdleConnections()
	}

	resp, err := httpClient.Get("https://" + addr + "/ping")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("device returned status: %s", resp.Status)
	}
	var ping PingResponse
	if err := json.NewDecoder(resp.Body).Decode(&ping); err != nil {
		return nil, err
	}
	return &ping, nil
}

// SendFile uploads a complete file and its metadata in a multipart POST over mTLS.
func SendFile(ctx context.Context, addr string, meta FileMetadata, fileData []byte, clients ...*http.Client) error {
	if err := validateFileMetadata(meta); err != nil {
		return err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := mw.WriteField("metadata", string(metaJSON)); err != nil {
		return err
	}
	part, err := mw.CreateFormFile("file", meta.FileName)
	if err != nil {
		return err
	}
	if _, err := part.Write(fileData); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+"/file", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := selectTransferClient(clients).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("whole-file transfer: %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}

	var outcome TransferCompletion
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&outcome); err != nil {
		return err
	}
	switch {
	case outcome.KeepLocal && !outcome.Completed:
		return &KeepLocalError{}
	case outcome.ConflictFile != "" && !outcome.Completed:
		return &SyncConflictError{ConflictFile: outcome.ConflictFile}
	case !outcome.Completed || outcome.FileHash != meta.FileHash:
		return fmt.Errorf("receiver did not verify the whole file")
	default:
		return nil
	}
}

// FetchFileMetadata retrieves a file's current metadata from an authorized peer over mTLS.
func FetchFileMetadata(ctx context.Context, addr, fileName string, clients ...*http.Client) (FileMetadata, error) {
	endpoint := "https://" + addr + "/files/metadata?name=" + url.QueryEscape(fileName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return FileMetadata{}, err
	}
	resp, err := selectTransferClient(clients).Do(req)
	if err != nil {
		return FileMetadata{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return FileMetadata{}, fmt.Errorf("metadata request failed: %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}

	var meta FileMetadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&meta); err != nil {
		return FileMetadata{}, err
	}
	if err := validateFileMetadata(meta); err != nil {
		return FileMetadata{}, err
	}
	return meta, nil
}

// FetchChunkFromAddress downloads a single chunk by SHA-256 digest from a peer and verifies its hash.
func FetchChunkFromAddress(ctx context.Context, addr, chunkHash string, clients ...*http.Client) ([]byte, error) {
	if !validLocationHash(chunkHash) {
		return nil, fmt.Errorf("invalid chunk hash")
	}
	endpoint := "https://" + addr + "/chunks/data?hash=" + url.QueryEscape(chunkHash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := selectTransferClient(clients).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("chunk fetch failed: %s: %s", resp.Status, strings.TrimSpace(string(detail)))
	}

	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxTransferChunkSize+1))
	if err != nil {
		return nil, err
	}
	if len(payload) > maxTransferChunkSize {
		return nil, fmt.Errorf("chunk exceeds transfer limit")
	}
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != chunkHash {
		return nil, fmt.Errorf("downloaded chunk SHA-256 mismatch")
	}
	return payload, nil
}
