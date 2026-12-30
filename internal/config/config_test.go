package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/config"
)

func TestLoadFromMap_DefaultsAndNormalization(t *testing.T) {
	t.Parallel()

	cfg, err := config.LoadFromMap(map[string]string{
		"GITEA_BASE_URL": "http://127.0.0.1:3000///",
	})
	require.NoError(t, err)

	assert.Equal(t, "http://127.0.0.1:3000", cfg.GiteaBaseURL)
	assert.Equal(t, "gitea_admin", cfg.GiteaAdminUser)
	assert.Equal(t, 15*time.Second, cfg.GiteaHTTPTimeout)
	assert.Equal(
		t,
		"postgres://gitea_ro:gitea_ro_secret@127.0.0.1:5432/gitea?sslmode=disable",
		cfg.PostgresReadOnlyDSN(),
	)
}

func TestPostgresReadOnlyDSN_EscapesSpecialPasswordAndIPv6(t *testing.T) {
	t.Parallel()

	cfg, err := config.LoadFromMap(map[string]string{
		"POSTGRES_HOST":    "::1",
		"POSTGRES_PORT":    "15432",
		"POSTGRES_RO_USER": "qa_ro",
		"POSTGRES_RO_PASS": "p@ss:w/rd#1%?=",
		"POSTGRES_DB":      "gitea_test",
	})
	require.NoError(t, err)

	dsn := cfg.PostgresReadOnlyDSN()
	poolCfg, parseErr := pgxpool.ParseConfig(dsn)
	require.NoError(t, parseErr)

	assert.Equal(t, "::1", poolCfg.ConnConfig.Host)
	assert.Equal(t, uint16(15432), poolCfg.ConnConfig.Port)
	assert.Equal(t, "qa_ro", poolCfg.ConnConfig.User)
	assert.Equal(t, "p@ss:w/rd#1%?=", poolCfg.ConnConfig.Password)
	assert.Equal(t, "gitea_test", poolCfg.ConnConfig.Database)
}

func TestLoadFromMap_ValidationErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		overrides   map[string]string
		errContains string
	}{
		{
			name:        "invalid port above 65535",
			overrides:   map[string]string{"POSTGRES_PORT": "70000"},
			errContains: "POSTGRES_PORT",
		},
		{
			name:        "invalid gitea URL without scheme",
			overrides:   map[string]string{"GITEA_BASE_URL": "127.0.0.1:3000"},
			errContains: "GITEA_BASE_URL",
		},
		{
			name:        "unsupported gitea URL scheme",
			overrides:   map[string]string{"GITEA_BASE_URL": "ftp://127.0.0.1:3000"},
			errContains: "GITEA_BASE_URL",
		},
		{
			name:        "non-positive HTTP timeout",
			overrides:   map[string]string{"GITEA_HTTP_TIMEOUT": "0s"},
			errContains: "GITEA_HTTP_TIMEOUT",
		},
		{
			name:        "negative webhook delivery timeout",
			overrides:   map[string]string{"WEBHOOK_DELIVERY_TIMEOUT": "-5s"},
			errContains: "WEBHOOK_DELIVERY_TIMEOUT",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.LoadFromMap(tc.overrides)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.errContains)
		})
	}
}

func TestParseDotEnv_AndEnvPrecedence(t *testing.T) {
	t.Parallel()

	dotEnvContent := `
# Comment line
GITEA_BASE_URL="http://127.0.0.1:3000/"
GITEA_ADMIN_PASS='Quoted=Pass==2026!'
POSTGRES_PORT=5432
`
	parsed, err := config.ParseDotEnv(strings.NewReader(dotEnvContent))
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:3000/", parsed["GITEA_BASE_URL"])
	assert.Equal(t, "Quoted=Pass==2026!", parsed["GITEA_ADMIN_PASS"])

	tmpFile := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(tmpFile, []byte(dotEnvContent), 0o600))

	cfg, err := config.LoadWithSources(tmpFile, []string{
		"GITEA_BASE_URL=https://ci-gitea.internal:8443/",
		"POSTGRES_PORT=15433",
	})
	require.NoError(t, err)

	// OS environ overrides .env values, while non-overridden .env values remain intact.
	assert.Equal(t, "https://ci-gitea.internal:8443", cfg.GiteaBaseURL)
	assert.Equal(t, 15433, cfg.PostgresPort)
	assert.Equal(t, "Quoted=Pass==2026!", cfg.GiteaAdminPass)
}

func TestFindRepoRoot_AndConcurrentLoad(t *testing.T) {
	t.Parallel()

	root, err := config.FindRepoRoot()
	require.NoError(t, err)
	assert.NotEmpty(t, root)

	errCh := make(chan error, 8)
	for range 8 {
		go func() {
			_, loadErr := config.Load()
			errCh <- loadErr
		}()
	}
	for range 8 {
		require.NoError(t, <-errCh)
	}
}

func TestBaseURLRejectsSensitiveComponents(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"https://user:private@host", "http://host?token=private", "http://host/#private"} {
		_, err := config.LoadFromMap(map[string]string{"GITEA_BASE_URL": u})
		require.ErrorContains(t, err, "GITEA_BASE_URL")
		assert.NotContains(t, err.Error(), "private")
	}
}
