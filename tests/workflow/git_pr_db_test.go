package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/client"
	"github.com/SufferHuj/Gitea/internal/testdata"
)

func TestWorkflow_GitPullRequestReviewMergeAutoCloseAndPostgresIntegrity(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB, "PostgreSQL read-only store must be initialized")
	require.NotNil(t, suite.OpenAPI, "OpenAPI specification must be initialized")

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)

		author := suite.NewIsolatedUser(t, "author")
		reviewer := suite.NewIsolatedUser(t, "reviewer")
		org := suite.NewIsolatedOrg(t, author, "eng", "private")

		var orgRepo client.Repository
		allurex.Step(ctx, "Provision org maintainers team, add reviewer, and create auto-init repository", func(stepCtx context.Context) {
			team, _, err := author.Client.CreateTeam(stepCtx, org.Name, client.CreateTeamRequest{
				Name:       "maintainers",
				Permission: "write",
				Units:      []string{"repo.code", "repo.issues", "repo.pulls"},
			})
			require.NoError(t, err)

			_, err = author.Client.AddTeamMember(stepCtx, team.ID, reviewer.Username)
			require.NoError(t, err)

			createdRepo, rawRepo, err := author.Client.CreateOrgRepo(stepCtx, org.Name, testdata.NewRepoRequest("service", true, true))
			require.NoError(t, err)
			require.NoError(t, rawRepo.ValidateOpenAPI(stepCtx, suite.OpenAPI))
			orgRepo = createdRepo

			_, err = author.Client.AddTeamRepo(stepCtx, team.ID, org.Name, orgRepo.Name)
			require.NoError(t, err)
		})

		var bugIssue client.Issue
		allurex.Step(ctx, "Open Issue #1 and verify initial open state in PostgreSQL", func(stepCtx context.Context) {
			created, _, err := author.Client.CreateIssue(stepCtx, org.Name, orgRepo.Name, testdata.NewIssueRequest("bugfix"))
			require.NoError(t, err)
			assert.Equal(t, int64(1), created.Number)
			bugIssue = created

			dbIssue, err := suite.DB.GetIssueByRepoAndIndex(stepCtx, orgRepo.ID, bugIssue.Number)
			require.NoError(t, err)
			assert.Equal(t, bugIssue.ID, dbIssue.ID)
			assert.Equal(t, author.User.ID, dbIssue.PosterID)
			assert.False(t, dbIssue.IsClosed)
			assert.False(t, dbIssue.IsPull)
		})

		featureBranch := testdata.UniqueBranchName("fix-issue")
		const committedFilePath = "internal/service/handler.go"
		initialSource := []byte("package service\n\nfunc Health() string {\n\treturn \"ok\"\n}\n")
		expectedSource := []byte("package service\n\nfunc Health() string {\n\treturn \"ok-v2\"\n}\n")

		var featureCommitSHA string
		allurex.Step(ctx, "Create feature branch, commit and optimistically update file (with stale-SHA guard), and verify branch in PostgreSQL", func(stepCtx context.Context) {
			_, _, err := author.Client.CreateBranch(stepCtx, org.Name, orgRepo.Name, client.CreateBranchRequest{
				NewBranchName: featureBranch,
				OldRefName:    "main",
			})
			require.NoError(t, err)

			fileResp, rawFile, err := author.Client.CreateFileFromBytes(
				stepCtx,
				org.Name,
				orgRepo.Name,
				committedFilePath,
				featureBranch,
				"feat(service): initial health handler",
				initialSource,
			)
			require.NoError(t, err)
			require.NoError(t, rawFile.ValidateOpenAPI(stepCtx, suite.OpenAPI))
			assert.Equal(t, committedFilePath, fileResp.Content.Path)

			// Optimistic concurrency update via PUT /contents with current blob SHA succeeds (200 OK).
			commitMsg := fmt.Sprintf("feat(service): bump health handler to v2\n\nFixes #%d", bugIssue.Number)
			updatedResp, rawUpdated, err := author.Client.UpdateFileFromBytes(
				stepCtx,
				org.Name,
				orgRepo.Name,
				committedFilePath,
				featureBranch,
				commitMsg,
				fileResp.Content.SHA,
				expectedSource,
			)
			require.NoError(t, err)
			require.NoError(t, rawUpdated.ValidateOpenAPI(stepCtx, suite.OpenAPI))
			assert.NotEqual(t, fileResp.Content.SHA, updatedResp.Content.SHA)
			featureCommitSHA = updatedResp.Commit.SHA

			// Reusing the now-stale initial blob SHA must be rejected deterministically (400/409/422).
			_, _, staleErr := author.Client.Clone(client.WithNoRetry()).UpdateFileFromBytes(
				stepCtx,
				org.Name,
				orgRepo.Name,
				committedFilePath,
				featureBranch,
				"chore: stale sha update must fail",
				fileResp.Content.SHA,
				[]byte("stale write\n"),
			)
			require.Error(t, staleErr)
			staleAPIErr, ok := client.AsAPIError(staleErr)
			require.True(t, ok)
			assert.Contains(t, []int{http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity}, staleAPIErr.StatusCode)

			// Gitea updates public.branch asynchronously via internal post-receive hook; poll briefly.
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				dbBranch, dbErr := suite.DB.GetBranchByRepoAndName(stepCtx, orgRepo.ID, featureBranch)
				if !assert.NoError(collect, dbErr) {
					return
				}
				assert.Equal(collect, featureCommitSHA, dbBranch.CommitID)
				assert.Equal(collect, author.User.ID, dbBranch.PusherID)
				assert.False(collect, dbBranch.IsDeleted)
			}, 5*time.Second, 80*time.Millisecond)
		})

		var pr client.PullRequest
		allurex.Step(ctx, "Open Pull Request and verify relational link (pull_request -> issue) in PostgreSQL", func(stepCtx context.Context) {
			createdPR, rawPR, err := author.Client.CreatePullRequest(stepCtx, org.Name, orgRepo.Name, client.CreatePullRequestRequest{
				Title: fmt.Sprintf("Implement handler (closes #%d)", bugIssue.Number),
				Body:  fmt.Sprintf("Automated E2E PR.\n\nFixes #%d", bugIssue.Number),
				Head:  featureBranch,
				Base:  "main",
			})
			require.NoError(t, err)
			require.NoError(t, rawPR.ValidateOpenAPI(stepCtx, suite.OpenAPI))
			assert.Equal(t, "open", createdPR.State)
			assert.False(t, createdPR.Merged)
			assert.Equal(t, featureCommitSHA, createdPR.Head.SHA)
			pr = createdPR

			dbPR, err := suite.DB.GetPullRequestByBaseRepoAndIndex(stepCtx, orgRepo.ID, pr.Number)
			require.NoError(t, err)
			assert.Equal(t, pr.ID, dbPR.ID)
			assert.False(t, dbPR.HasMerged)
			assert.Equal(t, featureBranch, dbPR.HeadBranch)
			assert.Equal(t, "main", dbPR.BaseBranch)

			// Verify PR's backing issue record in `public.issue` has `is_pull = true`.
			backingIssue, err := suite.DB.GetIssueByRepoAndIndex(stepCtx, orgRepo.ID, pr.Number)
			require.NoError(t, err)
			assert.Equal(t, dbPR.IssueID, backingIssue.ID)
			assert.True(t, backingIssue.IsPull)
		})

		allurex.Step(ctx, "Enforce separation of duties: PR author cannot self-approve own Pull Request", func(stepCtx context.Context) {
			_, _, selfErr := author.Client.Clone(client.WithNoRetry()).CreatePullReview(stepCtx, org.Name, orgRepo.Name, pr.Number, client.CreatePullReviewRequest{
				Event:    "APPROVED",
				Body:     "Attempting unauthorized self-approval",
				CommitID: featureCommitSHA,
			})
			require.Error(t, selfErr)
			apiErr, ok := client.AsAPIError(selfErr)
			require.True(t, ok)
			assert.Contains(t, []int{http.StatusUnprocessableEntity, http.StatusForbidden}, apiErr.StatusCode)
		})

		allurex.Step(ctx, "Independent reviewer approves and merges Pull Request into main (delete_branch_after_merge=true)", func(stepCtx context.Context) {
			review, rawRev, err := reviewer.Client.CreatePullReview(stepCtx, org.Name, orgRepo.Name, pr.Number, client.CreatePullReviewRequest{
				Event:    "APPROVED",
				Body:     "LGTM — verified contract and implementation.",
				CommitID: featureCommitSHA,
			})
			require.NoError(t, err)
			require.NoError(t, rawRev.ValidateOpenAPI(stepCtx, suite.OpenAPI))
			assert.Equal(t, "APPROVED", review.State)
			assert.Equal(t, reviewer.User.ID, review.User.ID)

			// Silence Allure HTTP attachments inside polling loop to avoid duplicate report artifacts.
			pollCtx := allurex.WithoutHTTPAttachments(stepCtx)
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				curPR, _, getErr := reviewer.Client.GetPullRequest(pollCtx, org.Name, orgRepo.Name, pr.Number)
				if assert.NoError(collect, getErr) {
					assert.True(collect, curPR.Mergeable)
				}
			}, 5*time.Second, 80*time.Millisecond)

			_, mergeErr := reviewer.Client.MergePullRequest(stepCtx, org.Name, orgRepo.Name, pr.Number, client.MergePullRequestRequest{
				Do:                     "merge",
				MergeTitleField:        fmt.Sprintf("Merge PR #%d: add health handler", pr.Number),
				MergeMessageField:      fmt.Sprintf("Fixes #%d", bugIssue.Number),
				DeleteBranchAfterMerge: true,
			})
			require.NoError(t, mergeErr)
		})

		allurex.Step(ctx, "Verify merged file on main, deleted head branch, auto-closed Issue #1, and PostgreSQL integrity", func(stepCtx context.Context) {
			mainFile, rawMainFile, err := author.Client.GetFileContents(stepCtx, org.Name, orgRepo.Name, committedFilePath, "main")
			require.NoError(t, err)
			require.NoError(t, rawMainFile.ValidateOpenAPI(stepCtx, suite.OpenAPI))
			decodedBytes, err := mainFile.DecodedContent()
			require.NoError(t, err)
			assert.Equal(t, expectedSource, decodedBytes)

			mergedPR, _, err := author.Client.GetPullRequest(stepCtx, org.Name, orgRepo.Name, pr.Number)
			require.NoError(t, err)
			assert.True(t, mergedPR.Merged)
			assert.Equal(t, "closed", mergedPR.State)
			require.NotNil(t, mergedPR.MergeCommitSHA)
			require.NotNil(t, mergedPR.MergedBy)
			assert.Equal(t, reviewer.User.ID, mergedPR.MergedBy.ID)

			pollCtx := allurex.WithoutHTTPAttachments(stepCtx)
			noRetryAuthor := author.Client.Clone(client.WithNoRetry())

			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				apiIssue, _, issErr := author.Client.GetIssue(pollCtx, org.Name, orgRepo.Name, bugIssue.Number)
				if assert.NoError(collect, issErr) {
					assert.Equal(collect, "closed", apiIssue.State)
				}

				// Verify feature branch was deleted by `DeleteBranchAfterMerge: true` in both API and PostgreSQL.
				_, _, brAPIErr := noRetryAuthor.GetBranch(pollCtx, org.Name, orgRepo.Name, featureBranch)
				assert.True(collect, client.IsStatus(brAPIErr, http.StatusNotFound))

				dbBr, dbBrErr := suite.DB.GetBranchByRepoAndName(pollCtx, orgRepo.ID, featureBranch)
				assert.True(collect, errors.Is(dbBrErr, pgx.ErrNoRows) || dbBr.IsDeleted)

				dbIssue, dbIssErr := suite.DB.GetIssueByRepoAndIndex(pollCtx, orgRepo.ID, bugIssue.Number)
				if assert.NoError(collect, dbIssErr) {
					assert.True(collect, dbIssue.IsClosed)
					assert.Positive(collect, dbIssue.ClosedUnix)
				}

				dbPR, dbPRErr := suite.DB.GetPullRequestByBaseRepoAndIndex(pollCtx, orgRepo.ID, pr.Number)
				if assert.NoError(collect, dbPRErr) {
					assert.True(collect, dbPR.HasMerged)
					assert.Equal(collect, *mergedPR.MergeCommitSHA, dbPR.MergedCommitID)
					assert.Equal(collect, reviewer.User.ID, dbPR.MergerID)
					assert.Positive(collect, dbPR.MergedUnix)
				}

				dbRepo, dbRepoErr := suite.DB.GetRepositoryByOwnerAndName(pollCtx, org.Name, orgRepo.Name)
				if assert.NoError(collect, dbRepoErr) {
					assert.Equal(collect, 1, dbRepo.NumIssues)
					assert.Equal(collect, 1, dbRepo.NumClosedIssues)
					assert.Equal(collect, 1, dbRepo.NumPulls)
					assert.Equal(collect, 1, dbRepo.NumClosedPulls)
				}
			}, 6*time.Second, 100*time.Millisecond)

			// Attach one clean final Issue snapshot to Allure after async settlement completes.
			finalIssue, _, err := author.Client.GetIssue(stepCtx, org.Name, orgRepo.Name, bugIssue.Number)
			require.NoError(t, err)
			assert.Equal(t, "closed", finalIssue.State)
		})
	},
		allure.WithEpic("End-to-End Business Workflows"),
		allure.WithFeature("Git Branch -> Commit -> PR Review -> Merge -> Auto-Close Issue + PostgreSQL"),
		allurex.WithLayer(allurex.LayerWorkflow),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}

