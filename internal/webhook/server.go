// Package webhook implements a concurrent in-process HTTP webhook receiver bound to an ephemeral
// port and constant-time HMAC-SHA256 verification for Gitea's X-Gitea-Signature header.
package webhook

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SufferHuj/Gitea/internal/allurex"
)

const (
	defaultMaxPayloadBytes int64 = 1 << 20 // 1 MiB cap per incoming webhook request
	defaultChannelBuffer         = 32
)

// Delivery represents one asynchronous HTTP POST received from Gitea by an isolated test subscription.
type Delivery struct {
	SubscriptionID string
	Event          string
	DeliveryID     string
	Signature      string
	ContentType    string
	Headers        http.Header
	Body           []byte
	ReceivedAt     time.Time
	ResponseStatus int
}

type subConfig struct {
	secret         string
	responseStatus int
	responseBody   string
	bufferSize     int
}

// SubOption customizes a per-test webhook Subscription.
type SubOption func(*subConfig)

// WithSecret configures the expected HMAC-SHA256 secret for Subscription.VerifyHMAC.
func WithSecret(secret string) SubOption {
	return func(c *subConfig) {
		c.secret = secret
	}
}

// WithResponseStatus instructs the receiver to reply with statusCode (e.g. 500 for negative delivery tests).
// For 204 No Content and 304 Not Modified, the response body is automatically cleared per HTTP/1.1 rules.
func WithResponseStatus(statusCode int, responseBody string) SubOption {
	return func(c *subConfig) {
		if statusCode >= 100 && statusCode <= 599 {
			c.responseStatus = statusCode
		}
		if statusCode == http.StatusNoContent || statusCode == http.StatusNotModified {
			c.responseBody = ""
			return
		}
		if responseBody != "" {
			c.responseBody = responseBody
		}
	}
}

// WithBufferSize overrides the per-subscription buffered channel capacity (defaults to 32).
func WithBufferSize(size int) SubOption {
	return func(c *subConfig) {
		if size > 0 {
			c.bufferSize = size
		}
	}
}

// Subscription isolates webhook deliveries routed to `/hooks/<id>` into a dedicated buffered channel.
type Subscription struct {
	id             string
	callbackURL    string
	secret         string
	responseStatus int
	responseBody   string
	ch             chan Delivery
	dropped        atomic.Int64
}

// ID returns the unique route token of this subscription.
func (s *Subscription) ID() string {
	return s.id
}

// CallbackURL returns the full URL reachable from the Gitea Docker container (`http://<callbackHost>:<port>/hooks/<id>`).
func (s *Subscription) CallbackURL() string {
	return s.callbackURL
}

// Secret returns the configured HMAC secret associated with this subscription.
func (s *Subscription) Secret() string {
	return s.secret
}

// DroppedCount returns the number of deliveries dropped due to channel buffer saturation (expected 0).
func (s *Subscription) DroppedCount() int64 {
	return s.dropped.Load()
}

// VerifyHMAC validates `X-Gitea-Signature` of d against this subscription's secret.
func (s *Subscription) VerifyHMAC(d Delivery) error {
	return VerifySignature(s.secret, d.Signature, d.Body)
}

// WaitNext awaits the next asynchronous webhook delivery using `select` and context deadline (zero `time.Sleep`).
// When Allure reporting is active on ctx, a sanitized delivery snapshot is attached automatically.
func (s *Subscription) WaitNext(ctx context.Context, timeout time.Duration) (Delivery, error) {
	waitCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	select {
	case d := <-s.ch:
		attachDeliveryToAllure(ctx, d)
		return d, nil
	case <-waitCtx.Done():
		return Delivery{}, fmt.Errorf("await webhook delivery on %s: %w", s.callbackURL, waitCtx.Err())
	}
}

// Drain returns all deliveries currently buffered in the channel without blocking.
func (s *Subscription) Drain() []Delivery {
	var out []Delivery
	for {
		select {
		case d := <-s.ch:
			out = append(out, d)
		default:
			return out
		}
	}
}

// Server is a concurrent in-process HTTP webhook receiver multiplexed by per-test subscription IDs.
type Server struct {
	callbackHost string
	port         int
	httpServer   *http.Server

	mu   sync.RWMutex
	subs map[string]*Subscription
}

