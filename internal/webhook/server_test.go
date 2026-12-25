package webhook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/allure-framework/allure-go/commons/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/webhook"
)

func TestServer_ConcurrentSubscriptionRoutingAndUnsubscribe(t *testing.T) {
	t.Parallel()

	srv, err := webhook.NewServer(t.Context(), "127.0.0.1:0", "127.0.0.1")
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Close(cleanCtx)
	})
	assert.Positive(t, srv.Port())

	const subscribers = 8
	subs := make([]*webhook.Subscription, subscribers)
	for i := range subscribers {
		subs[i] = srv.Subscribe(webhook.WithSecret("secret-for-worker"))
	}

	httpClient := &http.Client{Timeout: 3 * time.Second}
	var wg sync.WaitGroup
	errCh := make(chan error, subscribers)

	for i := range subscribers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := []byte(`{"worker_id":"` + subs[idx].ID() + `"}`)
			sig := webhook.ComputeHMACSHA256Hex("secret-for-worker", body)

			req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, subs[idx].CallbackURL(), bytes.NewReader(body))
			if reqErr != nil {
				errCh <- reqErr
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Gitea-Event", "issues")
			req.Header.Set("X-Gitea-Delivery", "uuid-"+subs[idx].ID())
			req.Header.Set("X-Gitea-Signature", sig)

			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				errCh <- doErr
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}(i)
	}
	wg.Wait()
	close(errCh)
	for sendErr := range errCh {
		require.NoError(t, sendErr)
	}

	for i := range subscribers {
		d, waitErr := subs[i].WaitNext(t.Context(), 2*time.Second)
		require.NoError(t, waitErr)
		require.NoError(t, subs[i].VerifyHMAC(d))
		assert.Equal(t, subs[i].ID(), d.SubscriptionID)
		assert.Equal(t, "uuid-"+subs[i].ID(), d.DeliveryID)
		assert.Zero(t, subs[i].DroppedCount())

		srv.Unsubscribe(subs[i].ID())
	}

	// Unsubscribed route must return 404 Not Found.
	req404, err := http.NewRequestWithContext(t.Context(), http.MethodPost, subs[0].CallbackURL(), bytes.NewBufferString(`{}`))
	require.NoError(t, err)
	resp404, err := httpClient.Do(req404)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp404.Body)
	_ = resp404.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp404.StatusCode)
}

func TestServer_CustomStatus500_MethodGuard_BodyLimit_AndTimeout(t *testing.T) {
	t.Parallel()

	srv, err := webhook.NewServer(t.Context(), "127.0.0.1:0", "127.0.0.1")
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Close(cleanCtx)
	})

	sub500 := srv.Subscribe(
		webhook.WithSecret("s500"),
		webhook.WithResponseStatus(http.StatusInternalServerError, `{"error":"simulated failure"}`),
	)
	httpClient := &http.Client{Timeout: 3 * time.Second}

	// 1. GET instead of POST returns 405 Method Not Allowed.
	getReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, sub500.CallbackURL(), http.NoBody)
	require.NoError(t, err)
	getResp, err := httpClient.Do(getReq)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, getResp.Body)
	_ = getResp.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, getResp.StatusCode)

	// 2. POST to sub500 returns configured 500 while still delivering payload to the test channel.
	postReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, sub500.CallbackURL(), bytes.NewBufferString(`{"ping":1}`))
	require.NoError(t, err)
	postResp, err := httpClient.Do(postReq)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, postResp.Body)
	_ = postResp.Body.Close()
	assert.Equal(t, http.StatusInternalServerError, postResp.StatusCode)

	got, err := sub500.WaitNext(t.Context(), time.Second)
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, got.ResponseStatus)

	// 3. Oversized payload (> 1 MiB) is rejected with 413 Request Entity Too Large.
	oversized := bytes.Repeat([]byte("a"), (1<<20)+1024)
	bigReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, sub500.CallbackURL(), bytes.NewReader(oversized))
	require.NoError(t, err)
	bigResp, err := httpClient.Do(bigReq)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, bigResp.Body)
	_ = bigResp.Body.Close()
	assert.Equal(t, http.StatusRequestEntityTooLarge, bigResp.StatusCode)

	// 4. WaitNext times out promptly via context deadline without blocking.
	start := time.Now()
	_, waitErr := sub500.WaitNext(t.Context(), 40*time.Millisecond)
	require.Error(t, waitErr)
	assert.Less(t, time.Since(start), time.Second)
}

