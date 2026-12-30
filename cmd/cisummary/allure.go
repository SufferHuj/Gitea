package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type allureCategory struct {
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	MatchedStates []string `json:"matchedStatuses,omitempty"`
	MessageRegex  string   `json:"messageRegex,omitempty"`
}

type allureExecutor struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	URL        string `json:"url,omitempty"`
	BuildOrder int64  `json:"buildOrder,omitempty"`
	BuildName  string `json:"buildName,omitempty"`
	BuildURL   string `json:"buildUrl,omitempty"`
	ReportName string `json:"reportName,omitempty"`
	ReportURL  string `json:"reportUrl,omitempty"`
}

// WriteAllureMetadata writes `environment.properties`, `categories.json`, and (when CI env vars exist)
// `executor.json` into resultsDir so generated Allure HTML reports include full system context.
func WriteAllureMetadata(resultsDir, reportURL string, getenv func(string) string) error {
	cleanedDir := filepath.Clean(resultsDir)
	if err := os.MkdirAll(cleanedDir, 0o750); err != nil {
		return fmt.Errorf("create allure results dir %q: %w", cleanedDir, err)
	}
	if err := writeEnvironmentProperties(cleanedDir); err != nil {
		return err
	}
	if err := writeCategoriesJSON(cleanedDir); err != nil {
		return err
	}
	return writeExecutorJSON(cleanedDir, reportURL, getenv)
}

func writeEnvironmentProperties(dir string) error {
	envProps := strings.Join([]string{
		"Go.Runtime=" + runtime.Version(),
		"Host.Platform=" + runtime.GOOS + "/" + runtime.GOARCH,
		"SUT.Gitea=gitea/gitea:28.5.0-rootless",
		"SUT.Database=postgres:16-alpine (triple-enforced read-only gitea_ro + pgx.ReadOnly)",
		"Race.Detector=enabled (CGO_ENABLED=1 -race)",
		"Contract.Validation=go-playground/validator/v10 + live kin-openapi v3",
		"Webhook.Transport=in-process ephemeral receiver (:0) + HMAC-SHA256",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "environment.properties"), []byte(envProps), 0o600); err != nil {
		return fmt.Errorf("write environment.properties: %w", err)
	}
	return nil
}

func writeCategoriesJSON(dir string) error {
	categories := []allureCategory{
		{
			Name:          "Contract & OpenAPI Schema Violations",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(openapi|schema|validate|dto|swagger).*",
		},
		{
			Name:          "Auth, RBAC & BOLA Security Boundaries",
			MatchedStates: []string{"failed"},
			MessageRegex:  "(?is).*(401|403|404|permission|scope|token|bola).*",
		},
		{
			Name:          "PostgreSQL State & Read-Only Guard Failures",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(postgres|pgx|sqlstate|read-only|hook_task|public\\.).*",
		},
		{
			Name:          "Async Webhook & HMAC-SHA256 Failures",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(X-Gitea-Signature|HMAC|await webhook delivery|dropped deliveries).*",
		},
		{
			Name:          "Concurrency, Race & TOCTOU Assertions",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(histogram|winner|contiguous|cross-talk|DATA RACE).*",
		},
	}
	catBytes, err := marshalJSONPretty(categories)
	if err != nil {
		return fmt.Errorf("marshal categories.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "categories.json"), catBytes, 0o600); err != nil {
		return fmt.Errorf("write categories.json: %w", err)
	}
	return nil
}

func writeExecutorJSON(dir, reportURL string, getenv func(string) string) error {
	if getenv == nil {
		return nil
	}
	serverURL := strings.TrimRight(strings.TrimSpace(getenv("GITHUB_SERVER_URL")), "/")
	repo := strings.TrimSpace(getenv("GITHUB_REPOSITORY"))
	runID := strings.TrimSpace(getenv("GITHUB_RUN_ID"))
	runNumStr := strings.TrimSpace(getenv("GITHUB_RUN_NUMBER"))
	if serverURL == "" || repo == "" || runID == "" {
		return nil
	}

	var buildOrder int64
	_, _ = fmt.Sscanf(runNumStr, "%d", &buildOrder)

	execMeta := allureExecutor{
		Name:       "GitHub Actions",
		Type:       "github",
		URL:        serverURL,
		BuildOrder: buildOrder,
		BuildName:  fmt.Sprintf("CI Run #%s (%s)", runNumStr, runID),
		BuildURL:   fmt.Sprintf("%s/%s/actions/runs/%s", serverURL, repo, runID),
		ReportName: "Gitea Go QA Automation — Allure Report",
		ReportURL:  reportURL,
	}
	execBytes, err := marshalJSONPretty(execMeta)
	if err != nil {
		return fmt.Errorf("marshal executor.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "executor.json"), execBytes, 0o600); err != nil {
		return fmt.Errorf("write executor.json: %w", err)
	}
	return nil
}

func marshalJSONPretty(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
