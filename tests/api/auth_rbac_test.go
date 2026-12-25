package api_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/qa-go-gitea/internal/allurex"
	"github.com/SufferHuj/qa-go-gitea/internal/client"
	"github.com/SufferHuj/qa-go-gitea/internal/testdata"
)

func TestAPI_AuthenticationBoundaries(t *testing.T) {
	t.Parallel()

	user := suite.NewIsolatedUser(t, "auth")

	cases := []struct {
		name           string
		buildClient    func() *client.Client
		method         string
		path           string
		body           any
		expectedStatus []int
	}{
		{
			name: "anonymous GET /api/v1/user is rejected with 401",
			buildClient: func() *client.Client {
				return suite.AnonClient.Clone(client.WithNoRetry())
			},
			method:         http.MethodGet,
			path:           "/api/v1/user",
			expectedStatus: []int{http.StatusUnauthorized},
		},
		{
			name: "forged PAT token is rejected with 401",
			buildClient: func() *client.Client {
				return suite.AnonClient.Clone(
					client.WithToken("deadbeef00000000000000000000000000000000"),
					client.WithNoRetry(),
				)
			},
			method:         http.MethodGet,
			path:           "/api/v1/user",
			expectedStatus: []int{http.StatusUnauthorized},
		},
		{
			name: "wrong Basic Auth password is rejected with 401",
			buildClient: func() *client.Client {
				return suite.AnonClient.Clone(
					client.WithBasicAuth(user.Username, "WrongPassword!999"),
					client.WithNoRetry(),
				)
			},
			method:         http.MethodGet,
			path:           "/api/v1/user",
			expectedStatus: []int{http.StatusUnauthorized},
		},
		{
			name: "minting a new PAT using an existing PAT instead of Basic Auth is forbidden",
			buildClient: func() *client.Client {
				return user.Client.Clone(client.WithNoRetry())
			},
			method:         http.MethodPost,
			path:           fmt.Sprintf("/api/v1/users/%s/tokens", user.Username),
			body:           client.CreateTokenRequest{Name: testdata.UniqueSlug("escalation"), Scopes: []string{"all"}},
			expectedStatus: []int{http.StatusUnauthorized, http.StatusForbidden},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			allure.Wrap(t, func(a *allure.Context) {
				ctx := allurex.NewContext(t, a)
				c := tc.buildClient()

				allurex.Step(ctx, tc.name, func(stepCtx context.Context) {
					raw, err := c.DoRaw(stepCtx, tc.method, tc.path, nil, tc.body)
					require.NoError(t, err)
					assert.Contains(t, tc.expectedStatus, raw.StatusCode)
				})
			},
				allure.WithEpic("Security & Access Control"),
				allure.WithFeature("Authentication Boundaries"),
				allurex.WithLayer(allurex.LayerAPI),
				allure.WithSeverity(allurex.SeverityBlocker),
			)
		})
	}
}

