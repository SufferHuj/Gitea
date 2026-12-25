package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// UserRow mirrors columns of `public."user"` verified during live PostgreSQL reconnaissance.
type UserRow struct {
	ID             int64
	LowerName      string
	Name           string
	Email          string
	PasswdHash     string
	PasswdHashAlgo string
	Salt           string
	IsActive       bool
	IsAdmin        bool
	Type           int
	NumRepos       int
}

// AccessTokenRow mirrors `public.access_token`, allowing verification that Gitea stores
// salted hashes (`token_hash`, `token_salt`) and `token_last_eight` rather than plaintext tokens.
type AccessTokenRow struct {
	ID             int64
	UID            int64
	Name           string
	TokenHash      string
	TokenSalt      string
	TokenLastEight string
	Scope          string
}

// RepositoryRow mirrors `public.repository`.
type RepositoryRow struct {
	ID              int64
	OwnerID         int64
	OwnerName       string
	LowerName       string
	Name            string
	DefaultBranch   string
	IsPrivate       bool
	IsEmpty         bool
	NumIssues       int
	NumClosedIssues int
	NumPulls        int
	NumClosedPulls  int
}

// BranchRow mirrors `public.branch`.
type BranchRow struct {
	ID        int64
	RepoID    int64
	Name      string
	CommitID  string
	PusherID  int64
	IsDeleted bool
}

// IssueRow mirrors `public.issue` (covers both regular issues where `IsPull=false` and PR backing rows where `IsPull=true`).
type IssueRow struct {
	ID          int64
	RepoID      int64
	Index       int64
	PosterID    int64
	Name        string
	Content     string
	IsClosed    bool
	IsPull      bool
	NumComments int
	ClosedUnix  int64
}

// PullRequestRow mirrors `public.pull_request`.
type PullRequestRow struct {
	ID             int64
	Status         int
	IssueID        int64
	Index          int64
	HeadRepoID     int64
	BaseRepoID     int64
	HeadBranch     string
	BaseBranch     string
	HasMerged      bool
	MergedCommitID string
	MergerID       int64
	MergedUnix     int64
}

// Gitea webhook `last_status` constants (`models/webhook/webhook.go`).
const (
	HookStatusNone    = 0
	HookStatusSucceed = 1
	HookStatusFail    = 2
)

// WebhookRow mirrors `public.webhook` metadata (intentionally excluding plaintext `secret`).
type WebhookRow struct {
	ID         int64
	RepoID     int64
	OwnerID    int64
	URL        string
	HTTPMethod string
	IsActive   bool
	Type       string
	LastStatus int
}

// HookTaskRow mirrors `public.hook_task` for asynchronous webhook delivery inspection.
type HookTaskRow struct {
	ID              int64
	HookID          int64
	UUID            string
	EventType       string
	IsDelivered     bool
	IsSucceed       bool
	PayloadContent  string
	ResponseContent string
}

// GetUserByLogin fetches a user or organization record from `public."user"` by case-insensitive login.
func (s *Store) GetUserByLogin(ctx context.Context, login string) (UserRow, error) {
	const q = `
		SELECT id, lower_name, name, COALESCE(email, ''),
		       COALESCE(passwd, ''), COALESCE(passwd_hash_algo, ''), COALESCE(salt, ''),
		       is_active, is_admin, type, num_repos
		FROM public."user"
		WHERE lower_name = LOWER($1)`

	var row UserRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, login).Scan(
			&row.ID,
			&row.LowerName,
			&row.Name,
			&row.Email,
			&row.PasswdHash,
			&row.PasswdHashAlgo,
			&row.Salt,
			&row.IsActive,
			&row.IsAdmin,
			&row.Type,
			&row.NumRepos,
		)
	})
	if err != nil {
		return UserRow{}, fmt.Errorf("query user %q: %w", login, err)
	}
	return row, nil
}

// GetAccessTokenByID fetches a PAT record from `public.access_token`.
func (s *Store) GetAccessTokenByID(ctx context.Context, tokenID int64) (AccessTokenRow, error) {
	const q = `
		SELECT id, uid, name, token_hash, token_salt, token_last_eight, COALESCE(scope, '')
		FROM public.access_token
		WHERE id = $1`

	var row AccessTokenRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, tokenID).Scan(
			&row.ID,
			&row.UID,
			&row.Name,
			&row.TokenHash,
			&row.TokenSalt,
			&row.TokenLastEight,
			&row.Scope,
		)
	})
	if err != nil {
		return AccessTokenRow{}, fmt.Errorf("query access_token id=%d: %w", tokenID, err)
	}
	return row, nil
}

