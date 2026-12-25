package allurex

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
)

const maxWebhookSnapshotBytes = 256 << 10 // 256 KiB cap for inbound webhook payload snapshots

// Standard layer and severity values used across test suites.
const (
	LayerUnit        = "unit"
	LayerSmoke       = "smoke"
	LayerAPI         = "api"
	LayerWorkflow    = "workflow"
	LayerWebhook     = "webhook"
	LayerConcurrency = "concurrency"

	SeverityBlocker  = "blocker"
	SeverityCritical = "critical"
	SeverityNormal   = "normal"
	SeverityMinor    = "minor"

	RedactedPlaceholder = "[REDACTED]"
)

type ctxKey int

const (
	safeContextKey ctxKey = iota + 1
	disableHTTPAttachKey
)

var (
	sensitiveHeaders = map[string]struct{}{
		"authorization":       {},
		"proxy-authorization": {},
		"cookie":              {},
		"set-cookie":          {},
		"x-api-key":           {},
		"x-gitea-otp":         {},
	}

	sensitiveJSONKeys = map[string]struct{}{
		"password":      {},
		"passwd":        {},
		"new_password":  {},
		"old_password":  {},
		"secret":        {},
		"token":         {},
		"access_token":  {},
		"refresh_token": {},
		"sha1":          {},
		"authorization": {},
		"client_secret": {},
		"private_key":   {},
		"token_hash":    {},
		"token_salt":    {},
	}

	authTextPattern = regexp.MustCompile(`(?i)(authorization\s*:\s*\S+\s+)\S+|(\b(?:bearer|token|basic)\s+)[A-Za-z0-9._\-+/=]{8,}`)
	urlCredsPattern = regexp.MustCompile(`(?i)(https?://[^/\s:@]+:)([^@\s/]+)(@)`)
)

// SafeContext synchronizes writes to an underlying *allure.Context across goroutines
// so concurrent attachments or helper calls remain race-free under `go test -race`.
type SafeContext struct {
	mu  *sync.Mutex
	raw *allure.Context
}

// HTTPExchangeParams groups input fields for AttachHTTPExchange, avoiding error-prone positional arguments.
type HTTPExchangeParams struct {
	Name            string
	Method          string
	URL             string
	RequestHeaders  http.Header
	RequestBody     []byte
	StatusCode      int
	DurationMs      int64
	ResponseHeaders http.Header
	ResponseBody    []byte
}

// HTTPExchangeSnapshot captures a sanitized HTTP request/response pair for Allure reporting.
type HTTPExchangeSnapshot struct {
	Method          string              `json:"method"`
	URL             string              `json:"url"`
	RequestHeaders  map[string][]string `json:"request_headers,omitempty"`
	RequestBody     any                 `json:"request_body,omitempty"`
	StatusCode      int                 `json:"status_code"`
	DurationMs      int64               `json:"duration_ms"`
	ResponseHeaders map[string][]string `json:"response_headers,omitempty"`
	ResponseBody    any                 `json:"response_body,omitempty"`
}

// WebhookDeliveryParams groups fields of an inbound webhook delivery for Allure attachment.
type WebhookDeliveryParams struct {
	SubscriptionID string
	Event          string
	DeliveryID     string
	Signature      string
	ResponseStatus int
	ReceivedAt     time.Time
	Headers        http.Header
	Body           []byte
}

// WebhookDeliverySnapshot captures a sanitized inbound webhook delivery for Allure reporting.
type WebhookDeliverySnapshot struct {
	SubscriptionID string              `json:"subscription_id"`
	Event          string              `json:"event"`
	DeliveryID     string              `json:"delivery_id"`
	Signature      string              `json:"signature"`
	ResponseStatus int                 `json:"response_status"`
	ReceivedAt     time.Time           `json:"received_at"`
	Headers        map[string][]string `json:"headers,omitempty"`
	Payload        any                 `json:"payload,omitempty"`
}