func TestAPI_FineGrainedPATScopes(t *testing.T) {
	t.Parallel()

	owner := suite.NewIsolatedUser(t, "scopes")
	privRepo := suite.NewIsolatedRepo(t, owner, "scoped", true, true)
	// Dedicated target for negative DELETE test so a hypothetical permission regression cannot break sibling subtests.
	deleteTargetRepo := suite.NewIsolatedRepo(t, owner, "delguard", true, false)

	mintScopedClient := func(t *testing.T, scopes ...string) *client.Client {
		t.Helper()
		setupCtx := allurex.WithoutHTTPAttachments(t.Context())
		tok, _, err := owner.BasicClient.CreateAccessToken(setupCtx, owner.Username, client.CreateTokenRequest{
			Name:   testdata.UniqueSlug("scoped"),
			Scopes: scopes,
		})
		require.NoError(t, err)
		return suite.AnonClient.Clone(client.WithToken(tok.SHA1), client.WithNoRetry())
	}

	repoReadOnlyClient := mintScopedClient(t, "read:repository")
	issueWriterClient := mintScopedClient(t, "read:repository", "write:issue")
	userReadOnlyClient := mintScopedClient(t, "read:user")

	cases := []struct {
		name             string
		apiClient        *client.Client
		expectSuccess    bool
		expectedStatuses []int
		action           func(ctx context.Context, c *client.Client) (*client.RawResponse, error)
	}{
		{
			name:             "read:repository PAT can GET owner private repository (200)",
			apiClient:        repoReadOnlyClient,
			expectSuccess:    true,
			expectedStatuses: []int{http.StatusOK},
			action: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, err := c.GetRepo(ctx, owner.Username, privRepo.Name)
				return raw, err
			},
		},
		{
			name:             "read:repository PAT cannot POST new repository (403)",
			apiClient:        repoReadOnlyClient,
			expectSuccess:    false,
			expectedStatuses: []int{http.StatusForbidden},
			action: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, err := c.CreateUserRepo(ctx, testdata.NewRepoRequest("denied", true, false))
				return raw, err
			},
		},
		{
			name:             "read:repository PAT cannot POST issue without write:issue scope (403)",
			apiClient:        repoReadOnlyClient,
			expectSuccess:    false,
			expectedStatuses: []int{http.StatusForbidden},
			action: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, err := c.CreateIssue(ctx, owner.Username, privRepo.Name, testdata.NewIssueRequest("denied"))
				return raw, err
			},
		},
		{
			name:             "read:repository + write:issue PAT can POST issue (201)",
			apiClient:        issueWriterClient,
			expectSuccess:    true,
			expectedStatuses: []int{http.StatusCreated},
			action: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, err := c.CreateIssue(ctx, owner.Username, privRepo.Name, testdata.NewIssueRequest("allowed"))
				return raw, err
			},
		},
		{
			name:             "read:repository + write:issue PAT cannot DELETE repository (403)",
			apiClient:        issueWriterClient,
			expectSuccess:    false,
			expectedStatuses: []int{http.StatusForbidden},
			action: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				return c.DeleteRepo(ctx, owner.Username, deleteTargetRepo.Name)
			},
		},
		{
			name:             "read:user PAT can GET /user (200) but cannot read private repository (403/404)",
			apiClient:        userReadOnlyClient,
			expectSuccess:    false,
			expectedStatuses: []int{http.StatusForbidden, http.StatusNotFound},
			action: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				me, userRaw, err := c.GetCurrentUser(ctx)
				if err != nil {
					return userRaw, fmt.Errorf("expected GET /user 200 with read:user scope: %w", err)
				}
				if me.Login != owner.Username {
					return userRaw, fmt.Errorf("unexpected current user login %q", me.Login)
				}
				_, repoRaw, repoErr := c.GetRepo(ctx, owner.Username, privRepo.Name)
				return repoRaw, repoErr
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			allure.Wrap(t, func(a *allure.Context) {
				ctx := allurex.NewContext(t, a)
				allurex.Step(ctx, tc.name, func(stepCtx context.Context) {
					raw, err := tc.action(stepCtx, tc.apiClient)
					require.NotNil(t, raw)

					if tc.expectSuccess {
						// Enforces both 2xx HTTP status AND zero DTO validator/v10 violations.
						require.NoError(t, err)
						assert.Contains(t, tc.expectedStatuses, raw.StatusCode)
						return
					}

					require.Error(t, err)
					apiErr, ok := client.AsAPIError(err)
					require.True(t, ok, "expected *client.APIError, got %T: %v", err, err)
					assert.Contains(t, tc.expectedStatuses, apiErr.StatusCode)
				})
			},
				allure.WithEpic("Security & Access Control"),
				allure.WithFeature("Fine-Grained PAT Scopes"),
				allurex.WithLayer(allurex.LayerAPI),
				allure.WithSeverity(allurex.SeverityCritical),
			)
		})
	}
}

