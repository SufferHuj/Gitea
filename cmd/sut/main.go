// Command sut orchestrates the local and CI Gitea + PostgreSQL 16 Docker Compose test stand
// (up, down, reset, status) including idempotent headless administrator bootstrap.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SufferHuj/Gitea/internal/config"
)

type orchestrator struct {
	composeFile string
	envFile     string
	cfg         config.Config
	httpClient  *http.Client
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "sut error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmdName := "status"
	if len(args) > 0 {
		cmdName = strings.ToLower(strings.TrimSpace(args[0]))
	}

	root, err := config.FindRepoRoot()
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	orch := &orchestrator{
		composeFile: filepath.Join(root, "docker", "docker-compose.gitea.yml"),
		envFile:     filepath.Join(root, ".env"),
		cfg:         cfg,
		httpClient:  &http.Client{Timeout: 5 * time.Second},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	switch cmdName {
	case "up":
		return orch.up(ctx)
	case "down":
		return orch.down(ctx, false)
	case "reset":
		if err := orch.down(ctx, true); err != nil {
			return err
		}
		return orch.up(ctx)
	case "status":
		return orch.status(ctx)
	default:
		return fmt.Errorf("unknown subcommand %q (expected: up | down | reset | status)", cmdName)
	}
}

func (o *orchestrator) up(ctx context.Context) error {
	fmt.Println("[sut] starting PostgreSQL and Gitea (rootless) containers...")
	if err := o.runCompose(ctx, "up", "-d"); err != nil {
		return err
	}

	fmt.Printf("[sut] waiting for Gitea health endpoint (%s/api/healthz)...\n", o.cfg.GiteaBaseURL)
	if err := o.waitHealthz(ctx, 90*time.Second); err != nil {
		return err
	}

	fmt.Printf("[sut] ensuring headless admin user %q exists...\n", o.cfg.GiteaAdminUser)
	if err := o.ensureAdminUser(ctx); err != nil {
		return err
	}

	ver, err := o.fetchVersion(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("[sut] stand is READY (Gitea version: %s, URL: %s)\n", ver, o.cfg.GiteaBaseURL)
	return nil
}

func (o *orchestrator) down(ctx context.Context, removeVolumes bool) error {
	args := []string{"down", "--remove-orphans"}
	if removeVolumes {
		fmt.Println("[sut] tearing down containers and wiping volumes...")
		args = append(args, "-v")
	} else {
		fmt.Println("[sut] stopping containers...")
	}
	return o.runCompose(ctx, args...)
}

func (o *orchestrator) status(ctx context.Context) error {
	if err := o.runCompose(ctx, "ps"); err != nil {
		return err
	}
	ver, err := o.fetchVersion(ctx)
	if err != nil {
		return fmt.Errorf("gitea API is not reachable at %s: %w", o.cfg.GiteaBaseURL, err)
	}
	adminOK, err := o.verifyAdminAuth(ctx)
	if err != nil {
		return fmt.Errorf("verify admin auth: %w", err)
	}
	if !adminOK {
		return errors.New("gitea is up, but admin user authentication failed")
	}
	fmt.Printf("[sut] HEALTHY — Gitea %s at %s (admin %q verified)\n", ver, o.cfg.GiteaBaseURL, o.cfg.GiteaAdminUser)
	return nil
}

func (o *orchestrator) ensureAdminUser(ctx context.Context) error {
	ok, err := o.verifyAdminAuth(ctx)
	if err == nil && ok {
		fmt.Println("[sut] admin user already exists and credentials are valid.")
		return nil
	}

	migOut, migErr := o.runComposeCapture(ctx, "exec", "-T", "gitea", "gitea", "migrate")
	if migErr != nil {
		return fmt.Errorf("gitea migrate failed: %w (output: %s)", migErr, strings.TrimSpace(migOut))
	}

	createArgs := []string{
		"exec", "-T", "gitea",
		"gitea", "admin", "user", "create",
		"--username", o.cfg.GiteaAdminUser,
		"--password", o.cfg.GiteaAdminPass,
		"--email", o.cfg.GiteaAdminEmail,
		"--admin",
		"--must-change-password=false",
	}
	out, createErr := o.runComposeCapture(ctx, createArgs...)
	if createErr != nil && !strings.Contains(strings.ToLower(out), "already exists") {
		return fmt.Errorf("create admin user: %w (output: %s)", createErr, strings.TrimSpace(out))
	}

	ok, verifyErr := o.verifyAdminAuth(ctx)
	if verifyErr != nil {
		return fmt.Errorf("verify admin user after bootstrap: %w", verifyErr)
	}
	if !ok {
		return errors.New("admin user bootstrap did not yield valid admin credentials")
	}
	return nil
}

func (o *orchestrator) waitHealthz(ctx context.Context, maxWait time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		if o.checkHealthzOnce(waitCtx) {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("timed out waiting for %s/api/healthz: %w", o.cfg.GiteaBaseURL, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (o *orchestrator) checkHealthzOnce(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.cfg.GiteaBaseURL+"/api/healthz", http.NoBody)
	if err != nil {
		return false
	}
	resp, err := o.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	return resp.StatusCode == http.StatusOK
}

func (o *orchestrator) fetchVersion(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.cfg.GiteaBaseURL+"/api/v1/version", http.NoBody)
	if err != nil {
		return "", err
	}
	resp, err := o.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %d from /api/v1/version", resp.StatusCode)
	}
	var payload struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode version payload: %w", err)
	}
	return payload.Version, nil
}

func (o *orchestrator) verifyAdminAuth(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.cfg.GiteaBaseURL+"/api/v1/user", http.NoBody)
	if err != nil {
		return false, err
	}
	req.SetBasicAuth(o.cfg.GiteaAdminUser, o.cfg.GiteaAdminPass)

	resp, err := o.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("unexpected status %d from /api/v1/user", resp.StatusCode)
	}

	var u struct {
		Login   string `json:"login"`
		IsAdmin bool   `json:"is_admin"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return false, fmt.Errorf("decode /api/v1/user: %w", err)
	}
	return u.IsAdmin && strings.EqualFold(u.Login, o.cfg.GiteaAdminUser), nil
}

func (o *orchestrator) composeBaseArgs() []string {
	args := []string{"compose", "-f", o.composeFile}
	if info, err := os.Stat(o.envFile); err == nil && !info.IsDir() {
		args = append(args, "--env-file", o.envFile)
	}
	return args
}

func (o *orchestrator) runCompose(ctx context.Context, subArgs ...string) error {
	args := append(o.composeBaseArgs(), subArgs...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s: %w", strings.Join(subArgs, " "), err)
	}
	return nil
}

func (o *orchestrator) runComposeCapture(ctx context.Context, subArgs ...string) (string, error) {
	args := append(o.composeBaseArgs(), subArgs...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
