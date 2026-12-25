package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/qa-go-gitea/internal/allurex"
	"github.com/SufferHuj/qa-go-gitea/internal/client"
	"github.com/SufferHuj/qa-go-gitea/internal/testdata"
)

func TestAPI_RepositoryBranchIssueLabelLifecycle(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "crud")

		var repo client.Repository
		allurex.Step(ctx, "Create auto-initialized repository and update its description", func(stepCtx context.Context) {
			created, _, err := owner.Client.CreateUserRepo(stepCtx, testdata.NewRepoRequest("lifecycle", true, true))
			require.NoError(t, err)
			assert.False(t, created.Empty)
			assert.Equal(t, "main", created.DefaultBranch)

			newDesc := "Updated description via PATCH"
			updated, _, err := owner.Client.UpdateRepo(stepCtx, owner.Username, created.Name, client.UpdateRepoRequest{
				Description: &newDesc,
			})
			require.NoError(t, err)
			assert.Equal(t, newDesc, updated.Description)
			repo = updated
		})

		allurex.Step(ctx, "Create feature branch from main and verify commit SHA inheritance", func(stepCtx context.Context) {
			mainBranch, _, err := owner.Client.GetBranch(stepCtx, owner.Username, repo.Name, "main")
			require.NoError(t, err)

			branchName := testdata.UniqueBranchName("api")
			featBranch, _, err := owner.Client.CreateBranch(stepCtx, owner.Username, repo.Name, client.CreateBranchRequest{
				NewBranchName: branchName,
				OldRefName:    "main",
			})
			require.NoError(t, err)
			assert.Equal(t, branchName, featBranch.Name)
			assert.Equal(t, mainBranch.Commit.ID, featBranch.Commit.ID)
		})

		var (
			labelBug  client.Label
			labelPrio client.Label
			issue     client.Issue
		)
		allurex.Step(ctx, "Create labels, open issue, attach labels, comment, and close issue", func(stepCtx context.Context) {
			l1, _, err := owner.Client.CreateLabel(stepCtx, owner.Username, repo.Name, testdata.NewLabelRequest("bug"))
			require.NoError(t, err)
			labelBug = l1

			l2, _, err := owner.Client.CreateLabel(stepCtx, owner.Username, repo.Name, testdata.NewLabelRequest("p1"))
			require.NoError(t, err)
			labelPrio = l2

			createdIssue, _, err := owner.Client.CreateIssue(stepCtx, owner.Username, repo.Name, testdata.NewIssueRequest("bug"))
			require.NoError(t, err)
			assert.Equal(t, int64(1), createdIssue.Number)
			assert.Equal(t, "open", createdIssue.State)

			attached, _, err := owner.Client.AttachIssueLabels(stepCtx, owner.Username, repo.Name, createdIssue.Number, []int64{labelBug.ID, labelPrio.ID})
			require.NoError(t, err)
			assert.Len(t, attached, 2)

			comment, _, err := owner.Client.CreateIssueComment(stepCtx, owner.Username, repo.Name, createdIssue.Number, "Reproduced and triaged.")
			require.NoError(t, err)
			assert.Equal(t, "Reproduced and triaged.", comment.Body)

			closedState := "closed"
			closedIssue, _, err := owner.Client.UpdateIssue(stepCtx, owner.Username, repo.Name, createdIssue.Number, client.UpdateIssueRequest{
				State: &closedState,
			})
			require.NoError(t, err)
			assert.Equal(t, "closed", closedIssue.State)
			issue = closedIssue

			closedList, _, err := owner.Client.ListIssues(stepCtx, owner.Username, repo.Name, url.Values{"state": {"closed"}})
			require.NoError(t, err)
			require.Len(t, closedList, 1)
			assert.Equal(t, issue.ID, closedList[0].ID)
			assert.Equal(t, 1, closedList[0].Comments)
		})

		allurex.Step(ctx, "Delete repository and confirm 404 Not Found on subsequent GET", func(stepCtx context.Context) {
			_, err := owner.Client.DeleteRepo(stepCtx, owner.Username, repo.Name)
			require.NoError(t, err)

			_, raw, getErr := owner.Client.Clone(client.WithNoRetry()).GetRepo(stepCtx, owner.Username, repo.Name)
			require.Error(t, getErr)
			require.NotNil(t, raw)
			assert.Equal(t, http.StatusNotFound, raw.StatusCode)
		})
	},
		allure.WithEpic("Core REST API"),
		allure.WithFeature("Repositories, Branches, Issues & Labels CRUD"),
		allurex.WithLayer(allurex.LayerAPI),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}

