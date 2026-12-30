package harness

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/client"
	"github.com/SufferHuj/Gitea/internal/config"
)

func TestAdminTokenLifecycle(t *testing.T) {
	t.Parallel()
	const valid = `{"id":42,"name":"test","sha1":"example","token_last_eight":"12345678"}`
	for _, tc := range []struct {
		name            string
		status          int
		body            string
		revokeStatus    int
		wantSetupError  bool
		wantRevokeError bool
	}{
		{"success", http.StatusCreated, valid, http.StatusNoContent, false, false},
		{"already revoked", http.StatusCreated, valid, http.StatusNotFound, false, false},
		{"revoke failed", http.StatusCreated, valid, http.StatusForbidden, false, true},
		{"missing token value", http.StatusCreated, `{"id":42,"name":"test","token_last_eight":"12345678"}`, http.StatusNoContent, true, false},
		{"invalid response", http.StatusCreated, `{"id":`, http.StatusNoContent, true, false},
		{"name conflict", http.StatusConflict, `{}`, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const route = "/api/v1/users/admin/tokens"
			var tokenName, deleted string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost:
					var req client.CreateTokenRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					tokenName = req.Name
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				case http.MethodDelete:
					deleted = strings.TrimPrefix(r.URL.Path, route+"/")
					if tc.revokeStatus != 0 {
						w.WriteHeader(tc.revokeStatus)
					}
				default:
					t.Errorf("unexpected request: %s", r.Method)
				}
			}))
			var h Harness
			setupErr := h.setup(t.Context(), config.Config{GiteaBaseURL: srv.URL, GiteaAdminUser: "admin"})
			closeErr := h.close()
			srv.Close() // Wait for all handlers before inspecting the captured requests.
			if tc.wantSetupError {
				require.Error(t, setupErr)
			} else {
				require.NoError(t, setupErr)
			}
			if tc.wantRevokeError {
				require.ErrorContains(t, closeErr, "revoke")
			} else {
				require.NoError(t, closeErr)
			}
			require.NotEmpty(t, tokenName)
			switch {
			case tc.status != http.StatusCreated:
				assert.Empty(t, deleted)
			case !json.Valid([]byte(tc.body)):
				assert.Equal(t, tokenName, deleted)
			default:
				assert.Equal(t, "42", deleted)
			}
		})
	}
}
