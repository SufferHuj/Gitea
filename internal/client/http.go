// Package client provides a concurrency-safe Gitea REST API client built on stdlib net/http
// with composable RoundTripper middleware for auth cloning, idempotent retries, and Allure snapshots.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SufferHuj/Gitea/internal/contract"
)

// APIError represents a non-2xx or unexpected HTTP status returned by Gitea REST API.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Message    string
	RawBody    []byte
}

func (e *APIError) Error() string {
	// The decoded message and raw response remain available for explicit assertions.
	path, _, _ := strings.Cut(e.Path, "?")
	return fmt.Sprintf("gitea api %s %s returned %d", e.Method, path, e.StatusCode)
}

// AsAPIError extracts an *APIError from err using errors.AsType.
func AsAPIError(err error) (*APIError, bool) {
	return errors.AsType[*APIError](err)
}

// IsStatus reports whether err wraps an *APIError with the exact HTTP status code.
func IsStatus(err error, statusCode int) bool {
	apiErr, ok := AsAPIError(err)
	return ok && apiErr.StatusCode == statusCode
}

// RawResponse holds a fully read, body-closed HTTP response for status, header, or OpenAPI inspection.
type RawResponse struct {
	Request    *http.Request
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// ValidateOpenAPI validates the captured HTTP response against a live converted OpenAPI 3 specification.
func (r *RawResponse) ValidateOpenAPI(ctx context.Context, spec *contract.OpenAPISpec) error {
	if r == nil {
		return errors.New("raw response is nil")
	}
	return spec.ValidateResponse(ctx, r.Request, r.StatusCode, r.Headers, r.Body)
}

const defaultMaxResponseBodyBytes int64 = 16 << 20 // 16 MiB defensive cap per HTTP response

type clientOptions struct {
	creds            authCredentials
	retryCfg         RetryConfig
	timeout          time.Duration
	maxResponseBytes int64
	baseTransport    http.RoundTripper
	validator        *contract.Validator
}

// Option configures a Client instance using the Functional Options pattern.
type Option func(*clientOptions)

// WithAnonymous configures the client to send unauthenticated requests.
func WithAnonymous() Option {
	return func(o *clientOptions) {
		o.creds = authCredentials{kind: authNone}
	}
}

// WithToken configures Gitea Personal Access Token authentication (`Authorization: token <pat>`).
func WithToken(pat string) Option {
	return func(o *clientOptions) {
		o.creds = authCredentials{
			kind:  authToken,
			token: strings.TrimSpace(pat),
		}
	}
}

// WithBasicAuth configures HTTP Basic authentication (required by Gitea's token creation endpoint).
func WithBasicAuth(username, password string) Option {
	return func(o *clientOptions) {
		o.creds = authCredentials{
			kind:     authBasic,
			username: username,
			password: password,
		}
	}
}

// WithNoRetry disables automatic retries on the client (essential for race/concurrency and negative tests).
func WithNoRetry() Option {
	return func(o *clientOptions) {
		o.retryCfg.MaxAttempts = 1
	}
}

// WithRetryConfig overrides retry parameters for idempotent requests.
func WithRetryConfig(cfg RetryConfig) Option {
	return func(o *clientOptions) {
		o.retryCfg = cfg
	}
}

// WithTimeout sets the per-request HTTP client timeout.
func WithTimeout(d time.Duration) Option {
	return func(o *clientOptions) {
		if d > 0 {
			o.timeout = d
		}
	}
}

// WithBaseTransport overrides the underlying network RoundTripper (useful for unit tests).
func WithBaseTransport(rt http.RoundTripper) Option {
	return func(o *clientOptions) {
		if rt != nil {
			o.baseTransport = rt
		}
	}
}

// WithMaxResponseBytes overrides the defensive upper limit on response body bytes read per call (defaults to 16 MiB).
func WithMaxResponseBytes(limit int64) Option {
	return func(o *clientOptions) {
		if limit > 0 {
			o.maxResponseBytes = limit
		}
	}
}

// Client is a typed, concurrency-safe Gitea REST API client built on stdlib net/http.
type Client struct {
	baseURL    string
	opts       clientOptions
	httpClient *http.Client
}

// New constructs a Gitea API Client with a RoundTripper middleware chain:
// authTransport -> allureTransport -> retryTransport -> baseTransport.
func New(baseURL string, opts ...Option) *Client {
	cfg := clientOptions{
		creds:            authCredentials{kind: authNone},
		retryCfg:         DefaultRetryConfig(),
		timeout:          15 * time.Second,
		maxResponseBytes: defaultMaxResponseBodyBytes,
		baseTransport:    http.DefaultTransport,
		validator:        contract.DefaultValidator(),
	}
	return newClient(strings.TrimRight(strings.TrimSpace(baseURL), "/"), cfg, opts)
}

func newClient(baseURL string, cfg clientOptions, opts []Option) *Client {
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	chain := buildTransportChain(cfg)
	return &Client{
		baseURL: baseURL,
		opts:    cfg,
		httpClient: &http.Client{
			Timeout:   cfg.timeout,
			Transport: chain,
			// Expose the first response and never replay credentials on a redirect.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Clone derives a new Client sharing the base URL and transport defaults,
// with additional functional options overlaid (e.g., switching auth token or disabling retries).
func (c *Client) Clone(opts ...Option) *Client {
	return newClient(c.baseURL, c.opts, opts)
}

// DoRaw executes an HTTP request, guarantees draining/closing of resp.Body, and returns RawResponse.
func (c *Client) DoRaw(
	ctx context.Context,
	method, relPath string,
	query url.Values,
	reqBody any,
) (*RawResponse, error) {
	fullURL := c.buildURL(relPath, query)

	var (
		bodyReader io.Reader = http.NoBody
		rawReqJSON []byte
	)
	if reqBody != nil {
		switch v := reqBody.(type) {
		case []byte:
			rawReqJSON = v
		case string:
			rawReqJSON = []byte(v)
		default:
			encoded, err := json.Marshal(reqBody)
			if err != nil {
				return nil, fmt.Errorf("marshal request body for %s %s: %w", method, relPath, err)
			}
			rawReqJSON = encoded
		}
		bodyReader = bytes.NewReader(rawReqJSON)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build request %s %s: %w", method, relPath, err)
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err // The wrapper includes the URL with its full query string.
		}
		return nil, fmt.Errorf("execute %s %s: %w", method, req.URL.Path, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	respBytes, err := readBoundedBody(resp.Body, c.opts.maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("read response body for %s %s: %w", method, relPath, err)
	}

	// Keep a lightweight request clone with NoBody for OpenAPI route matching.
	reqForRoute := req.Clone(ctx)
	reqForRoute.Body = http.NoBody
	reqForRoute.GetBody = nil
	reqForRoute.ContentLength = 0

	return &RawResponse{
		Request:    reqForRoute,
		StatusCode: resp.StatusCode,
		Headers:    resp.Header.Clone(),
		Body:       respBytes,
	}, nil
}

// DoEmpty executes a request expecting no JSON body decoding (e.g. 204 DELETE/PUT)
// and validates that the HTTP status matches expectedStatuses (or 2xx when omitted).
func (c *Client) DoEmpty(
	ctx context.Context,
	method, relPath string,
	query url.Values,
	reqBody any,
	expectedStatuses ...int,
) (*RawResponse, error) {
	raw, err := c.DoRaw(ctx, method, relPath, query, reqBody)
	if err != nil {
		return nil, err
	}
	if err := checkExpectedStatus(method, relPath, raw, expectedStatuses); err != nil {
		return raw, err
	}
	return raw, nil
}

// DoJSON executes an HTTP request, verifies expected HTTP status codes, unmarshals the JSON response
// into T, and runs struct invariant validation (`validate:"..."`) via go-playground/validator/v10.
func DoJSON[T any](
	ctx context.Context,
	c *Client,
	method, relPath string,
	query url.Values,
	reqBody any,
	expectedStatuses ...int,
) (T, *RawResponse, error) {
	var zero T

	raw, err := c.DoRaw(ctx, method, relPath, query, reqBody)
	if err != nil {
		return zero, nil, err
	}
	if err := checkExpectedStatus(method, relPath, raw, expectedStatuses); err != nil {
		return zero, raw, err
	}

	trimmed := bytes.TrimSpace(raw.Body)
	if len(trimmed) == 0 {
		return zero, raw, fmt.Errorf("decode %s %s response (%d): empty response body where JSON was expected", method, relPath, raw.StatusCode)
	}

	var decoded T
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return zero, raw, fmt.Errorf("decode %s %s response (%d): %w", method, relPath, raw.StatusCode, err)
	}

	if err := c.opts.validator.Validate(&decoded); err != nil {
		return decoded, raw, fmt.Errorf("validate %s %s response DTO: %w", method, relPath, err)
	}
	return decoded, raw, nil
}

func (c *Client) buildURL(relPath string, query url.Values) string {
	path := relPath
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	full := c.baseURL + path
	if len(query) > 0 {
		full += "?" + query.Encode()
	}
	return full
}

func buildTransportChain(cfg clientOptions) http.RoundTripper {
	base := cfg.baseTransport
	if base == nil {
		base = http.DefaultTransport
	}
	retried := &retryTransport{
		cfg:  cfg.retryCfg,
		next: base,
	}
	allured := &allureTransport{
		maxResponseBytes: cfg.maxResponseBytes,
		next:             retried,
	}
	return &authTransport{
		creds: cfg.creds,
		next:  allured,
	}
}

func checkExpectedStatus(method, relPath string, raw *RawResponse, expected []int) error {
	if len(expected) > 0 {
		if slices.Contains(expected, raw.StatusCode) {
			return nil
		}
	} else if raw.StatusCode >= 200 && raw.StatusCode < 300 {
		return nil
	}

	var errPayload struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw.Body, &errPayload)

	return &APIError{
		Method:     method,
		Path:       relPath,
		StatusCode: raw.StatusCode,
		Message:    strings.TrimSpace(errPayload.Message),
		RawBody:    raw.Body,
	}
}
