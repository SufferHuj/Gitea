package webhook_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/webhook"
)

func TestVerifySignature_ValidAndTamperedPayloads(t *testing.T) {
	t.Parallel()

	secret := "qa-webhook-secret-key"
	payload := []byte(`{"action":"opened","number":1}`)
	validSig := webhook.ComputeHMACSHA256Hex(secret, payload)

	require.Len(t, validSig, 64)
	require.NoError(t, webhook.VerifySignature(secret, validSig, payload))

	// Empty payload with valid HMAC is also supported.
	emptySig := webhook.ComputeHMACSHA256Hex(secret, nil)
	require.NoError(t, webhook.VerifySignature(secret, emptySig, nil))

	cases := []struct {
		name        string
		secret      string
		header      string
		body        []byte
		errContains string
	}{
		{
			name:        "empty secret",
			secret:      "",
			header:      validSig,
			body:        payload,
			errContains: "secret is empty",
		},
		{
			name:        "missing signature header",
			secret:      secret,
			header:      "   ",
			body:        payload,
			errContains: "missing X-Gitea-Signature",
		},
		{
			name:        "github style sha256= prefix rejected on X-Gitea-Signature",
			secret:      secret,
			header:      "sha256=" + validSig,
			body:        payload,
			errContains: "without 'sha256=' prefix",
		},
		{
			name:        "truncated hex digest",
			secret:      secret,
			header:      validSig[:32],
			body:        payload,
			errContains: "length",
		},
		{
			name:        "non-hex characters of length 64",
			secret:      secret,
			header:      "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
			body:        payload,
			errContains: "decode",
		},
		{
			name:        "uppercase hex digest rejected per Gitea lowercase contract",
			secret:      secret,
			header:      strings.ToUpper(validSig),
			body:        payload,
			errContains: "lowercase",
		},
		{
			name:        "tampered payload single byte change",
			secret:      secret,
			header:      validSig,
			body:        []byte(`{"action":"opened","number":2}`),
			errContains: "mismatch",
		},
		{
			name:        "wrong secret",
			secret:      "wrong-secret",
			header:      validSig,
			body:        payload,
			errContains: "mismatch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := webhook.VerifySignature(tc.secret, tc.header, tc.body)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.errContains)
		})
	}
}