// GetRepositoryByOwnerAndName fetches a repository row by owner login and repository name.
func (s *Store) GetRepositoryByOwnerAndName(ctx context.Context, owner, name string) (RepositoryRow, error) {
	const q = `
		SELECT r.id, r.owner_id, COALESCE(r.owner_name, u.name), r.lower_name, r.name,
		       COALESCE(r.default_branch, ''), r.is_private, r.is_empty,
		       r.num_issues, r.num_closed_issues, r.num_pulls, r.num_closed_pulls
		FROM public.repository r
		JOIN public."user" u ON u.id = r.owner_id
		WHERE u.lower_name = LOWER($1) AND r.lower_name = LOWER($2)`

	var row RepositoryRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, owner, name).Scan(
			&row.ID,
			&row.OwnerID,
			&row.OwnerName,
			&row.LowerName,
			&row.Name,
			&row.DefaultBranch,
			&row.IsPrivate,
			&row.IsEmpty,
			&row.NumIssues,
			&row.NumClosedIssues,
			&row.NumPulls,
			&row.NumClosedPulls,
		)
	})
	if err != nil {
		return RepositoryRow{}, fmt.Errorf("query repository %s/%s: %w", owner, name, err)
	}
	return row, nil
}

// CountRepositoriesByOwnerAndName returns the exact row count for `(owner_id, lower_name)` in `public.repository`.
func (s *Store) CountRepositoriesByOwnerAndName(ctx context.Context, ownerID int64, name string) (int, error) {
	const q = `
		SELECT COUNT(*)
		FROM public.repository
		WHERE owner_id = $1 AND lower_name = LOWER($2)`

	var count int
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, ownerID, name).Scan(&count)
	})
	if err != nil {
		return 0, fmt.Errorf("count repository owner_id=%d name=%q: %w", ownerID, name, err)
	}
	return count, nil
}

// GetBranchByRepoAndName fetches a branch record from `public.branch`.
func (s *Store) GetBranchByRepoAndName(ctx context.Context, repoID int64, branchName string) (BranchRow, error) {
	const q = `
		SELECT id, repo_id, name, commit_id, COALESCE(pusher_id, 0), is_deleted
		FROM public.branch
		WHERE repo_id = $1 AND name = $2`

	var row BranchRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, repoID, branchName).Scan(
			&row.ID,
			&row.RepoID,
			&row.Name,
			&row.CommitID,
			&row.PusherID,
			&row.IsDeleted,
		)
	})
	if err != nil {
		return BranchRow{}, fmt.Errorf("query branch repo_id=%d name=%q: %w", repoID, branchName, err)
	}
	return row, nil
}

// CountBranchesByRepoAndName returns the exact row count for `(repo_id, name)` in `public.branch`.
func (s *Store) CountBranchesByRepoAndName(ctx context.Context, repoID int64, branchName string) (int, error) {
	const q = `
		SELECT COUNT(*)
		FROM public.branch
		WHERE repo_id = $1 AND name = $2`

	var count int
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, repoID, branchName).Scan(&count)
	})
	if err != nil {
		return 0, fmt.Errorf("count branch repo_id=%d name=%q: %w", repoID, branchName, err)
	}
	return count, nil
}

// GetIssueByRepoAndIndex fetches an issue (or PR backing issue) from `public.issue` by `(repo_id, index)`.
func (s *Store) GetIssueByRepoAndIndex(ctx context.Context, repoID, index int64) (IssueRow, error) {
	const q = `
		SELECT id, repo_id, index, poster_id, name, COALESCE(content, ''),
		       is_closed, is_pull, num_comments, COALESCE(closed_unix, 0)
		FROM public.issue
		WHERE repo_id = $1 AND index = $2`

	var row IssueRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, repoID, index).Scan(
			&row.ID,
			&row.RepoID,
			&row.Index,
			&row.PosterID,
			&row.Name,
			&row.Content,
			&row.IsClosed,
			&row.IsPull,
			&row.NumComments,
			&row.ClosedUnix,
		)
	})
	if err != nil {
		return IssueRow{}, fmt.Errorf("query issue repo_id=%d index=%d: %w", repoID, index, err)
	}
	return row, nil
}

