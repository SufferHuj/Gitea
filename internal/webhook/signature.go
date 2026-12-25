package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ComputeHMACSHA256Hex computes Gitea's `X-Gitea-Signature` header value:
// a 64-character lowercase raw hexadecimal HMAC-SHA256 digest over raw payload bytes (without `sha256=` prefix).
func ComputeHMACSHA256Hex(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature cryptographically validates Gitea's `X-Gitea-Signature` header in constant time.
func VerifySignature(secret, signatureHeader string, payload []byte) error {
	if secret == "" {
		return errors.New("webhook hmac secret is empty")
	}
	trimmed := strings.TrimSpace(signatureHeader)
	if trimmed == "" {
		return errors.New("missing X-Gitea-Signature header")
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "sha256=") {
		return errors.New("invalid X-Gitea-Signature format: Gitea sends raw hex without 'sha256=' prefix")
	}
	if len(trimmed) != sha256.Size*2 {
		return fmt.Errorf("invalid X-Gitea-Signature length: got %d hex chars, expected %d", len(trimmed), sha256.Size*2)
	}
	if trimmed != strings.ToLower(trimmed) {
		return errors.New("invalid X-Gitea-Signature format: Gitea sends lowercase hexadecimal digest")
	}

	gotMAC, err := hex.DecodeString(trimmed)
	if err != nil {
		return fmt.Errorf("decode X-Gitea-Signature hex: %w", err)
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expectedMAC := mac.Sum(nil)

	if !hmac.Equal(gotMAC, expectedMAC) {
		return errors.New("X-Gitea-Signature HMAC-SHA256 mismatch")
	}
	return nil
}