func TestServer_BufferOverflow_Drain_NoContent204_AndInvalidRoutes(t *testing.T) {
	t.Parallel()

	srv, err := webhook.NewServer(t.Context(), "127.0.0.1:0", "127.0.0.1")
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Close(cleanCtx)
	})

	httpClient := &http.Client{Timeout: 3 * time.Second}

	// 1. Malformed paths (`/hooks/` and nested `/hooks/a/b`) must return 404 Not Found.
	for _, badPath := range []string{"/hooks/", "/hooks/sub/nested"} {
		url := fmt.Sprintf("http://127.0.0.1:%d%s", srv.Port(), badPath)
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewBufferString(`{}`))
		require.NoError(t, reqErr)
		resp, doErr := httpClient.Do(req)
		require.NoError(t, doErr)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "unexpected status for path %s", badPath)
	}

	// 2. Bounded buffer (capacity 2) drops excess bursts without blocking HTTP handlers; Drain empties FIFO.
	subSmall := srv.Subscribe(
		webhook.WithSecret("overflow-secret"),
		webhook.WithBufferSize(2),
	)
	assert.Equal(t, "overflow-secret", subSmall.Secret())

	for seq := range 4 {
		body := fmt.Appendf(nil, `{"seq":%d}`, seq)
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, subSmall.CallbackURL(), bytes.NewReader(body))
		require.NoError(t, reqErr)
		req.Header.Set("X-Gitea-Delivery", fmt.Sprintf("d-%d", seq))
		resp, doErr := httpClient.Do(req)
		require.NoError(t, doErr)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	}

	assert.Equal(t, int64(2), subSmall.DroppedCount())
	drained := subSmall.Drain()
	require.Len(t, drained, 2)
	assert.Equal(t, "d-0", drained[0].DeliveryID)
	assert.Equal(t, "d-1", drained[1].DeliveryID)
	assert.Empty(t, subSmall.Drain())

	// 3. 204 No Content responds without body (HTTP/1.1 compliance).
	sub204 := srv.Subscribe(webhook.WithResponseStatus(http.StatusNoContent, ""))
	req204, err := http.NewRequestWithContext(t.Context(), http.MethodPost, sub204.CallbackURL(), bytes.NewBufferString(`{"ok":true}`))
	require.NoError(t, err)
	resp204, err := httpClient.Do(req204)
	require.NoError(t, err)
	body204, readErr := io.ReadAll(resp204.Body)
	_ = resp204.Body.Close()
	require.NoError(t, readErr)
	assert.Equal(t, http.StatusNoContent, resp204.StatusCode)
	assert.Empty(t, body204)
}

func TestServer_WaitNext_AllureAttachmentRedactsJSONAndPreservesNonJSON(t *testing.T) {
	t.Parallel()

	srv, err := webhook.NewServer(t.Context(), "127.0.0.1:0", "127.0.0.1")
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Close(cleanCtx)
	})

	sub := srv.Subscribe(webhook.WithSecret("allure-wh-secret"))
	httpClient := &http.Client{Timeout: 3 * time.Second}
	memWriter := writer.NewInMemoryWriter()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)

		// 1. JSON webhook containing sensitive keys and Authorization header.
		jsonBody := []byte(`{"action":"opened","secret":"json-hook-secret","sha1":"pat-sha1-value"}`)
		reqJSON, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, sub.CallbackURL(), bytes.NewReader(jsonBody))
		require.NoError(t, reqErr)
		reqJSON.Header.Set("Content-Type", "application/json")
		reqJSON.Header.Set("Authorization", "Bearer header-jwt-secret-value")
		reqJSON.Header.Set("X-Gitea-Event", "issues")
		reqJSON.Header.Set("X-Gitea-Delivery", "uuid-json-1")
		resp1, doErr := httpClient.Do(reqJSON)
		require.NoError(t, doErr)
		_, _ = io.Copy(io.Discard, resp1.Body)
		_ = resp1.Body.Close()

		_, waitErr := sub.WaitNext(ctx, time.Second)
		require.NoError(t, waitErr)

		// 2. Non-JSON form/text webhook containing inline Bearer token must NOT lose payload.
		formBody := []byte("payload=form-event&note=Bearer InlineFormSecretToken99")
		reqForm, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, sub.CallbackURL(), bytes.NewReader(formBody))
		require.NoError(t, reqErr)
		reqForm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reqForm.Header.Set("X-Gitea-Event", "push")
		reqForm.Header.Set("X-Gitea-Delivery", "uuid-form-2")
		resp2, doErr := httpClient.Do(reqForm)
		require.NoError(t, doErr)
		_, _ = io.Copy(io.Discard, resp2.Body)
		_ = resp2.Body.Close()

		_, waitErr = sub.WaitNext(ctx, time.Second)
		require.NoError(t, waitErr)
	},
		allure.WithWriter(memWriter),
		allure.WithEpic("Framework Core"),
		allure.WithFeature("Webhook Receiver Allure Sanitization"),
		allurex.WithLayer(allurex.LayerUnit),
		allure.WithSeverity(allurex.SeverityCritical),
	)

	snap := memWriter.Snapshot()
	require.Len(t, snap.Attachments, 2)

	var sawJSONEvent, sawFormEvent bool
	for _, raw := range snap.Attachments {
		text := string(raw)
		assert.NotContains(t, text, "json-hook-secret")
		assert.NotContains(t, text, "pat-sha1-value")
		assert.NotContains(t, text, "header-jwt-secret-value")
		assert.NotContains(t, text, "InlineFormSecretToken99")

		var parsed allurex.WebhookDeliverySnapshot
		require.NoError(t, json.Unmarshal(raw, &parsed))
		switch parsed.DeliveryID {
		case "uuid-json-1":
			sawJSONEvent = true
			payloadMap, ok := parsed.Payload.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, "opened", payloadMap["action"])
			assert.Equal(t, allurex.RedactedPlaceholder, payloadMap["secret"])
			assert.Equal(t, []string{allurex.RedactedPlaceholder}, parsed.Headers["Authorization"])
		case "uuid-form-2":
			sawFormEvent = true
			payloadText, ok := parsed.Payload.(string)
			require.True(t, ok, "non-JSON webhook body must be preserved as redacted text")
			assert.Contains(t, payloadText, "payload=form-event")
			assert.Contains(t, payloadText, allurex.RedactedPlaceholder)
		}
	}
	assert.True(t, sawJSONEvent)
	assert.True(t, sawFormEvent)
}