// ListIssueIndicesByRepo returns ordered `index` numbers for all issues/PRs in a repository.
func (s *Store) ListIssueIndicesByRepo(ctx context.Context, repoID int64) ([]int64, error) {
	const q = `
		SELECT index
		FROM public.issue
		WHERE repo_id = $1
		ORDER BY index ASC`

	var indices []int64
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		rows, qErr := tx.Query(ctx, q, repoID)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()

		for rows.Next() {
			var idx int64
			if scanErr := rows.Scan(&idx); scanErr != nil {
				return scanErr
			}
			indices = append(indices, idx)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list issue indices repo_id=%d: %w", repoID, err)
	}
	return indices, nil
}

// GetPullRequestByBaseRepoAndIndex fetches a Pull Request row from `public.pull_request`.
func (s *Store) GetPullRequestByBaseRepoAndIndex(ctx context.Context, baseRepoID, index int64) (PullRequestRow, error) {
	const q = `
		SELECT id, status, issue_id, index, head_repo_id, base_repo_id,
		       COALESCE(head_branch, ''), COALESCE(base_branch, ''),
		       has_merged, COALESCE(merged_commit_id, ''),
		       COALESCE(merger_id, 0), COALESCE(merged_unix, 0)
		FROM public.pull_request
		WHERE base_repo_id = $1 AND index = $2`

	var row PullRequestRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, baseRepoID, index).Scan(
			&row.ID,
			&row.Status,
			&row.IssueID,
			&row.Index,
			&row.HeadRepoID,
			&row.BaseRepoID,
			&row.HeadBranch,
			&row.BaseBranch,
			&row.HasMerged,
			&row.MergedCommitID,
			&row.MergerID,
			&row.MergedUnix,
		)
	})
	if err != nil {
		return PullRequestRow{}, fmt.Errorf("query pull_request base_repo_id=%d index=%d: %w", baseRepoID, index, err)
	}
	return row, nil
}

// ListHookTasksByHookID returns webhook delivery task records ordered chronologically.
func (s *Store) ListHookTasksByHookID(ctx context.Context, hookID int64) ([]HookTaskRow, error) {
	const q = `
		SELECT id, hook_id, uuid, COALESCE(event_type, ''),
		       is_delivered, is_succeed,
		       COALESCE(payload_content, ''), COALESCE(response_content, '')
		FROM public.hook_task
		WHERE hook_id = $1
		ORDER BY id ASC`

	var out []HookTaskRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		rows, qErr := tx.Query(ctx, q, hookID)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()

		for rows.Next() {
			var r HookTaskRow
			if scanErr := rows.Scan(
				&r.ID,
				&r.HookID,
				&r.UUID,
				&r.EventType,
				&r.IsDelivered,
				&r.IsSucceed,
				&r.PayloadContent,
				&r.ResponseContent,
			); scanErr != nil {
				return scanErr
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list hook_task hook_id=%d: %w", hookID, err)
	}
	return out, nil
}

// GetWebhookByID fetches a webhook configuration and its latest delivery status (`last_status`) from `public.webhook`.
func (s *Store) GetWebhookByID(ctx context.Context, hookID int64) (WebhookRow, error) {
	const q = `
		SELECT id, COALESCE(repo_id, 0), COALESCE(owner_id, 0),
		       COALESCE(url, ''), COALESCE(http_method, ''),
		       COALESCE(is_active, false), COALESCE(type, ''), COALESCE(last_status, 0)
		FROM public.webhook
		WHERE id = $1`

	var row WebhookRow
	err := s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, q, hookID).Scan(
			&row.ID,
			&row.RepoID,
			&row.OwnerID,
			&row.URL,
			&row.HTTPMethod,
			&row.IsActive,
			&row.Type,
			&row.LastStatus,
		)
	})
	if err != nil {
		return WebhookRow{}, fmt.Errorf("query webhook id=%d: %w", hookID, err)
	}
	return row, nil
}