// WithLayer attaches the architectural test layer label (`smoke`, `api`, `workflow`, `webhook`, `concurrency`).
func WithLayer(layer string) allure.Option {
	return allure.WithLabel("layer", layer)
}

// NewContext binds a thread-safe Allure wrapper onto `t.Context()`, preserving Go 1.24+
// automatic test cancellation while enabling step/attachment propagation through `context.Context`.
func NewContext(t *testing.T, a *allure.Context) context.Context {
	t.Helper()
	return WithContext(t.Context(), a)
}

// WithContext attaches an *allure.Context to an arbitrary context.Context.
func WithContext(ctx context.Context, a *allure.Context) context.Context {
	if a == nil {
		return ctx
	}
	sc := &SafeContext{
		mu:  &sync.Mutex{},
		raw: a,
	}
	return context.WithValue(ctx, safeContextKey, sc)
}

// FromContext extracts the active *SafeContext, or nil when running outside an Allure test wrapper.
func FromContext(ctx context.Context) *SafeContext {
	if ctx == nil {
		return nil
	}
	sc, _ := ctx.Value(safeContextKey).(*SafeContext)
	return sc
}

// WithoutHTTPAttachments disables per-request HTTP attachments for high-concurrency burst
// blocks (e.g. `errgroup` race tests), avoiding report spam and cross-goroutine step contention.
func WithoutHTTPAttachments(ctx context.Context) context.Context {
	return context.WithValue(ctx, disableHTTPAttachKey, true)
}

// HTTPAttachmentsEnabled reports whether automatic HTTP exchange attachments are active on ctx.
func HTTPAttachmentsEnabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	disabled, _ := ctx.Value(disableHTTPAttachKey).(bool)
	return !disabled
}

// Step executes fn inside a named Allure step when an Allure context is present,
// or executes fn directly when running in plain unit tests.
// Avoid calling Step concurrently from child goroutines sharing the same parent context;
// use AttachJSON or summary attachments after goroutines join.
func Step(ctx context.Context, name string, fn func(stepCtx context.Context)) {
	sc := FromContext(ctx)
	if sc == nil || sc.raw == nil {
		fn(ctx)
		return
	}

	sc.raw.Step(name, func(child *allure.Context) {
		childSC := &SafeContext{
			mu:  sc.mu,
			raw: child,
		}
		stepCtx := context.WithValue(ctx, safeContextKey, childSC)
		fn(stepCtx)
	})
}

// AttachJSON sanitizes sensitive JSON fields (`sha1`, `secret`, `password`, `token`, etc.)
// and attaches formatted JSON to the active Allure test or step in a mutex-protected call.
func AttachJSON(ctx context.Context, name string, raw []byte) {
	sc := FromContext(ctx)
	if sc == nil || sc.raw == nil {
		return
	}
	sanitized := RedactJSON(raw)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.raw.Attachment(name, sanitized, "application/json")
}

// AttachText sanitizes bearer/token/basic patterns and attaches plain text to the active Allure scope.
func AttachText(ctx context.Context, name, content string) {
	sc := FromContext(ctx)
	if sc == nil || sc.raw == nil {
		return
	}
	sanitized := RedactText(content)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.raw.Attachment(name, []byte(sanitized), "text/plain")
}

// AttachHTTPExchange sanitizes headers, URL credentials, and bodies of an HTTP call and attaches
// a single structured JSON artifact when HTTP attachments are enabled on ctx.
func AttachHTTPExchange(ctx context.Context, p HTTPExchangeParams) {
	if !HTTPAttachmentsEnabled(ctx) {
		return
	}
	sc := FromContext(ctx)
	if sc == nil || sc.raw == nil {
		return
	}

	snap := HTTPExchangeSnapshot{
		Method:          p.Method,
		URL:             RedactURL(p.URL),
		RequestHeaders:  RedactHeaders(p.RequestHeaders),
		RequestBody:     redactBodyValue(p.RequestBody),
		StatusCode:      p.StatusCode,
		DurationMs:      p.DurationMs,
		ResponseHeaders: RedactHeaders(p.ResponseHeaders),
		ResponseBody:    redactBodyValue(p.ResponseBody),
	}

	encoded, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}

	name := p.Name
	if name == "" {
		name = p.Method + " " + snap.URL
	}

	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.raw.Attachment(name, encoded, "application/json")
}