// NewServer binds a TCP listener on bindAddr (typically `0.0.0.0:0` for an ephemeral collision-free port)
// and starts serving `/hooks/{id}` in a background goroutine.
func NewServer(ctx context.Context, bindAddr, callbackHost string) (*Server, error) {
	if strings.TrimSpace(bindAddr) == "" {
		bindAddr = "0.0.0.0:0"
	}
	if strings.TrimSpace(callbackHost) == "" {
		callbackHost = "host.docker.internal"
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", bindAddr)
	if err != nil {
		return nil, fmt.Errorf("listen webhook receiver on %q: %w", bindAddr, err)
	}

	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, fmt.Errorf("unexpected listener address type %T", ln.Addr())
	}

	s := &Server{
		callbackHost: strings.TrimSpace(callbackHost),
		port:         tcpAddr.Port,
		subs:         make(map[string]*Subscription),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/hooks/", s.handleHook)

	s.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
	// Disable HTTP keep-alive on the ephemeral receiver so `Shutdown` returns immediately
	// without waiting on idle client sockets during `t.Cleanup` / `TestMain` teardown.
	s.httpServer.SetKeepAlivesEnabled(false)

	go func() {
		if serveErr := s.httpServer.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "webhook receiver serve error on port %d: %v\n", s.port, serveErr)
		}
	}()

	return s, nil
}

// Port returns the bound TCP port (useful when started on `0.0.0.0:0`).
func (s *Server) Port() int {
	return s.port
}

// Subscribe registers a unique `/hooks/<random-id>` route and returns its isolated Subscription.
func (s *Server) Subscribe(opts ...SubOption) *Subscription {
	cfg := subConfig{
		responseStatus: http.StatusOK,
		responseBody:   `{"received":true}`,
		bufferSize:     defaultChannelBuffer,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	id := randomRouteToken()
	hostPort := net.JoinHostPort(s.callbackHost, strconv.Itoa(s.port))
	sub := &Subscription{
		id:             id,
		callbackURL:    fmt.Sprintf("http://%s/hooks/%s", hostPort, id),
		secret:         cfg.secret,
		responseStatus: cfg.responseStatus,
		responseBody:   cfg.responseBody,
		ch:             make(chan Delivery, cfg.bufferSize),
	}

	s.mu.Lock()
	s.subs[id] = sub
	s.mu.Unlock()

	return sub
}

// Unsubscribe removes the route registration for id.
// The underlying buffered channel is intentionally left open so any in-flight handler goroutine
// never panics on send; garbage collection reclaims it once references drop.
func (s *Server) Unsubscribe(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.subs, id)
	s.mu.Unlock()
}

// Close gracefully shuts down the in-process HTTP server.
func (s *Server) Close(ctx context.Context) error {
	if s == nil || s.httpServer == nil {
		return nil
	}
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/hooks/")
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}

	s.mu.RLock()
	sub, ok := s.subs[id]
	s.mu.RUnlock()
	if !ok {
		http.NotFound(w, r)
		return
	}

	limited := http.MaxBytesReader(w, r.Body, defaultMaxPayloadBytes)
	defer func() {
		_ = limited.Close()
	}()

	rawBody, err := io.ReadAll(limited)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	delivery := Delivery{
		SubscriptionID: sub.id,
		Event:          r.Header.Get("X-Gitea-Event"),
		DeliveryID:     r.Header.Get("X-Gitea-Delivery"),
		Signature:      r.Header.Get("X-Gitea-Signature"),
		ContentType:    r.Header.Get("Content-Type"),
		Headers:        r.Header.Clone(),
		Body:           rawBody,
		ReceivedAt:     time.Now().UTC(),
		ResponseStatus: sub.responseStatus,
	}

	select {
	case sub.ch <- delivery:
	default:
		sub.dropped.Add(1)
	}

	if sub.responseBody != "" && sub.responseStatus != http.StatusNoContent && sub.responseStatus != http.StatusNotModified {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(sub.responseStatus)
		_, _ = w.Write([]byte(sub.responseBody))
		return
	}
	w.WriteHeader(sub.responseStatus)
}

func attachDeliveryToAllure(ctx context.Context, d Delivery) {
	allurex.AttachWebhookDelivery(ctx, allurex.WebhookDeliveryParams{
		SubscriptionID: d.SubscriptionID,
		Event:          d.Event,
		DeliveryID:     d.DeliveryID,
		Signature:      d.Signature,
		ResponseStatus: d.ResponseStatus,
		ReceivedAt:     d.ReceivedAt,
		Headers:        d.Headers,
		Body:           d.Body,
	})
}

func randomRouteToken() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Errorf("crypto/rand.Read: %w", err))
	}
	return hex.EncodeToString(buf)
}
