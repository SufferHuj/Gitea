package api_test

import (
	"context"
	"testing"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/client"
	"github.com/SufferHuj/Gitea/internal/factory"
)

func TestAPI_LiveOpenAPIContractCompliance(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.OpenAPI, "live OpenAPI specification must be loaded by TestMain")

	owner := suite.NewIsolatedUser(t, "oas")
	repo := suite.NewIsolatedRepo(t, owner, "oas", true, true)

	orgReq := factory.NewOrgRequest("oas", "private")

	cases := []struct {
		name string
		call func(ctx context.Context) ([]*client.RawResponse, error)
	}{
		{
			name: "GET /api/v1/version",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				_, raw, err := owner.Client.GetVersion(ctx)
				return []*client.RawResponse{raw}, err
			},
		},
		{
			name: "GET /api/v1/user",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				_, raw, err := owner.Client.GetCurrentUser(ctx)
				return []*client.RawResponse{raw}, err
			},
		},
		{
			name: "POST /api/v1/orgs and GET /api/v1/orgs/{org}",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				createdOrg, createRaw, err := owner.Client.CreateOrg(ctx, orgReq)
				suite.RegisterOrgCleanup(ctx, t, orgReq.Username, createRaw)
				if err != nil {
					return nil, err
				}
				_, getRaw, getErr := owner.Client.GetOrg(ctx, createdOrg.Name)
				return []*client.RawResponse{createRaw, getRaw}, getErr
			},
		},
		{
			name: "POST /api/v1/user/repos and GET /api/v1/repos/{owner}/{repo}",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				created, createRaw, err := owner.Client.CreateUserRepo(ctx, factory.NewRepoRequest("contract", true, true))
				if err != nil {
					return nil, err
				}
				_, getRaw, getErr := owner.Client.GetRepo(ctx, owner.Username, created.Name)
				return []*client.RawResponse{createRaw, getRaw}, getErr
			},
		},
		{
			name: "POST and GET /api/v1/repos/{owner}/{repo}/branches",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				brName := factory.UniqueBranchName("oas")
				_, createRaw, err := owner.Client.CreateBranch(ctx, owner.Username, repo.Name, client.CreateBranchRequest{
					NewBranchName: brName,
					OldRefName:    "main",
				})
				if err != nil {
					return nil, err
				}
				_, getRaw, getErr := owner.Client.GetBranch(ctx, owner.Username, repo.Name, brName)
				return []*client.RawResponse{createRaw, getRaw}, getErr
			},
		},
		{
			name: "POST and GET /api/v1/repos/{owner}/{repo}/labels",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				_, createRaw, err := owner.Client.CreateLabel(ctx, owner.Username, repo.Name, factory.NewLabelRequest("oas"))
				if err != nil {
					return nil, err
				}
				_, listRaw, listErr := owner.Client.ListRepoLabels(ctx, owner.Username, repo.Name)
				return []*client.RawResponse{createRaw, listRaw}, listErr
			},
		},
		{
			name: "POST and GET /api/v1/repos/{owner}/{repo}/issues",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				iss, createRaw, err := owner.Client.CreateIssue(ctx, owner.Username, repo.Name, factory.NewIssueRequest("oas"))
				if err != nil {
					return nil, err
				}
				_, getRaw, getErr := owner.Client.GetIssue(ctx, owner.Username, repo.Name, iss.Number)
				return []*client.RawResponse{createRaw, getRaw}, getErr
			},
		},
		{
			name: "POST and GET /api/v1/repos/{owner}/{repo}/hooks",
			call: func(ctx context.Context) ([]*client.RawResponse, error) {
				hk, createRaw, err := owner.Client.CreateRepoHook(ctx, owner.Username, repo.Name, client.CreateHookRequest{
					Type:   "gitea",
					Active: true,
					Events: []string{"issues", "push"},
					Config: map[string]string{
						"url":          "http://host.docker.internal:65501/hooks/oas",
						"content_type": "json",
						"secret":       "oas-hook-secret",
					},
				})
				if err != nil {
					return nil, err
				}
				_, getRaw, getErr := owner.Client.GetRepoHook(ctx, owner.Username, repo.Name, hk.ID)
				if getErr != nil {
					return nil, getErr
				}
				_, listRaw, listErr := owner.Client.ListRepoHooks(ctx, owner.Username, repo.Name)
				if listErr != nil {
					return nil, listErr
				}
				delRaw, delErr := owner.Client.DeleteRepoHook(ctx, owner.Username, repo.Name, hk.ID)
				return []*client.RawResponse{createRaw, getRaw, listRaw, delRaw}, delErr
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			allure.Wrap(t, func(a *allure.Context) {
				ctx := allurex.NewContext(t, a)
				allurex.Step(ctx, "Validate live responses against OpenAPI 3 schema: "+tc.name, func(stepCtx context.Context) {
					exchanges, err := tc.call(stepCtx)
					require.NoError(t, err)
					require.NotEmpty(t, exchanges)

					for _, raw := range exchanges {
						require.NotNil(t, raw)
						require.NoError(t, raw.ValidateOpenAPI(stepCtx, suite.OpenAPI))
					}
				})
			},
				allure.WithEpic("Contract Testing"),
				allure.WithFeature("Live Swagger / OpenAPI Schema Compliance"),
				allurex.WithLayer(allurex.LayerAPI),
				allure.WithSeverity(allurex.SeverityCritical),
			)
		})
	}
}
