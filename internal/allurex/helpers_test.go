package allurex_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/allure-framework/allure-go/commons/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
)

func TestRedactHeaders_MasksAuthAndPreservesNonSensitive(t *testing.T) {
	t.Parallel()

	src := http.Header{
		"Authorization":    {"token 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b"},
		"Cookie":           {"i_like_gitea=secretcookie"},
		"X-Gitea-Event":    {"issues"},
		"X-Gitea-Delivery": {"123e4567-e89b-12d3-a456-426614174000"},
	}

	got := allurex.RedactHeaders(src)

	assert.Equal(t, []string{allurex.RedactedPlaceholder}, got["Authorization"])
	assert.Equal(t, []string{allurex.RedactedPlaceholder}, got["Cookie"])
	assert.Equal(t, []string{"issues"}, got["X-Gitea-Event"])
	assert.Equal(t, []string{"123e4567-e89b-12d3-a456-426614174000"}, got["X-Gitea-Delivery"])
	assert.Equal(t, "token 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b", src.Get("Authorization"))
}

func TestRedactText_AndRedactURL_MasksBasicBearerTokenAndUserInfo(t *testing.T) {
	t.Parallel()

	rawText := "failed call with Basic Z2l0ZWFfYWRtaW46R2l0ZWFPass== against http://admin:TopSecret123@127.0.0.1:3000/repo.git"
	gotText := allurex.RedactText(rawText)

	assert.NotContains(t, gotText, "Z2l0ZWFfYWRtaW46R2l0ZWFPass==")
	assert.NotContains(t, gotText, "TopSecret123")
	assert.Contains(t, gotText, "Basic [REDACTED]")
	assert.Contains(t, gotText, "http://admin:[REDACTED]@127.0.0.1:3000/repo.git")

	assert.Equal(
		t,
		"http://gitea_admin:xxxxx@127.0.0.1:3000/api/v1/user",
		allurex.RedactURL("http://gitea_admin:GiteaAdminPass!2026@127.0.0.1:3000/api/v1/user"),
	)
}

