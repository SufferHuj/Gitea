package client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/SufferHuj/Gitea/internal/allurex"
)

const maxAllureBodySnapshotBytes = 256 << 10 // 256 KiB cap for Allure JSON attachments

type authKind int

const (
	authNone authKind = iota
	authToken
	authBasic
)

type authCredentials struct {
	kind     authKind
	token    string
	username string
	password string
}

// RetryConfig defines retry behavior for transient transport failures on idempotent HTTP methods.
type RetryConfig struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// DefaultRetryConfig returns conservative retry settings suitable for integration tests.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: 80 * time.Millisecond,
		MaxBackoff:     500 * time.Millisecond,
	}
}

type transportCtxKey int

const noRetryCtxKey transportCtxKey = iota + 1

// WithoutRetry returns a derived context that disables automatic retries for all requests using it.
func WithoutRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, noRetryCtxKey, true)
}

func isRetryDisabledInContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	disabled, _ := ctx.Value(noRetryCtxKey).(bool)
	return disabled
}

// authTransport injects Token or Basic credentials on a shallow clone of *http.Request,
// adhering strictly to net/http's RoundTripper immutability contract.
type authTransport struct {
	creds authCredentials
	next  http.RoundTripper
}

func (t *authTransport) RoundTrip(origReq *http.Request) (*http.Response, error) {
	if t.creds.kind == authNone || origReq.Header.Get("Authorization") != "" {
		return t.next.RoundTrip(origReq)
	}

	req := origReq.Clone(origReq.Context())
	switch t.creds.kind {
	case authToken:
		req.Header.Set("Authorization", "token "+t.creds.token)
	case authBasic:
		req.SetBasicAuth(t.creds.username, t.creds.password)
	case authNone:
	}
	return t.next.RoundTrip(req)
}

// allureTransport captures a sanitized snapshot of each logical HTTP call (including transport errors)
// and attaches it to the active Allure step when Allure reporting is active on req.Context().
type allureTransport struct {
	maxResponseBytes int64
	next             http.RoundTripper
}

func (t *allureTransport) RoundTrip(origReq *http.Request) (*http.Response, error) {
	ctx := origReq.Context()
	if !allurex.HTTPAttachmentsEnabled(ctx) || allurex.FromContext(ctx) == nil {
		return t.next.RoundTrip(origReq)
	}

	req := origReq
	var reqBytes []byte
	if origReq.Body != nil && origReq.Body != http.NoBody {
		raw, err := io.ReadAll(origReq.Body)
		_ = origReq.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read request body for allure snapshot: %w", err)
		}
		reqBytes = raw
		req = origReq.Clone(ctx)
		req.Body = io.NopCloser(bytes.NewReader(reqBytes))
		req.ContentLength = int64(len(reqBytes))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(reqBytes)), nil
		}
	}

	start := time.Now()
	resp, err := t.next.RoundTrip(req)
	durationMs := time.Since(start).Milliseconds()

	if err != nil {
		allurex.AttachHTTPExchange(ctx, allurex.HTTPExchangeParams{
			Name:           fmt.Sprintf("%s %s (TRANSPORT ERROR)", req.Method, req.URL.Path),
			Method:         req.Method,
			URL:            req.URL.String(),
			RequestHeaders: req.Header,
			RequestBody:    capSnapshotBytes(reqBytes),
			StatusCode:     0,
			DurationMs:     durationMs,
			ResponseBody:   []byte(err.Error()),
		})
		return nil, err
	}

	var respBytes []byte
	if resp.Body != nil && resp.Body != http.NoBody {
		raw, readErr := readBoundedBody(resp.Body, t.maxResponseBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read response body for allure snapshot: %w", readErr)
		}
		respBytes = raw
		resp.Body = io.NopCloser(bytes.NewReader(respBytes))
	}

	allurex.AttachHTTPExchange(ctx, allurex.HTTPExchangeParams{
		Name:            fmt.Sprintf("%s %s (%d)", req.Method, req.URL.Path, resp.StatusCode),
		Method:          req.Method,
		URL:             req.URL.String(),
		RequestHeaders:  req.Header,
		RequestBody:     capSnapshotBytes(reqBytes),
		StatusCode:      resp.StatusCode,
		DurationMs:      durationMs,
		ResponseHeaders: resp.Header,
		ResponseBody:    capSnapshotBytes(respBytes),
	})

	return resp, nil
}

// retryTransport retries ONLY idempotent methods (GET, HEAD, OPTIONS) on transient network errors
// or gateway unavailability (502, 503, 504). It NEVER retries POST/PUT/PATCH/DELETE or 500 errors,
// preventing hidden SUT concurrency bugs and duplicate side-effects.
type retryTransport struct {
	cfg  RetryConfig
	next http.RoundTripper
}

func (t *retryTransport) RoundTrip(origReq *http.Request) (*http.Response, error) {
	maxAttempts := t.cfg.MaxAttempts
	if maxAttempts <= 1 || !isIdempotentMethod(origReq.Method) || isRetryDisabledInContext(origReq.Context()) {
		return t.next.RoundTrip(origReq)
	}

	backoff := t.cfg.InitialBackoff
	if backoff <= 0 {
		backoff = 50 * time.Millisecond
	}

	var (
		lastResp *http.Response
		lastErr  error
	)

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attemptReq, prepErr := cloneRequestForAttempt(origReq, attempt)
		if prepErr != nil {
			return nil, prepErr
		}

		lastResp, lastErr = t.next.RoundTrip(attemptReq)
		if lastErr == nil {
			if !isRetryableStatus(lastResp.StatusCode) || attempt == maxAttempts {
				return lastResp, nil
			}
			drainAndClose(lastResp.Body)
		} else if origReq.Context().Err() != nil || attempt == maxAttempts {
			// If caller context is already canceled/timed out or retries are exhausted, abort immediately.
			return nil, lastErr
		}

		if err := waitBackoff(origReq.Context(), backoff); err != nil {
			return nil, err
		}
		backoff *= 2
		if t.cfg.MaxBackoff > 0 && backoff > t.cfg.MaxBackoff {
			backoff = t.cfg.MaxBackoff
		}
	}

	return lastResp, lastErr
}

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultMaxResponseBodyBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body exceeded %d byte safety limit", limit)
	}
	return data, nil
}

func capSnapshotBytes(raw []byte) []byte {
	if len(raw) <= maxAllureBodySnapshotBytes {
		return raw
	}
	suffix := []byte("\n...[TRUNCATED]")
	out := make([]byte, 0, maxAllureBodySnapshotBytes+len(suffix))
	out = append(out, raw[:maxAllureBodySnapshotBytes]...)
	out = append(out, suffix...)
	return out
}

func cloneRequestForAttempt(origReq *http.Request, attempt int) (*http.Request, error) {
	if attempt == 1 {
		return origReq, nil
	}
	cloned := origReq.Clone(origReq.Context())
	if origReq.Body != nil && origReq.Body != http.NoBody {
		if origReq.GetBody == nil {
			return nil, fmt.Errorf("cannot retry request %s %s: GetBody is nil", origReq.Method, origReq.URL.Path)
		}
		freshBody, err := origReq.GetBody()
		if err != nil {
			return nil, fmt.Errorf("reopen request body for retry: %w", err)
		}
		cloned.Body = freshBody
	}
	return cloned, nil
}

func isIdempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func drainAndClose(rc io.ReadCloser) {
	if rc == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, 64<<10))
	_ = rc.Close()
}

func waitBackoff(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
