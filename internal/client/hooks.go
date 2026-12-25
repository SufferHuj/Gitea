package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Hook models a repository webhook configuration DTO returned by Gitea.
type Hook struct {
	ID           int64             `json:"id"     validate:"required,gt=0"`
	Type         string            `json:"type"   validate:"required"`
	Active       bool              `json:"active"`
	Events       []string          `json:"events" validate:"required,min=1"`
	BranchFilter string            `json:"branch_filter"`
	Config       map[string]string `json:"config" validate:"required"`
}

// CreateHookRequest models `POST /api/v1/repos/{owner}/{repo}/hooks`.
type CreateHookRequest struct {
	Type         string            `json:"type"`
	Active       bool              `json:"active"`
	Events       []string          `json:"events"`
	BranchFilter string            `json:"branch_filter,omitempty"`
	Config       map[string]string `json:"config"`
}

// CreateRepoHook calls `POST /api/v1/repos/{owner}/{repo}/hooks`.
func (c *Client) CreateRepoHook(
	ctx context.Context,
	owner, repo string,
	req CreateHookRequest,
) (Hook, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/hooks", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[Hook](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// GetRepoHook calls `GET /api/v1/repos/{owner}/{repo}/hooks/{id}`.
func (c *Client) GetRepoHook(ctx context.Context, owner, repo string, hookID int64) (Hook, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/hooks/%d", url.PathEscape(owner), url.PathEscape(repo), hookID)
	return DoJSON[Hook](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// ListRepoHooks calls `GET /api/v1/repos/{owner}/{repo}/hooks`.
func (c *Client) ListRepoHooks(ctx context.Context, owner, repo string) ([]Hook, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/hooks", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[[]Hook](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// DeleteRepoHook calls `DELETE /api/v1/repos/{owner}/{repo}/hooks/{id}`.
func (c *Client) DeleteRepoHook(ctx context.Context, owner, repo string, hookID int64) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/hooks/%d", url.PathEscape(owner), url.PathEscape(repo), hookID)
	return c.DoEmpty(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent)
}

// TriggerRepoHookTest calls `POST /api/v1/repos/{owner}/{repo}/hooks/{id}/tests` to dispatch a test delivery.
func (c *Client) TriggerRepoHookTest(ctx context.Context, owner, repo string, hookID int64) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/hooks/%d/tests", url.PathEscape(owner), url.PathEscape(repo), hookID)
	return c.DoEmpty(ctx, http.MethodPost, path, nil, nil, http.StatusNoContent)
}
