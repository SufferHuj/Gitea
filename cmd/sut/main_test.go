package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/config"
)

func TestOrchestrator_HealthzAndFetchVersion(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/healthz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"pass"}`))
		case "/api/v1/version":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"version":"28.5.0"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	orch := &orchestrator{
		cfg:        config.Config{GiteaBaseURL: srv.URL},
		httpClient: &http.Client{Timeout: 2 * time.Second},
	}

	assert.True(t, orch.checkHealthzOnce(t.Context()))

	ver, err := orch.fetchVersion(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "28.5.0", ver)

	unhealthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(unhealthySrv.Close)

	orchDown := &orchestrator{
		cfg:        config.Config{GiteaBaseURL: unhealthySrv.URL},
		httpClient: &http.Client{Timeout: 2 * time.Second},
	}
	assert.False(t, orchDown.checkHealthzOnce(t.Context()))
	_, err = orchDown.fetchVersion(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected status 503")
}

func TestOrchestrator_VerifyAdminAuth(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || pass != "AdminPass!2026" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch user {
		case "gitea_admin":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"login":"gitea_admin","is_admin":true}`))
		case "regular_user":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"login":"regular_user","is_admin":false}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	makeOrch := func(user, pass string) *orchestrator {
		return &orchestrator{
			cfg: config.Config{
				GiteaBaseURL:   srv.URL,
				GiteaAdminUser: user,
				GiteaAdminPass: pass,
			},
			httpClient: &http.Client{Timeout: 2 * time.Second},
		}
	}

	ok, err := makeOrch("gitea_admin", "AdminPass!2026").verifyAdminAuth(t.Context())
	require.NoError(t, err)
	assert.True(t, ok)

	ok, err = makeOrch("gitea_admin", "wrong-pass").verifyAdminAuth(t.Context())
	require.NoError(t, err)
	assert.False(t, ok)

	ok, err = makeOrch("regular_user", "AdminPass!2026").verifyAdminAuth(t.Context())
	require.NoError(t, err)
	assert.False(t, ok)

	_, err = makeOrch("trigger_500", "AdminPass!2026").verifyAdminAuth(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected status 500")
}

func TestOrchestrator_ComposeBaseArgsAndUnknownSubcommand(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	composePath := filepath.Join(tmpDir, "docker-compose.gitea.yml")
	envPath := filepath.Join(tmpDir, ".env")

	orchNoEnv := &orchestrator{
		composeFile: composePath,
		envFile:     envPath,
	}
	assert.Equal(t, []string{"compose", "-f", composePath}, orchNoEnv.composeBaseArgs())

	require.NoError(t, os.WriteFile(envPath, []byte("GITEA_PORT=3000\n"), 0o600))
	assert.Equal(t, []string{"compose", "-f", composePath, "--env-file", envPath}, orchNoEnv.composeBaseArgs())

	err := run([]string{"invalid-subcommand"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown subcommand")
}
