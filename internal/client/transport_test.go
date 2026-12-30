package client_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/allure-framework/allure-go/commons/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/client"
)

type pingDTO struct {
	ID   int64  `json:"id"   validate:"required,gt=0"`
	Name string `json:"name" validate:"required"`
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestClient_RetriesIdempotentMethodsOn502_503_504_AndNetworkErrors(t *testing.T) {
	t.Parallel()

	t.Run("GET recovers after 503 and 502", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch attempts.Add(1) {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"message":"temporary gateway outage"}`))
			case 2:
				w.WriteHeader(http.StatusBadGateway)
			default:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":7,"name":"recovered"}`))
			}
		}))
		t.Cleanup(srv.Close)

		c := client.New(
			srv.URL,
			client.WithRetryConfig(client.RetryConfig{
				MaxAttempts:    3,
				InitialBackoff: 10 * time.Millisecond,
				MaxBackoff:     30 * time.Millisecond,
			}),
		)

		dto, raw, err := client.DoJSON[pingDTO](t.Context(), c, http.MethodGet, "/api/v1/ping", nil, nil, http.StatusOK)
		require.NoError(t, err)
		assert.Equal(t, int32(3), attempts.Load())
		assert.Equal(t, http.StatusOK, raw.StatusCode)
		assert.Equal(t, int64(7), dto.ID)
		assert.Equal(t, "recovered", dto.Name)
	})

	t.Run("HEAD recovers after 504 Gateway Timeout", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		c := client.New(srv.URL, client.WithRetryConfig(client.RetryConfig{
			MaxAttempts:    2,
			InitialBackoff: 5 * time.Millisecond,
		}))

		raw, err := c.DoEmpty(t.Context(), http.MethodHead, "/api/v1/ping", nil, nil, http.StatusOK)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, raw.StatusCode)
		assert.Equal(t, int32(2), attempts.Load())
	})

	t.Run("GET recovers after transient transport error", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		flakyRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return nil, errors.New("simulated connection reset by peer")
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(`{"id":11,"name":"net-ok"}`)),
				Request:    req,
			}, nil
		})

		c := client.New(
			"http://127.0.0.1:3000",
			client.WithBaseTransport(flakyRT),
			client.WithRetryConfig(client.RetryConfig{
				MaxAttempts:    2,
				InitialBackoff: 5 * time.Millisecond,
			}),
		)

		dto, _, err := client.DoJSON[pingDTO](t.Context(), c, http.MethodGet, "/api/v1/ping", nil, nil, http.StatusOK)
		require.NoError(t, err)
		assert.Equal(t, int32(2), attempts.Load())
		assert.Equal(t, int64(11), dto.ID)
	})
}

func TestClient_NeverRetriesPOSTOr500(t *testing.T) {
	t.Parallel()

	t.Run("POST on 503 executes once", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"service unavailable"}`))
		}))
		t.Cleanup(srv.Close)

		c := client.New(srv.URL, client.WithRetryConfig(client.RetryConfig{
			MaxAttempts:    3,
			InitialBackoff: 5 * time.Millisecond,
		}))

		_, _, err := client.DoJSON[pingDTO](t.Context(), c, http.MethodPost, "/api/v1/items", nil, map[string]string{"name": "x"})
		require.Error(t, err)
		assert.True(t, client.IsStatus(err, http.StatusServiceUnavailable))
		assert.Equal(t, int32(1), attempts.Load(), "non-idempotent POST must never be retried")
	})

	t.Run("GET on 500 executes once to expose SUT bugs", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"internal panic"}`))
		}))
		t.Cleanup(srv.Close)

		c := client.New(srv.URL, client.WithRetryConfig(client.RetryConfig{
			MaxAttempts:    3,
			InitialBackoff: 5 * time.Millisecond,
		}))

		_, _, err := client.DoJSON[pingDTO](t.Context(), c, http.MethodGet, "/api/v1/items", nil, nil)
		require.Error(t, err)
		assert.True(t, client.IsStatus(err, http.StatusInternalServerError))
		assert.Equal(t, int32(1), attempts.Load(), "500 Internal Server Error must not be masked by retry")
	})

	t.Run("WithNoRetry and WithoutRetry disable GET retries on 503", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(srv.Close)

		cNoRetry := client.New(srv.URL, client.WithNoRetry())
		_, err := cNoRetry.DoEmpty(t.Context(), http.MethodGet, "/api/v1/ping", nil, nil)
		require.Error(t, err)
		assert.Equal(t, int32(1), attempts.Load())

		cDefault := client.New(srv.URL)
		_, err = cDefault.DoEmpty(client.WithoutRetry(t.Context()), http.MethodGet, "/api/v1/ping", nil, nil)
		require.Error(t, err)
		assert.Equal(t, int32(2), attempts.Load())
	})
}

func TestClient_RetryAbortsImmediatelyOnContextCancel(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)

	c := client.New(srv.URL, client.WithRetryConfig(client.RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: 5 * time.Second,
		MaxBackoff:     5 * time.Second,
	}))

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := c.DoEmpty(ctx, http.MethodGet, "/api/v1/ping", nil, nil)
	require.Error(t, err)
	assert.Less(t, time.Since(start), time.Second)
}