func TestWorkflow_PATAndPasswordCryptographicStorageInPostgres(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB, "PostgreSQL read-only store must be initialized")

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		isolated := suite.NewIsolatedUser(t, "crypto", "read:repository", "write:issue")

		allurex.Step(ctx, "Verify user password in public.\"user\" is stored as salted hash without plaintext", func(stepCtx context.Context) {
			dbUser, err := suite.DB.GetUserByLogin(stepCtx, isolated.Username)
			require.NoError(t, err)

			assert.Equal(t, isolated.User.ID, dbUser.ID)
			assert.Equal(t, isolated.Email, dbUser.Email)
			assert.True(t, dbUser.IsActive)
			assert.False(t, dbUser.IsAdmin)
			assert.NotEmpty(t, dbUser.PasswdHashAlgo)
			assert.NotEmpty(t, dbUser.PasswdHash)
			assert.NotEmpty(t, dbUser.Salt)
			assert.NotEqual(t, isolated.Password, dbUser.PasswdHash, "plaintext password must never be stored in passwd")
			assert.NotContains(t, dbUser.PasswdHash, isolated.Password)
		})

		allurex.Step(ctx, "Verify PAT in public.access_token stores salted hash and last-8 suffix without plaintext", func(stepCtx context.Context) {
			plainPAT := isolated.Token.SHA1
			require.GreaterOrEqual(t, len(plainPAT), 40)
			expectedLastEight := plainPAT[len(plainPAT)-8:]

			dbTok, err := suite.DB.GetAccessTokenByID(stepCtx, isolated.Token.ID)
			require.NoError(t, err)

			assert.Equal(t, isolated.User.ID, dbTok.UID)
			assert.Equal(t, isolated.Token.Name, dbTok.Name)
			assert.NotEmpty(t, dbTok.TokenHash)
			assert.NotEmpty(t, dbTok.TokenSalt)
			assert.NotEqual(t, plainPAT, dbTok.TokenHash, "plaintext PAT must never be stored in token_hash")
			assert.NotContains(t, dbTok.TokenHash, plainPAT)
			assert.Equal(t, expectedLastEight, dbTok.TokenLastEight)
			assert.Contains(t, dbTok.Scope, "read:repository")
			assert.Contains(t, dbTok.Scope, "write:issue")
		})

		allurex.Step(ctx, "Verify ListAccessTokens omits plaintext sha1, GetUser lookup succeeds, and PAT revocation takes immediate effect in API & PostgreSQL", func(stepCtx context.Context) {
			fetchedUser, _, userErr := suite.AdminClient.GetUser(stepCtx, isolated.Username)
			require.NoError(t, userErr)
			assert.Equal(t, isolated.User.ID, fetchedUser.ID)

			listedTokens, _, listErr := isolated.BasicClient.ListAccessTokens(stepCtx, isolated.Username)
			require.NoError(t, listErr)
			require.Len(t, listedTokens, 1)
			assert.Equal(t, isolated.Token.ID, listedTokens[0].ID)
			assert.Empty(t, listedTokens[0].SHA1, "GET /tokens must never return plaintext sha1 after initial creation")

			_, delErr := isolated.BasicClient.DeleteAccessToken(stepCtx, isolated.Username, strconv.FormatInt(isolated.Token.ID, 10))
			require.NoError(t, delErr)

			_, _, revokedErr := isolated.Client.Clone(client.WithNoRetry()).GetCurrentUser(stepCtx)
			require.Error(t, revokedErr)
			assert.True(t, client.IsStatus(revokedErr, http.StatusUnauthorized), "revoked PAT must immediately return 401 Unauthorized")

			_, dbErr := suite.DB.GetAccessTokenByID(stepCtx, isolated.Token.ID)
			require.Error(t, dbErr)
			assert.ErrorIs(t, dbErr, pgx.ErrNoRows, "revoked PAT row must be deleted from public.access_token")
		})
	},
		allure.WithEpic("Security & Persistence Verification"),
		allure.WithFeature("Cryptographic Storage of Credentials & PATs in PostgreSQL"),
		allurex.WithLayer(allurex.LayerWorkflow),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}
