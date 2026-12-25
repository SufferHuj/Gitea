package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// PRBranchInfo models head/base branch pointers on a Gitea PullRequest DTO.
type PRBranchInfo struct {
	Label  string `json:"label"`
	Ref    string `json:"ref"     validate:"required"`
	SHA    string `json:"sha"     validate:"required,len=40,hexadecimal"`
	RepoID int64  `json:"repo_id" validate:"required,gt=0"`
}

// PullRequest models a Gitea Pull Request response DTO.
type PullRequest struct {
	ID             int64        `json:"id"               validate:"required,gt=0"`
	Number         int64        `json:"number"           validate:"required,gt=0"`
	Title          string       `json:"title"            validate:"required"`
	Body           string       `json:"body"`
	State          string       `json:"state"            validate:"required,oneof=open closed"`
	Mergeable      bool         `json:"mergeable"`
	Merged         bool         `json:"merged"`
	MergeCommitSHA *string      `json:"merge_commit_sha" validate:"omitempty,len=40,hexadecimal"`
	MergedBy       *User        `json:"merged_by"`
	Head           PRBranchInfo `json:"head"             validate:"required"`
	Base           PRBranchInfo `json:"base"             validate:"required"`
	User           User         `json:"user"             validate:"required"`
}

// CreatePullRequestRequest models `POST /api/v1/repos/{owner}/{repo}/pulls`.
type CreatePullRequestRequest struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Head  string `json:"head"`
	Base  string `json:"base"`
}

// PullReview models a Gitea Pull Request review DTO.
type PullReview struct {
	ID       int64  `json:"id"        validate:"required,gt=0"`
	State    string `json:"state"     validate:"required"`
	Body     string `json:"body"`
	CommitID string `json:"commit_id"`
	User     User   `json:"user"      validate:"required"`
}

// CreatePullReviewRequest models `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/reviews`.
// Event values: `APPROVED`, `REQUEST_CHANGES`, `COMMENT`, `PENDING`.
type CreatePullReviewRequest struct {
	Event    string `json:"event"`
	Body     string `json:"body,omitempty"`
	CommitID string `json:"commit_id,omitempty"`
}

// MergePullRequestRequest models `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/merge`.
// Do values: `merge`, `squash`, `rebase`, `rebase-merge`, `fast-forward-only`.
type MergePullRequestRequest struct {
	Do                     string `json:"do"`
	MergeTitleField        string `json:"merge_title_field,omitempty"`
	MergeMessageField      string `json:"merge_message_field,omitempty"`
	DeleteBranchAfterMerge bool   `json:"delete_branch_after_merge,omitempty"`
}

// CreatePullRequest calls `POST /api/v1/repos/{owner}/{repo}/pulls`.
func (c *Client) CreatePullRequest(
	ctx context.Context,
	owner, repo string,
	req CreatePullRequestRequest,
) (PullRequest, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls", url.PathEscape(owner), url.PathEscape(repo))
	return DoJSON[PullRequest](ctx, c, http.MethodPost, path, nil, req, http.StatusCreated)
}

// GetPullRequest calls `GET /api/v1/repos/{owner}/{repo}/pulls/{index}`.
func (c *Client) GetPullRequest(
	ctx context.Context,
	owner, repo string,
	index int64,
) (PullRequest, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), index)
	return DoJSON[PullRequest](ctx, c, http.MethodGet, path, nil, nil, http.StatusOK)
}

// CreatePullReview calls `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/reviews`.
func (c *Client) CreatePullReview(
	ctx context.Context,
	owner, repo string,
	index int64,
	req CreatePullReviewRequest,
) (PullReview, *RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/reviews", url.PathEscape(owner), url.PathEscape(repo), index)
	return DoJSON[PullReview](ctx, c, http.MethodPost, path, nil, req, http.StatusOK)
}

// MergePullRequest calls `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/merge`.
// Gitea returns an empty 200 OK (or 204) body upon successful merge.
func (c *Client) MergePullRequest(
	ctx context.Context,
	owner, repo string,
	index int64,
	req MergePullRequestRequest,
) (*RawResponse, error) {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/merge", url.PathEscape(owner), url.PathEscape(repo), index)
	return c.DoEmpty(ctx, http.MethodPost, path, nil, req, http.StatusOK, http.StatusNoContent)
}