func TestClient_AuthImmutabilityAndAllureRedaction(t *testing.T) {
	t.Parallel()

	t.Run("authTransport does not mutate caller request headers and redacts Allure snapshot", func(t *testing.T) {
		t.Parallel()

		var seenAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":99,"name":"pat","sha1":"ultra-secret-pat-sha1"}`))
		}))
		t.Cleanup(srv.Close)

		memWriter := writer.NewInMemoryWriter()
		c := client.New(srv.URL, client.WithToken("live-pat-token-12345"))

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			dto, raw, err := client.DoJSON[pingDTO](
				ctx,
				c,
				http.MethodPost,
				"/api/v1/tokens",
				nil,
				map[string]string{"password": "user-plain-password"},
				http.StatusCreated,
			)
			require.NoError(t, err)
			assert.Equal(t, int64(99), dto.ID)
			// Verify original request header stored prior to authTransport was never mutated in place.
			assert.Empty(t, raw.Request.Header.Get("Authorization"))
		}, allure.WithWriter(memWriter))

		assert.Equal(t, "token live-pat-token-12345", seenAuth)

		snap := memWriter.Snapshot()
		require.Len(t, snap.Attachments, 1)
		for _, raw := range snap.Attachments {
			text := string(raw)
			assert.NotContains(t, text, "live-pat-token-12345")
			assert.NotContains(t, text, "user-plain-password")
			assert.NotContains(t, text, "ultra-secret-pat-sha1")
			assert.Contains(t, text, allurex.RedactedPlaceholder)
		}
	})

	t.Run("allureTransport records diagnostic attachment on fatal transport error", func(t *testing.T) {
		t.Parallel()

		failRT := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused: password=untrusted-text")
		})

		memWriter := writer.NewInMemoryWriter()
		c := client.New(
			"http://127.0.0.1:1",
			client.WithBaseTransport(failRT),
			client.WithToken("secret-token-on-error"),
			client.WithNoRetry(),
		)

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			_, err := c.DoEmpty(ctx, http.MethodGet, "/api/v1/health", nil, nil)
			require.Error(t, err)
		}, allure.WithWriter(memWriter))

		snap := memWriter.Snapshot()
		require.Len(t, snap.Attachments, 1)
		for _, raw := range snap.Attachments {
			text := string(raw)
			assert.NotContains(t, text, "secret-token-on-error")
			assert.Contains(t, text, `"status_code": 0`)
			assert.NotContains(t, text, "untrusted-text")
		}
	})
}

func TestClient_DoJSON_RejectsEmptyBodyEvenForSliceTarget(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c := client.New(srv.URL, client.WithNoRetry())
	_, _, err := client.DoJSON[[]pingDTO](t.Context(), c, http.MethodGet, "/api/v1/items", nil, nil, http.StatusOK)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty response body where JSON was expected")
}

func TestClient_RejectsOversizedResponseBody(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("a"), 256))
	}))
	t.Cleanup(srv.Close)

	c := client.New(srv.URL, client.WithNoRetry(), client.WithMaxResponseBytes(64))

	// Direct DoRaw path enforces defensive response size cap.
	_, err := c.DoRaw(t.Context(), http.MethodGet, "/api/v1/huge", nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeded 64 byte safety limit")

	// Allure-instrumented RoundTripper path enforces the same defensive cap.
	memWriter := writer.NewInMemoryWriter()
	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		_, allureErr := c.DoRaw(ctx, http.MethodGet, "/api/v1/huge", nil, nil)
		require.Error(t, allureErr)
		assert.Contains(t, allureErr.Error(), "exceeded 64 byte safety limit")
	}, allure.WithWriter(memWriter))
}

func TestClient_APIErrorFormatting_Clone_BasicAuth_Timeout_AndAnonymous(t *testing.T) {
	t.Parallel()

	// Do not echo server messages, raw response bodies or query parameters.
	assert.Equal(t, "gitea api POST /api/v1/repos returned 409", (&client.APIError{
		Method:     http.MethodPost,
		Path:       "/api/v1/repos",
		StatusCode: http.StatusConflict,
		Message:    "repo already exists",
	}).Error())
	assert.Equal(t, "gitea api GET /api/v1/x returned 502", (&client.APIError{
		Method:     http.MethodGet,
		Path:       "/api/v1/x?token=private-value",
		StatusCode: http.StatusBadGateway,
		RawBody:    []byte("  bad gateway raw  "),
	}).Error())
	assert.Equal(t, "gitea api DELETE /api/v1/x returned 404", (&client.APIError{
		Method:     http.MethodDelete,
		Path:       "/api/v1/x",
		StatusCode: http.StatusNotFound,
	}).Error())

	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	base := client.New(srv.URL, client.WithNoRetry(), client.WithTimeout(2*time.Second))
	basic := base.Clone(client.WithBasicAuth("admin", "pass"))
	_, err := basic.DoEmpty(t.Context(), http.MethodGet, "/api/v1/user", nil, nil, http.StatusOK)
	require.NoError(t, err)
	assert.Contains(t, seenAuth, "Basic ")

	anon := basic.Clone(client.WithAnonymous())
	_, err = anon.DoEmpty(t.Context(), http.MethodGet, "/api/v1/version", nil, nil, http.StatusOK)
	require.NoError(t, err)
	assert.Empty(t, seenAuth)
}

func TestClientReturnsFirstRedirect(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
		}
	}))
	t.Cleanup(srv.Close)
	base := client.New(srv.URL, client.WithToken("example"))
	for _, c := range []*client.Client{base, base.Clone(client.WithBasicAuth("user", "example"))} {
		raw, err := c.DoRaw(t.Context(), http.MethodPost, "/start", nil, "example")
		require.NoError(t, err)
		assert.Equal(t, http.StatusTemporaryRedirect, raw.StatusCode)
		assert.Nil(t, raw.Request.GetBody)
		assert.Zero(t, raw.Request.ContentLength)
	}
	assert.Equal(t, int32(2), calls.Load())
}