func TestAPI_RBACCollaboratorAndOrgTeamMatrix(t *testing.T) {
	t.Parallel()

	owner := suite.NewIsolatedUser(t, "owner")
	readCollab := suite.NewIsolatedUser(t, "reader")
	writeCollab := suite.NewIsolatedUser(t, "writer")
	teamMember := suite.NewIsolatedUser(t, "teammate")

	privRepo := suite.NewIsolatedRepo(t, owner, "rbac", true, true)
	delGuardRepo := suite.NewIsolatedRepo(t, owner, "rbacdel", true, false)

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	_, err := owner.Client.AddCollaborator(setupCtx, owner.Username, privRepo.Name, readCollab.Username, "read")
	require.NoError(t, err)
	_, err = owner.Client.AddCollaborator(setupCtx, owner.Username, privRepo.Name, writeCollab.Username, "write")
	require.NoError(t, err)
	_, err = owner.Client.AddCollaborator(setupCtx, owner.Username, delGuardRepo.Name, writeCollab.Username, "write")
	require.NoError(t, err)

	cases := []struct {
		name           string
		actor          *client.Client
		expectSuccess  bool
		expectedStatus int
		operation      func(ctx context.Context, c *client.Client) (*client.RawResponse, error)
	}{
		{
			name:           "read collaborator can view private repository (200)",
			actor:          readCollab.Client.Clone(client.WithNoRetry()),
			expectSuccess:  true,
			expectedStatus: http.StatusOK,
			operation: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, opErr := c.GetRepo(ctx, owner.Username, privRepo.Name)
				return raw, opErr
			},
		},
		{
			name:           "read collaborator cannot create Git branch (403)",
			actor:          readCollab.Client.Clone(client.WithNoRetry()),
			expectSuccess:  false,
			expectedStatus: http.StatusForbidden,
			operation: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, opErr := c.CreateBranch(ctx, owner.Username, privRepo.Name, client.CreateBranchRequest{
					NewBranchName: testdata.UniqueBranchName("denied"),
					OldRefName:    "main",
				})
				return raw, opErr
			},
		},
		{
			name:           "write collaborator can create Git branch (201)",
			actor:          writeCollab.Client.Clone(client.WithNoRetry()),
			expectSuccess:  true,
			expectedStatus: http.StatusCreated,
			operation: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, opErr := c.CreateBranch(ctx, owner.Username, privRepo.Name, client.CreateBranchRequest{
					NewBranchName: testdata.UniqueBranchName("allowed"),
					OldRefName:    "main",
				})
				return raw, opErr
			},
		},
		{
			name:           "write collaborator cannot PATCH repository settings (403)",
			actor:          writeCollab.Client.Clone(client.WithNoRetry()),
			expectSuccess:  false,
			expectedStatus: http.StatusForbidden,
			operation: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, opErr := c.UpdateRepo(ctx, owner.Username, privRepo.Name, client.UpdateRepoRequest{
					Description: testdata.Ptr("unauthorized settings mutation"),
				})
				return raw, opErr
			},
		},
		{
			name:           "write collaborator cannot DELETE repository (403)",
			actor:          writeCollab.Client.Clone(client.WithNoRetry()),
			expectSuccess:  false,
			expectedStatus: http.StatusForbidden,
			operation: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				return c.DeleteRepo(ctx, owner.Username, delGuardRepo.Name)
			},
		},
		{
			name:           "global Admin can inspect private user repository (200)",
			actor:          suite.AdminClient,
			expectSuccess:  true,
			expectedStatus: http.StatusOK,
			operation: func(ctx context.Context, c *client.Client) (*client.RawResponse, error) {
				_, raw, opErr := c.GetRepo(ctx, owner.Username, privRepo.Name)
				return raw, opErr
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			allure.Wrap(t, func(a *allure.Context) {
				ctx := allurex.NewContext(t, a)
				allurex.Step(ctx, tc.name, func(stepCtx context.Context) {
					raw, opErr := tc.operation(stepCtx, tc.actor)
					require.NotNil(t, raw)

					if tc.expectSuccess {
						require.NoError(t, opErr)
						assert.Equal(t, tc.expectedStatus, raw.StatusCode)
						return
					}

					require.Error(t, opErr)
					assert.True(t, client.IsStatus(opErr, tc.expectedStatus), "expected status %d, got err: %v", tc.expectedStatus, opErr)
				})
			},
				allure.WithEpic("Security & Access Control"),
				allure.WithFeature("RBAC Collaborator Matrix"),
				allurex.WithLayer(allurex.LayerAPI),
				allure.WithSeverity(allurex.SeverityCritical),
			)
		})
	}

	t.Run("organization team read membership grants read access but blocks repo deletion", func(t *testing.T) {
		t.Parallel()

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			org := suite.NewIsolatedOrg(t, owner, "teamrbac", "private")

			var orgRepo client.Repository
			allurex.Step(ctx, "Owner creates private org repository; non-member gets 404", func(stepCtx context.Context) {
				created, _, createErr := owner.Client.CreateOrgRepo(stepCtx, org.Name, testdata.NewRepoRequest("orgpriv", true, true))
				require.NoError(t, createErr)
				orgRepo = created

				_, _, preErr := teamMember.Client.Clone(client.WithNoRetry()).GetRepo(stepCtx, org.Name, orgRepo.Name)
				require.Error(t, preErr)
				assert.True(t, client.IsStatus(preErr, http.StatusNotFound))
			})

			allurex.Step(ctx, "Owner provisions read-only org team, adds member and attaches repo", func(stepCtx context.Context) {
				team, _, teamErr := owner.Client.CreateTeam(stepCtx, org.Name, client.CreateTeamRequest{
					Name:       "qa-readers",
					Permission: "read",
					Units:      []string{"repo.code", "repo.issues"},
				})
				require.NoError(t, teamErr)

				_, addMemErr := owner.Client.AddTeamMember(stepCtx, team.ID, teamMember.Username)
				require.NoError(t, addMemErr)

				_, addRepoErr := owner.Client.AddTeamRepo(stepCtx, team.ID, org.Name, orgRepo.Name)
				require.NoError(t, addRepoErr)
			})

			allurex.Step(ctx, "Team member reads private org repo (200) but cannot delete it (403)", func(stepCtx context.Context) {
				gotRepo, _, getErr := teamMember.Client.GetRepo(stepCtx, org.Name, orgRepo.Name)
				require.NoError(t, getErr)
				assert.Equal(t, orgRepo.ID, gotRepo.ID)

				_, delErr := teamMember.Client.Clone(client.WithNoRetry()).DeleteRepo(stepCtx, org.Name, orgRepo.Name)
				require.Error(t, delErr)
				assert.True(t, client.IsStatus(delErr, http.StatusForbidden))
			})
		},
			allure.WithEpic("Security & Access Control"),
			allure.WithFeature("Organization Team RBAC"),
			allurex.WithLayer(allurex.LayerAPI),
			allure.WithSeverity(allurex.SeverityCritical),
		)
	})
}

