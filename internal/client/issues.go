package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Label models an issue/PR label in Gitea.
type Label struct {
	ID          int64  `json:"id"          validate:"required,gt=0"`
	Name        string `json:"name"        validate:"required"`
	Color       string `json:"color"       validate:"required,hexcolor|hexadecimal"`
	Description string `json:"description"`
}

// CreateLabelRequest models `POST /api/v1/repos/{owner}/{repo}/labels`.
type CreateLabelRequest struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description,omitempty"`
}

// Issue models a Gitea issue DTO.
type Issue struct {
	ID       int64   `json:"id"       validate:"required,gt=0"`
	Number   int64   `json:"number"   validate:"required,gt=0"`
	Title    string  `json:"title"    validate:"required"`
	Body     string  `json:"body"`
	State    string  `json:"state"    validate:"required,oneof=open closed"`
	Comments int     `json:"comments" validate:"gte=0"`
	User     User    `json:"user"     validate:"required"`
	Labels   []Label `json:"labels"`
}

// CreateIssueRequest models `POST /api/v1/repos/{owner}/{repo}/issues`.
type CreateIssueRequest struct {
	Title  string  `json:"title"`
	Body   string  `json:"body,omitempty"`
	Labels []int64 `json:"labels,omitempty"`
}

// UpdateIssueRequest models `PATCH /api/v1/repos/{owner}/{repo}/issues/{index}`.
type UpdateIssueRequest struct {
	Title *string `json:"title,omitempty"`
	Body  *string `json:"body,omitempty"`
	State *string `json:"state,omitempty"`
}

// IssueLabelsRequest models `POST /api/v1/repos/{owner}/{repo}/issues/{index}/labels`.
type IssueLabelsRequest struct {
	Labels []int64 `json:"labels"`
}

// Comment models an issue or PR comment DTO.
type Comment struct {
	ID   int64  `json:"id"   validate:"required,gt=0"`
	Body string `json:"body" validate:"required"`
	User User   `json:"user" validate:"required"`
}

// CreateCommentRequest models `POST /api/v1/repos/{owner}/{repo}/issues/{index}/comments`.
type CreateCommentRequest struct {
	Body string `json:"body"`
}

// CreateLabel calls `POST /api/v1/repos/{owner}/{repo}/labels`.
func (c *Client) CreateLabel(
	ctx context.Context,
	owner, repo string,
	req CreateLabelRequest,
) (Label, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/labels", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[Label](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// ListRepoLabels calls `GET /api/v1/repos/{owner}/{repo}/labels`.
func (c *Client) ListRepoLabels(ctx context.Context, owner, repo string) ([]Label, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/labels", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[[]Label](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// CreateIssue calls `POST /api/v1/repos/{owner}/{repo}/issues`.
func (c *Client) CreateIssue(
	ctx context.Context,
	owner, repo string,
	req CreateIssueRequest,
) (Issue, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[Issue](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// GetIssue calls `GET /api/v1/repos/{owner}/{repo}/issues/{index}`.
func (c *Client) GetIssue(ctx context.Context, owner, repo string, index int64) (Issue, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), index)
	return DoJSON[Issue](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// UpdateIssue calls `PATCH /api/v1/repos/{owner}/{repo}/issues/{index}`.
// Gitea historically returns 201 Created on issue PATCH operations; both 200 and 201 are accepted.
func (c *Client) UpdateIssue(
	ctx context.Context,
	owner, repo string,
	index int64,
	req UpdateIssueRequest,
) (Issue, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), index)
	return DoJSON[Issue](ctx, c, http.MethodPatch, path, nil, req, http.StatusOK, http.StatusCreated)
}

// ListIssues calls `GET /api/v1/repos/{owner}/{repo}/issues`.
func (c *Client) ListIssues(
	ctx context.Context,
	owner, repo string,
	query url.Values,
) ([]Issue, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[[]Issue](ctx, c, http.MethodGet, path, query, nil, http.StatusOK)
}

// AttachIssueLabels calls `POST /api/v1/repos/{owner}/{repo}/issues/{index}/labels`.
func (c *Client) AttachIssueLabels(
	ctx context.Context,
	owner, repo string,
	index int64,
	labelIDs []int64,
) ([]Label, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/labels", url.PathEscape(owner), url.PathEscape(repo), index)
	return DoJSON[[]Label](
		ctx,
		c,
		http.MethodPost,
		path,
		nil,
		IssueLabelsRequest{Labels: labelIDs},
		http.StatusOK,
	)
}

// CreateIssueComment calls `POST /api/v1/repos/{owner}/{repo}/issues/{index}/comments`.
func (c *Client) CreateIssueComment(
	ctx context.Context,
	owner, repo string,
	index int64,
	body string,
) (Comment, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(repo), index)
	return DoJSON[Comment](
		ctx,
		c,
		http.MethodPost,
		path,
		nil,
		CreateCommentRequest{Body: body},
		http.StatusCreated,
	)
}