func TestAPI_NegativeValidationAndConflicts(t *testing.T) {
	t.Parallel()

	owner := suite.NewIsolatedUser(t, "neg")
	repo := suite.NewIsolatedRepo(t, owner, "neg", true, true)

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	existingBranch := testdata.UniqueBranchName("existing")
	_, _, err := owner.Client.CreateBranch(setupCtx, owner.Username, repo.Name, client.CreateBranchRequest{
		NewBranchName: existingBranch,
		OldRefName:    "main",
	})
	require.NoError(t, err)

	noRetryClient := owner.Client.Clone(client.WithNoRetry())

	cases := []struct {
		name           string
		method         string
		path           string
		body           any
		expectedStatus []int
	}{
		{
			name:   "malformed JSON payload returns 400 or 422",
			method: http.MethodPost,
			path:   "/api/v1/user/repos",
			body:   `{"name": "broken-json"`,
			expectedStatus: []int{
				http.StatusBadRequest,
				http.StatusUnprocessableEntity,
			},
		},
		{
			name:   "duplicate repository name under same owner returns 409 Conflict",
			method: http.MethodPost,
			path:   "/api/v1/user/repos",
			body: client.CreateRepoRequest{
				Name: repo.Name,
			},
			expectedStatus: []int{http.StatusConflict},
		},
		{
			name:   "duplicate branch name returns 409 Conflict",
			method: http.MethodPost,
			path:   fmt.Sprintf("/api/v1/repos/%s/%s/branches", owner.Username, repo.Name),
			body: client.CreateBranchRequest{
				NewBranchName: existingBranch,
				OldRefName:    "main",
			},
			expectedStatus: []int{http.StatusConflict},
		},
		{
			name:           "fetching non-existent Git branch returns 404 Not Found",
			method:         http.MethodGet,
			path:           fmt.Sprintf("/api/v1/repos/%s/%s/branches/non-existent-branch-xyz", owner.Username, repo.Name),
			expectedStatus: []int{http.StatusNotFound},
		},
		{
			name:           "fetching non-existent issue index returns 404 Not Found",
			method:         http.MethodGet,
			path:           fmt.Sprintf("/api/v1/repos/%s/%s/issues/99999", owner.Username, repo.Name),
			expectedStatus: []int{http.StatusNotFound},
		},
		{
			name:   "invalid label color string returns 422 Unprocessable Entity",
			method: http.MethodPost,
			path:   fmt.Sprintf("/api/v1/repos/%s/%s/labels", owner.Username, repo.Name),
			body: client.CreateLabelRequest{
				Name:  testdata.UniqueSlug("badcolor"),
				Color: "not-a-hex-color",
			},
			expectedStatus: []int{http.StatusUnprocessableEntity},
		},
		{
			name:   "empty issue title returns 422 Unprocessable Entity",
			method: http.MethodPost,
			path:   fmt.Sprintf("/api/v1/repos/%s/%s/issues", owner.Username, repo.Name),
			body: client.CreateIssueRequest{
				Title: "",
				Body:  "missing required title",
			},
			expectedStatus: []int{http.StatusUnprocessableEntity},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			allure.Wrap(t, func(a *allure.Context) {
				ctx := allurex.NewContext(t, a)
				allurex.Step(ctx, tc.name, func(stepCtx context.Context) {
					raw, doErr := noRetryClient.DoRaw(stepCtx, tc.method, tc.path, nil, tc.body)
					require.NoError(t, doErr)
					assert.Contains(t, tc.expectedStatus, raw.StatusCode, "body: %s", string(raw.Body))
				})
			},
				allure.WithEpic("Core REST API"),
				allure.WithFeature("Negative Statuses & Input Validation"),
				allurex.WithLayer(allurex.LayerAPI),
				allure.WithSeverity(allurex.SeverityNormal),
			)
		})
	}
}