func TestRedactJSON_MasksNestedSecretsAndPreservesLargeInt64(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"id": 9007199254740993,
		"name": "pat-token",
		"sha1": "4e1243bd22c66e76c2ba9eddc1f91394e57f9f83",
		"password": "SuperSecretPassword!1",
		"clone_url": "http://gitea_admin:InlineClonePass@127.0.0.1:3000/org/repo.git",
		"config": {
			"url": "http://host.docker.internal:51234/hooks/abc",
			"secret": "webhook-hmac-secret"
		},
		"items": [
			{"token": "inline-secret-token", "title": "public-title"}
		]
	}`)

	redactedBytes := allurex.RedactJSON(raw)
	require.NotEmpty(t, redactedBytes)

	redactedStr := string(redactedBytes)
	assert.NotContains(t, redactedStr, "4e1243bd22c66e76c2ba9eddc1f91394e57f9f83")
	assert.NotContains(t, redactedStr, "SuperSecretPassword!1")
	assert.NotContains(t, redactedStr, "InlineClonePass")
	assert.NotContains(t, redactedStr, "webhook-hmac-secret")
	assert.NotContains(t, redactedStr, "inline-secret-token")
	assert.Contains(t, redactedStr, "9007199254740993")
	assert.Contains(t, redactedStr, "public-title")

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(redactedBytes, &decoded))
	assert.Equal(t, allurex.RedactedPlaceholder, decoded["sha1"])
	assert.Equal(t, allurex.RedactedPlaceholder, decoded["password"])

	cfgMap, ok := decoded["config"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, allurex.RedactedPlaceholder, cfgMap["secret"])
}

func TestWithoutHTTPAttachments_FlagToggle(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	assert.True(t, allurex.HTTPAttachmentsEnabled(ctx))

	quietCtx := allurex.WithoutHTTPAttachments(ctx)
	assert.False(t, allurex.HTTPAttachmentsEnabled(quietCtx))
}

func TestSafeContext_ConcurrentAttachmentsRaceFree(t *testing.T) {
	t.Parallel()

	// Isolate stress attachments in memory so unit tests never pollute production `allure-results/`.
	memWriter := writer.NewInMemoryWriter()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)

		allurex.Step(ctx, "Concurrent attachment stress under -race", func(stepCtx context.Context) {
			var wg sync.WaitGroup
			for i := range 12 {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					payload := []byte(`{"worker":1,"sha1":"secret-pat-value"}`)
					allurex.AttachJSON(stepCtx, "worker-json", payload)
					allurex.AttachHTTPExchange(stepCtx, allurex.HTTPExchangeParams{
						Name:            "http-exchange",
						Method:          http.MethodPost,
						URL:             "http://admin:url-pass@127.0.0.1:3000/api/v1/users/demo/tokens",
						RequestHeaders:  http.Header{"Authorization": {"Basic Z2l0ZWFfYWRtaW46c2VjcmV0"}},
						RequestBody:     []byte(`{"password":"req-body-password"}`),
						StatusCode:      http.StatusOK,
						DurationMs:      int64(worker),
						ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
						ResponseBody:    []byte(`{"id":1,"sha1":"resp-pat-secret"}`),
					})
				}(i)
			}
			wg.Wait()
		})
	},
		allure.WithWriter(memWriter),
		allure.WithEpic("Framework Core"),
		allure.WithFeature("AllureX Bridge"),
		allurex.WithLayer(allurex.LayerUnit),
		allure.WithSeverity(allurex.SeverityCritical),
	)

	snap := memWriter.Snapshot()
	require.Len(t, snap.Attachments, 24)
	for source, content := range snap.Attachments {
		text := string(content)
		assert.NotContains(t, text, "secret-pat-value", "attachment %s leaked sha1", source)
		assert.NotContains(t, text, "url-pass", "attachment %s leaked URL password", source)
		assert.NotContains(t, text, "Z2l0ZWFfYWRtaW46c2VjcmV0", "attachment %s leaked Basic header", source)
		assert.NotContains(t, text, "req-body-password", "attachment %s leaked password", source)
		assert.NotContains(t, text, "resp-pat-secret", "attachment %s leaked response token", source)
		assert.Contains(t, text, allurex.RedactedPlaceholder)
	}
}

func TestAttachWebhookDelivery_RedactsSecretsAndTruncatesOversizedBody(t *testing.T) {
	t.Parallel()

	memWriter := writer.NewInMemoryWriter()
	oversized := append([]byte(`{"secret":"top-secret-hmac","pad":"`), bytes.Repeat([]byte("a"), 256<<10)...)
	oversized = append(oversized, `"}`...)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)

		// Disabled HTTP attachments must skip attachment creation cleanly.
		allurex.AttachWebhookDelivery(allurex.WithoutHTTPAttachments(ctx), allurex.WebhookDeliveryParams{
			SubscriptionID: "skip-sub",
			Event:          "issues",
			DeliveryID:     "skip-1",
			Body:           []byte(`{"action":"opened"}`),
		})

		// Omit the entire oversized JSON body, including secrets near the start.
		allurex.AttachWebhookDelivery(ctx, allurex.WebhookDeliveryParams{
			SubscriptionID: "sub-big",
			Event:          "push",
			DeliveryID:     "big-1",
			Signature:      "deadbeef",
			ResponseStatus: http.StatusOK,
			ReceivedAt:     time.Now().UTC(),
			Headers:        http.Header{"Authorization": {"Bearer secret-wh-token"}, "X-Gitea-Event": {"push"}},
			Body:           oversized,
		})

		// JSON body must redact sensitive keys without leaking secrets.
		allurex.AttachWebhookDelivery(ctx, allurex.WebhookDeliveryParams{
			SubscriptionID: "sub-json",
			Event:          "issues",
			DeliveryID:     "json-1",
			ResponseStatus: http.StatusOK,
			ReceivedAt:     time.Now().UTC(),
			Body:           []byte(`{"action":"opened","secret":"top-secret-hmac"}`),
		})
	}, allure.WithWriter(memWriter))

	snap := memWriter.Snapshot()
	require.Len(t, snap.Attachments, 2)

	var sawBig, sawJSON bool
	for _, raw := range snap.Attachments {
		text := string(raw)
		assert.NotContains(t, text, "secret-wh-token")
		assert.NotContains(t, text, "top-secret-hmac")

		var parsed allurex.WebhookDeliverySnapshot
		require.NoError(t, json.Unmarshal(raw, &parsed))
		switch parsed.DeliveryID {
		case "big-1":
			sawBig = true
			payloadText, ok := parsed.Payload.(string)
			require.True(t, ok)
			assert.Contains(t, payloadText, "...[truncated]")
			assert.Equal(t, []string{allurex.RedactedPlaceholder}, parsed.Headers["Authorization"])
		case "json-1":
			sawJSON = true
			payloadMap, ok := parsed.Payload.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, allurex.RedactedPlaceholder, payloadMap["secret"])
		}
	}
	assert.True(t, sawBig)
	assert.True(t, sawJSON)
}

func TestRedactionOmitsUntrustedValues(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"password":"private-value"`, `{"id":1} private-value`, `password=private-value`, `{"token_last_eight":"private-value"}`} {
		assert.NotContains(t, string(allurex.RedactJSON([]byte(body))), "private-value")
	}
	assert.Equal(t, "https://example.test/path", allurex.RedactURL("https://example.test/path?token=private-value#more"))
	headers := allurex.RedactHeaders(http.Header{"Location": {"https://example.test/?token=private-value"}})
	assert.Equal(t, []string{allurex.RedactedPlaceholder}, headers["Location"])
}
