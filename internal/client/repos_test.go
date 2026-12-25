package client_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/client"
)

func TestContentsResponse_DecodedContent(t *testing.T) {
	t.Parallel()

	original := []byte("package demo\n\nconst Version = \"1.0.0\"\n")
	encoded := base64.StdEncoding.EncodeToString(original)
	// Simulate Gitea's line-wrapped Base64 output containing CRLF / LF breaks.
	wrapped := encoded[:10] + "\r\n" + encoded[10:20] + "\n" + encoded[20:]

	cr := client.ContentsResponse{
		Path:    "internal/demo/version.go",
		Content: wrapped,
	}
	decoded, err := cr.DecodedContent()
	require.NoError(t, err)
	assert.Equal(t, original, decoded)

	bad := client.ContentsResponse{
		Path:    "broken.bin",
		Content: "%%%not-valid-base64%%%",
	}
	_, badErr := bad.DecodedContent()
	require.Error(t, badErr)
	assert.Contains(t, badErr.Error(), "broken.bin")
}

func TestGetFileContents_PreservesSlashesAndEscapesSegmentSpaces(t *testing.T) {
	t.Parallel()

	var (
		gotEscapedPath string
		gotRef         string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscapedPath = r.URL.EscapedPath()
		gotRef = r.URL.Query().Get("ref")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"name": "v1 notes.md",
			"path": "docs/release notes/v1 notes.md",
			"sha": "0123456789abcdef0123456789abcdef01234567",
			"type": "file",
			"size": 5,
			"encoding": "base64",
			"content": "aGVsbG8="
		}`))
	}))
	t.Cleanup(srv.Close)

	c := client.New(srv.URL, client.WithNoRetry())
	resp, _, err := c.GetFileContents(t.Context(), "qa-org", "qa-repo", "/docs/release notes/v1 notes.md/", "feat/v1")
	require.NoError(t, err)

	assert.Equal(t, "/api/v1/repos/qa-org/qa-repo/contents/docs/release%20notes/v1%20notes.md", gotEscapedPath)
	assert.Equal(t, "feat/v1", gotRef)

	plain, err := resp.DecodedContent()
	require.NoError(t, err)
	assert.Equal(t, []byte("hello"), plain)
}
