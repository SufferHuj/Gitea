// Package config loads and fail-fast validates environment configuration for the Gitea SUT,
// read-only PostgreSQL pool, and in-process webhook receiver without mutating global env vars.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

// Config holds fail-fast environment configuration for the Gitea SUT,
// read-only PostgreSQL verification pool, and in-process Webhook receiver.
type Config struct {
	GiteaBaseURL     string        `env:"GITEA_BASE_URL" envDefault:"http://127.0.0.1:3000"`
	GiteaAdminUser   string        `env:"GITEA_ADMIN_USER,notEmpty" envDefault:"gitea_admin"`
	GiteaAdminPass   string        `env:"GITEA_ADMIN_PASS,notEmpty" envDefault:"GiteaAdminPass!2026"`
	GiteaAdminEmail  string        `env:"GITEA_ADMIN_EMAIL,notEmpty" envDefault:"admin@qa-gitea.local"`
	GiteaHTTPTimeout time.Duration `env:"GITEA_HTTP_TIMEOUT" envDefault:"15s"`

	PostgresHost   string `env:"POSTGRES_HOST,notEmpty" envDefault:"127.0.0.1"`
	PostgresPort   int    `env:"POSTGRES_PORT" envDefault:"5432"`
	PostgresDB     string `env:"POSTGRES_DB,notEmpty" envDefault:"gitea"`
	PostgresROUser string `env:"POSTGRES_RO_USER,notEmpty" envDefault:"gitea_ro"`
	PostgresROPass string `env:"POSTGRES_RO_PASS,notEmpty" envDefault:"gitea_ro_secret"`

	WebhookBindAddr        string        `env:"WEBHOOK_BIND_ADDR,notEmpty" envDefault:"0.0.0.0:0"`
	WebhookCallbackHost    string        `env:"WEBHOOK_CALLBACK_HOST,notEmpty" envDefault:"host.docker.internal"`
	WebhookDeliveryTimeout time.Duration `env:"WEBHOOK_DELIVERY_TIMEOUT" envDefault:"10s"`
}

// PostgresReadOnlyDSN returns an RFC 3986-encoded pgx connection URI using the dedicated read-only role.
// Using net/url and net.JoinHostPort safely escapes special characters in passwords and IPv6 hosts.
func (c Config) PostgresReadOnlyDSN() string {
	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.PostgresROUser, c.PostgresROPass),
		Host:     net.JoinHostPort(c.PostgresHost, strconv.Itoa(c.PostgresPort)),
		Path:     c.PostgresDB,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

// Load parses configuration without mutating global process environment variables,
// making it safe to call from concurrent tests under `go test -race`.
// Real OS environment variables always take precedence over values in `.env`.
func Load() (Config, error) {
	var dotEnvPath string
	if root, err := FindRepoRoot(); err == nil {
		dotEnvPath = filepath.Join(root, ".env")
	}
	return LoadWithSources(dotEnvPath, os.Environ())
}

// LoadWithSources merges an optional `.env` file with an explicit `KEY=VALUE` environment slice
// (where entries in environ override `.env`) and validates the resulting Config.
func LoadWithSources(dotEnvPath string, environ []string) (Config, error) {
	envMap := make(map[string]string)

	if dotEnvPath != "" {
		fileMap, readErr := parseDotEnvFile(dotEnvPath)
		if readErr != nil && !os.IsNotExist(readErr) {
			return Config{}, fmt.Errorf("read %s: %w", dotEnvPath, readErr)
		}
		maps.Copy(envMap, fileMap)
	}

	for _, entry := range environ {
		if k, v, ok := strings.Cut(entry, "="); ok {
			envMap[k] = v
		}
	}

	return LoadFromMap(envMap)
}

// LoadFromMap parses and fail-fast validates Config from an explicit key-value map.
func LoadFromMap(envMap map[string]string) (Config, error) {
	var cfg Config
	if err := env.ParseWithOptions(&cfg, env.Options{Environment: envMap}); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}

	cfg.GiteaBaseURL = strings.TrimRight(strings.TrimSpace(cfg.GiteaBaseURL), "/")
	parsedURL, err := url.Parse(cfg.GiteaBaseURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Hostname() == "" ||
		parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.ForceQuery || parsedURL.Fragment != "" {
		return Config{}, errors.New("invalid GITEA_BASE_URL: expected HTTP(S) URL without credentials, query or fragment")
	}

	if cfg.GiteaHTTPTimeout <= 0 {
		return Config{}, fmt.Errorf("invalid GITEA_HTTP_TIMEOUT: must be > 0, got %s", cfg.GiteaHTTPTimeout)
	}
	if cfg.WebhookDeliveryTimeout <= 0 {
		return Config{}, fmt.Errorf("invalid WEBHOOK_DELIVERY_TIMEOUT: must be > 0, got %s", cfg.WebhookDeliveryTimeout)
	}
	if cfg.PostgresPort <= 0 || cfg.PostgresPort > 65535 {
		return Config{}, fmt.Errorf("invalid POSTGRES_PORT: %d", cfg.PostgresPort)
	}
	return cfg, nil
}

// FindRepoRoot walks upwards from the current working directory until it locates `go.mod`.
func FindRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}

	for {
		if info, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil && !info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found in any parent of current working directory")
		}
		dir = parent
	}
}

// ParseDotEnv parses a `.env` stream supporting `#` comments, blank lines, optional surrounding quotes,
// and values containing `=` characters.
func ParseDotEnv(r io.Reader) (map[string]string, error) {
	out := make(map[string]string)
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = unquoteDotEnvValue(strings.TrimSpace(val))
		if key != "" {
			out[key] = val
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan dotenv: %w", err)
	}
	return out, nil
}

func unquoteDotEnvValue(val string) string {
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			return val[1 : len(val)-1]
		}
	}
	return val
}

func parseDotEnvFile(cleanPath string) (map[string]string, error) {
	f, err := os.Open(filepath.Clean(cleanPath))
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
	}()
	return ParseDotEnv(f)
}
