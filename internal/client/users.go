package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// VersionResponse models `GET /api/v1/version`.
type VersionResponse struct {
	Version string `json:"version" validate:"required"`
}

// User models a Gitea user account DTO.
type User struct {
	ID         int64  `json:"id"         validate:"required,gt=0"`
	Login      string `json:"login"      validate:"required,min=1"`
	FullName   string `json:"full_name"`
	Email      string `json:"email"`
	IsAdmin    bool   `json:"is_admin"`
	Visibility string `json:"visibility"`
}

// CreateUserRequest models `POST /api/v1/admin/users`.
type CreateUserRequest struct {
	Username           string `json:"username"`
	Email              string `json:"email"`
	Password           string `json:"password"`
	FullName           string `json:"full_name,omitempty"`
	MustChangePassword *bool  `json:"must_change_password,omitempty"`
	SendNotify         bool   `json:"send_notify"`
	Visibility         string `json:"visibility,omitempty"`
}

// CreateTokenRequest models `POST /api/v1/users/{username}/tokens`.
type CreateTokenRequest struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes,omitempty"`
}

// AccessToken models a Gitea Personal Access Token response DTO.
// Note: `SHA1` (plaintext token) is populated by Gitea ONLY upon creation (201 Created).
type AccessToken struct {
	ID             int64    `json:"id"               validate:"required,gt=0"`
	Name           string   `json:"name"             validate:"required"`
	SHA1           string   `json:"sha1"`
	TokenLastEight string   `json:"token_last_eight" validate:"required,len=8"`
	Scopes         []string `json:"scopes"`
}

// GetVersion calls `GET /api/v1/version`.
func (c *Client) GetVersion(ctx context.Context) (VersionResponse, *RawResponse, error) {
	return DoJSON[VersionResponse](ctx, c, http.MethodGet, "/api/v1/version", nil, nil, http.StatusOK)
}

// GetCurrentUser calls `GET /api/v1/user` for the currently authenticated principal.
func (c *Client) GetCurrentUser(ctx context.Context) (User, *RawResponse, error) {
	return DoJSON[User](ctx, c, http.MethodGet, "/api/v1/user", nil, nil, http.StatusOK)
}

// GetUser calls `GET /api/v1/users/{username}`.
func (c *Client) GetUser(ctx context.Context, username string) (User, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/users/%s", url.PathEscape(username))
	return DoJSON[User](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// AdminCreateUser calls `POST /api/v1/admin/users` (requires admin privileges).
func (c *Client) AdminCreateUser(ctx context.Context, req CreateUserRequest) (User, *RawResponse, error) {
	return DoJSON[User](ctx, c, http.MethodPost, "/api/v1/admin/users", nil, req, http.StatusCreated)
}

// AdminDeleteUser calls `DELETE /api/v1/admin/users/{username}`.
// When purge is true, Gitea cascades deletion across the user's repositories, organizations, and tokens.
func (c *Client) AdminDeleteUser(ctx context.Context, username string, purge bool) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/admin/users/%s", url.PathEscape(username))
	var q url.Values
	if purge {
		q = url.Values{"purge": {"true"}}
	}
	return c.DoEmpty(ctx, http.MethodDelete, path, q, nil, http.StatusNoContent)
}

// CreateAccessToken calls `POST /api/v1/users/{username}/tokens`.
// Gitea requires HTTP Basic authentication (or admin Basic Auth) on this endpoint.
func (c *Client) CreateAccessToken(
	ctx context.Context,
	username string,
	req CreateTokenRequest,
) (AccessToken, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/users/%s/tokens", url.PathEscape(username))
	return DoJSON[AccessToken](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// ListAccessTokens calls `GET /api/v1/users/{username}/tokens`.
func (c *Client) ListAccessTokens(ctx context.Context, username string) ([]AccessToken, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/users/%s/tokens", url.PathEscape(username))
	return DoJSON[[]AccessToken](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// DeleteAccessToken calls `DELETE /api/v1/users/{username}/tokens/{token}` (accepts token ID or name).
func (c *Client) DeleteAccessToken(ctx context.Context, username, tokenIDOrName string) (*RawResponse, error) {
	path := fmt.Sprintf(
		"/api/v1/users/%s/tokens/%s",
		url.PathEscape(username),
		url.PathEscape(tokenIDOrName),
	)
	return c.DoEmpty(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent)
}