// AttachWebhookDelivery sanitizes headers and payload (both JSON and non-JSON, capped at 256 KiB)
// of an inbound webhook delivery in a single pass and attaches a JSON snapshot to Allure.
func AttachWebhookDelivery(ctx context.Context, p WebhookDeliveryParams) {
	if !HTTPAttachmentsEnabled(ctx) {
		return
	}
	sc := FromContext(ctx)
	if sc == nil || sc.raw == nil {
		return
	}

	cappedBody := p.Body
	if len(cappedBody) > maxWebhookSnapshotBytes {
		cappedBody = append(cappedBody[:maxWebhookSnapshotBytes:maxWebhookSnapshotBytes], []byte(" ...[truncated]")...)
	}

	snap := WebhookDeliverySnapshot{
		SubscriptionID: p.SubscriptionID,
		Event:          p.Event,
		DeliveryID:     p.DeliveryID,
		Signature:      p.Signature,
		ResponseStatus: p.ResponseStatus,
		ReceivedAt:     p.ReceivedAt,
		Headers:        RedactHeaders(p.Headers),
		Payload:        redactBodyValue(cappedBody),
	}

	encoded, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}

	name := "webhook [" + p.Event + "] " + p.DeliveryID
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.raw.Attachment(name, encoded, "application/json")
}

// RedactURL masks userinfo passwords embedded in URLs (`http://user:pass@host` -> `http://user:[REDACTED]@host`).
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.User == nil {
		return RedactText(rawURL)
	}
	if _, hasPass := u.User.Password(); !hasPass {
		return rawURL
	}
	username := u.User.Username()
	u.User = nil
	s := u.String()
	prefix := u.Scheme + "://"
	if strings.HasPrefix(s, prefix) {
		return prefix + username + ":" + RedactedPlaceholder + "@" + strings.TrimPrefix(s, prefix)
	}
	return RedactText(rawURL)
}

// RedactHeaders returns a deep copy of h with sensitive authentication/cookie headers masked.
func RedactHeaders(h http.Header) map[string][]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h))
	for k, vals := range h {
		if _, sensitive := sensitiveHeaders[strings.ToLower(strings.TrimSpace(k))]; sensitive {
			out[k] = []string{RedactedPlaceholder}
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	return out
}

// RedactJSON parses raw JSON (preserving exact integer precision via json.Number),
// recursively masks sensitive keys and embedded credential strings, and returns indented JSON bytes.
// If raw is not valid JSON, it falls back to text token redaction.
func RedactJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return []byte(RedactText(string(trimmed)))
	}

	redacted := redactValue(parsed)
	out, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return []byte(RedactText(string(trimmed)))
	}
	return out
}

// RedactText masks inline `Authorization:` headers, `Bearer`/`token`/`Basic` credentials,
// and embedded `http(s)://user:pass@host` credentials in plain text.
func RedactText(s string) string {
	maskedURLs := urlCredsPattern.ReplaceAllString(s, "${1}"+RedactedPlaceholder+"${3}")
	return authTextPattern.ReplaceAllStringFunc(maskedURLs, func(match string) string {
		if idx := strings.LastIndex(match, " "); idx != -1 {
			return match[:idx+1] + RedactedPlaceholder
		}
		return RedactedPlaceholder
	})
}

func redactBodyValue(raw []byte) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return RedactText(string(trimmed))
	}
	return redactValue(parsed)
}

func redactValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			if isSensitiveKey(k) {
				out[k] = RedactedPlaceholder
				continue
			}
			out[k] = redactValue(val)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactValue(item)
		}
		return out
	case string:
		return RedactText(typed)
	default:
		return v
	}
}

func isSensitiveKey(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	_, ok := sensitiveJSONKeys[normalized]
	return ok
}