func TestAPI_BOLA_PrivateResourceAntiEnumeration(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)

		victim := suite.NewIsolatedUser(t, "victim")
		attacker := suite.NewIsolatedUser(t, "attacker")
		privRepo := suite.NewIsolatedRepo(t, victim, "secret", true, true)

		var (
			secretIssue client.Issue
			secretHook  client.Hook
		)
		allurex.Step(ctx, "Victim creates private issue and webhook inside private repository", func(stepCtx context.Context) {
			iss, _, issErr := victim.Client.CreateIssue(stepCtx, victim.Username, privRepo.Name, testdata.NewIssueRequest("bola"))
			require.NoError(t, issErr)
			secretIssue = iss

			hk, _, hkErr := victim.Client.CreateRepoHook(stepCtx, victim.Username, privRepo.Name, client.CreateHookRequest{
				Type:   "gitea",
				Active: true,
				Events: []string{"issues"},
				Config: map[string]string{
					"url":          "http://host.docker.internal:65500/hooks/noop",
					"content_type": "json",
					"secret":       "bola-webhook-secret",
				},
			})
			require.NoError(t, hkErr)
			secretHook = hk
		})

		attackerClient := attacker.Client.Clone(client.WithNoRetry())

		allurex.Step(ctx, "Outsider direct ID/path access returns 404 Not Found (anti-enumeration)", func(stepCtx context.Context) {
			_, _, repoErr := attackerClient.GetRepo(stepCtx, victim.Username, privRepo.Name)
			require.Error(t, repoErr)
			assert.True(t, client.IsStatus(repoErr, http.StatusNotFound))

			_, _, issErr := attackerClient.GetIssue(stepCtx, victim.Username, privRepo.Name, secretIssue.Number)
			require.Error(t, issErr)
			assert.True(t, client.IsStatus(issErr, http.StatusNotFound))

			_, _, patchErr := attackerClient.UpdateRepo(stepCtx, victim.Username, privRepo.Name, client.UpdateRepoRequest{
				Private: testdata.Ptr(false),
			})
			require.Error(t, patchErr)
			assert.True(t, client.IsStatus(patchErr, http.StatusNotFound))

			_, _, hookErr := attackerClient.GetRepoHook(stepCtx, victim.Username, privRepo.Name, secretHook.ID)
			require.Error(t, hookErr)
			assert.True(t, client.IsStatus(hookErr, http.StatusNotFound))

			_, delErr := attackerClient.DeleteRepo(stepCtx, victim.Username, privRepo.Name)
			require.Error(t, delErr)
			assert.True(t, client.IsStatus(delErr, http.StatusNotFound))
		})

		allurex.Step(ctx, "Verify victim's private repository remains private and intact", func(stepCtx context.Context) {
			checkRepo, _, err := victim.Client.GetRepo(stepCtx, victim.Username, privRepo.Name)
			require.NoError(t, err)
			assert.True(t, checkRepo.Private)

			checkIss, _, err := victim.Client.GetIssue(stepCtx, victim.Username, privRepo.Name, secretIssue.Number)
			require.NoError(t, err)
			assert.Equal(t, secretIssue.Title, checkIss.Title)
		})
	},
		allure.WithEpic("Security & Access Control"),
		allure.WithFeature("OWASP API1 BOLA / IDOR Protection"),
		allurex.WithLayer(allurex.LayerAPI),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}
