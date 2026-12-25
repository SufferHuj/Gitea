package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Repository models a Gitea repository DTO.
type Repository struct {
	ID            int64  `json:"id"             validate:"required,gt=0"`
	Name          string `json:"name"           validate:"required"`
	FullName      string `json:"full_name"      validate:"required,contains=/"`
	Description   string `json:"description"`
	Private       bool   `json:"private"`
	Empty         bool   `json:"empty"`
	Fork          bool   `json:"fork"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"       validate:"required,url"`
	CloneURL      string `json:"clone_url"      validate:"required,url"`
	Owner         User   `json:"owner"          validate:"required"`
}

// CreateRepoRequest models `POST /api/v1/user/repos` and `POST /api/v1/orgs/{org}/repos`.
type CreateRepoRequest struct {
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	Private       bool   `json:"private"`
	AutoInit      bool   `json:"auto_init"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Readme        string `json:"readme,omitempty"`
}

// UpdateRepoRequest models `PATCH /api/v1/repos/{owner}/{repo}`.
type UpdateRepoRequest struct {
	Name          *string `json:"name,omitempty"`
	Description   *string `json:"description,omitempty"`
	Private       *bool   `json:"private,omitempty"`
	DefaultBranch *string `json:"default_branch,omitempty"`
}

// AddCollaboratorRequest models `PUT /api/v1/repos/{owner}/{repo}/collaborators/{collaborator}`.
type AddCollaboratorRequest struct {
	Permission string `json:"permission,omitempty"` // read | write | admin
}

// PayloadCommit represents commit metadata attached to a Branch DTO.
type PayloadCommit struct {
	ID      string `json:"id"      validate:"required,len=40,hexadecimal"`
	Message string `json:"message"`
}

// Branch models a Git branch returned by Gitea REST API.
type Branch struct {
	Name   string        `json:"name"   validate:"required"`
	Commit PayloadCommit `json:"commit" validate:"required"`
}

// CreateBranchRequest models `POST /api/v1/repos/{owner}/{repo}/branches`.
type CreateBranchRequest struct {
	NewBranchName string `json:"new_branch_name"`
	OldRefName    string `json:"old_ref_name,omitempty"`
}

// CreateUserRepo calls `POST /api/v1/user/repos` for the authenticated user.
func (c *Client) CreateUserRepo(ctx context.Context, req CreateRepoRequest) (Repository, *RawResponse, error) {
	return DoJSON[Repository](ctx, c, http.MethodPost, "/api/v1/user/repos", nil, req, http.StatusCreated)
}

// CreateOrgRepo calls `POST /api/v1/orgs/{org}/repos`.
func (c *Client) CreateOrgRepo(ctx context.Context, org string, req CreateRepoRequest) (Repository, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/orgs/%s/repos", url.PathEscape(org))
	return DoJSON[Repository](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// GetRepo calls `GET /api/v1/repos/{owner}/{repo}`.
func (c *Client) GetRepo(ctx context.Context, owner, repo string) (Repository, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[Repository](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// UpdateRepo calls `PATCH /api/v1/repos/{owner}/{repo}`.
func (c *Client) UpdateRepo(
	ctx context.Context,
	owner, repo string,
	req UpdateRepoRequest,
) (Repository, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[Repository](ctx, c, http.MethodPatch, path, nil, req, http.StatusOK)
}

// DeleteRepo calls `DELETE /api/v1/repos/{owner}/{repo}`.
func (c *Client) DeleteRepo(ctx context.Context, owner, repo string) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	return c.DoEmpty(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent)
}

// AddCollaborator calls `PUT /api/v1/repos/{owner}/{repo}/collaborators/{collaborator}`.
func (c *Client) AddCollaborator(
	ctx context.Context,
	owner, repo, collaborator, permission string,
) (*RawResponse, error) {
	path := fmt.Sprintf(
		"/api/v1/repos/%s/%s/collaborators/%s",
		url.PathEscape(owner),
		url.PathEscape(repo),
		url.PathEscape(collaborator),
	)
	return c.DoEmpty(
		ctx,
		http.MethodPut,
		path,
		nil,
		AddCollaboratorRequest{Permission: permission},
		http.StatusNoContent,
	)
}

// CreateBranch calls `POST /api/v1/repos/{owner}/{repo}/branches`.
func (c *Client) CreateBranch(
	ctx context.Context,
	owner, repo string,
	req CreateBranchRequest,
) (Branch, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/branches", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[Branch](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// GetBranch calls `GET /api/v1/repos/{owner}/{repo}/branches/{branch}`.
func (c *Client) GetBranch(ctx context.Context, owner, repo, branch string) (Branch, *RawResponse, error) {
	path := fmt.Sprintf(
		"/api/v1/repos/%s/%s/branches/%s",
		url.PathEscape(owner),
		url.PathEscape(repo),
		url.PathEscape(branch),
	)
	return DoJSON[Branch](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}
