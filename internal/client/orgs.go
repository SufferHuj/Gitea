package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Organization models a Gitea organization DTO.
type Organization struct {
	ID          int64  `json:"id"          validate:"required,gt=0"`
	Name        string `json:"name"        validate:"required"`
	Username    string `json:"username"`
	FullName    string `json:"full_name"`
	Description string `json:"description"`
	Visibility  string `json:"visibility"  validate:"omitempty,oneof=public limited private"`
}

// CreateOrgRequest models `POST /api/v1/orgs`.
type CreateOrgRequest struct {
	Username                  string `json:"username"`
	FullName                  string `json:"full_name,omitempty"`
	Description               string `json:"description,omitempty"`
	Visibility                string `json:"visibility,omitempty"`
	RepoAdminChangeTeamAccess bool   `json:"repo_admin_change_team_access,omitempty"`
}

// Team models an organization team in Gitea.
type Team struct {
	ID                      int64             `json:"id"                        validate:"required,gt=0"`
	Name                    string            `json:"name"                      validate:"required"`
	Description             string            `json:"description"`
	Permission              string            `json:"permission"                validate:"required,oneof=none read write admin owner"`
	IncludesAllRepositories bool              `json:"includes_all_repositories"`
	Units                   []string          `json:"units"`
	UnitsMap                map[string]string `json:"units_map"`
}

// CreateTeamRequest models `POST /api/v1/orgs/{org}/teams`.
type CreateTeamRequest struct {
	Name                    string            `json:"name"`
	Description             string            `json:"description,omitempty"`
	Permission              string            `json:"permission,omitempty"`
	IncludesAllRepositories bool              `json:"includes_all_repositories"`
	CanCreateOrgRepo        bool              `json:"can_create_org_repo,omitempty"`
	Units                   []string          `json:"units,omitempty"`
	UnitsMap                map[string]string `json:"units_map,omitempty"`
}

// CreateOrg calls `POST /api/v1/orgs`.
func (c *Client) CreateOrg(ctx context.Context, req CreateOrgRequest) (Organization, *RawResponse, error) {
	return DoJSON[Organization](ctx, c, http.MethodPost, "/api/v1/orgs", nil, req, http.StatusCreated)
}

// GetOrg calls `GET /api/v1/orgs/{org}`.
func (c *Client) GetOrg(ctx context.Context, org string) (Organization, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/orgs/%s", url.PathEscape(org))
	return DoJSON[Organization](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// DeleteOrg calls `DELETE /api/v1/orgs/{org}`.
func (c *Client) DeleteOrg(ctx context.Context, org string) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/orgs/%s", url.PathEscape(org))
	return c.DoEmpty(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent)
}

// ListOrgRepos calls `GET /api/v1/orgs/{org}/repos`.
func (c *Client) ListOrgRepos(ctx context.Context, org string) ([]Repository, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/orgs/%s/repos", url.PathEscape(org))
	return DoJSON[[]Repository](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// CreateTeam calls `POST /api/v1/orgs/{org}/teams`.
func (c *Client) CreateTeam(ctx context.Context, org string, req CreateTeamRequest) (Team, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/orgs/%s/teams", url.PathEscape(org))
	return DoJSON[Team](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// AddTeamMember calls `PUT /api/v1/teams/{id}/members/{username}`.
func (c *Client) AddTeamMember(ctx context.Context, teamID int64, username string) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/teams/%d/members/%s", teamID, url.PathEscape(username))
	return c.DoEmpty(ctx, http.MethodPut, path, nil, nil, http.StatusNoContent)
}

// AddTeamRepo calls `PUT /api/v1/teams/{id}/repos/{org}/{repo}`.
func (c *Client) AddTeamRepo(ctx context.Context, teamID int64, org, repo string) (*RawResponse, error) {
	path := fmt.Sprintf(
		"/api/v1/teams/%d/repos/%s/%s",
		teamID,
		url.PathEscape(org),
		url.PathEscape(repo),
	)
	return c.DoEmpty(ctx, http.MethodPut, path, nil, nil, http.StatusNoContent)
}
