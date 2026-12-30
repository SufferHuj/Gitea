package webhooks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/client"
	"github.com/SufferHuj/Gitea/internal/db"
	"github.com/SufferHuj/Gitea/internal/testdata"
	"github.com/SufferHuj/Gitea/internal/webhook"
)

type hookResponseMeta struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

func TestWebhook_AsyncDeliveryAndHMACVerification(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)
	require.NotNil(t, suite.Webhooks)

	t.Run("issues event delivers valid HMAC-SHA256 payload and persists hook_task 200", func(t *testing.T) {
		t.Parallel()

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			owner := suite.NewIsolatedUser(t, "wh-iss")
			repo := suite.NewIsolatedRepo(t, owner, "wh-iss", true, true)
			secret := "wh-secret-" + testdata.UniqueSlug("iss")
			sub := suite.SubscribeWebhook(t, secret)

			var hook client.Hook
			allurex.Step(ctx, "Register repository webhook for 'issues' events", func(stepCtx context.Context) {
				created, _, err := owner.Client.CreateRepoHook(stepCtx, owner.Username, repo.Name, client.CreateHookRequest{
					Type:   "gitea",
					Active: true,
					Events: []string{"issues"},
					Config: map[string]string{
						"url":          sub.CallbackURL(),
						"content_type": "json",
						"secret":       secret,
					},
				})
				require.NoError(t, err)
				hook = created
			})

			var createdIssue client.Issue
			allurex.Step(ctx, "Create Issue #1 to trigger asynchronous webhook", func(stepCtx context.Context) {
				iss, _, err := owner.Client.CreateIssue(stepCtx, owner.Username, repo.Name, testdata.NewIssueRequest("hook"))
				require.NoError(t, err)
				createdIssue = iss
			})

			var delivery webhook.Delivery
			allurex.Step(ctx, "Await async delivery via channel and verify HMAC-SHA256 + JSON payload", func(stepCtx context.Context) {
				d, err := sub.WaitNext(stepCtx, suite.Config.WebhookDeliveryTimeout)
				require.NoError(t, err)
				require.NoError(t, sub.VerifyHMAC(d))

				assert.Equal(t, "issues", d.Event)
				assert.NotEmpty(t, d.DeliveryID)
				assert.Zero(t, sub.DroppedCount())
				delivery = d

				var payload struct {
					Action string `json:"action"`
					Issue  struct {
						ID     int64  `json:"id"`
						Number int64  `json:"number"`
						Title  string `json:"title"`
					} `json:"issue"`
					Repository struct {
						ID       int64  `json:"id"`
						FullName string `json:"full_name"`
					} `json:"repository"`
					Sender struct {
						Login string `json:"login"`
					} `json:"sender"`
				}
				require.NoError(t, json.Unmarshal(d.Body, &payload))
				assert.Equal(t, "opened", payload.Action)
				assert.Equal(t, createdIssue.ID, payload.Issue.ID)
				assert.Equal(t, createdIssue.Number, payload.Issue.Number)
				assert.Equal(t, createdIssue.Title, payload.Issue.Title)
				assert.Equal(t, repo.ID, payload.Repository.ID)
				assert.Equal(t, owner.Username, payload.Sender.Login)
			})

			allurex.Step(ctx, "Verify hook_task and webhook.last_status in PostgreSQL", func(stepCtx context.Context) {
				assertWebhookAuditInDB(
					t,
					stepCtx,
					hook.ID,
					delivery.DeliveryID,
					"issues",
					http.StatusOK,
					true,
					db.HookStatusSucceed,
					"",
				)
				assert.Empty(t, sub.Drain())
			})
		},
			allure.WithEpic("Asynchronous Event-Driven Architecture"),
			allure.WithFeature("Webhook Delivery & Cryptographic HMAC-SHA256 Verification"),
			allurex.WithLayer(allurex.LayerWebhook),
			allure.WithSeverity(allurex.SeverityBlocker),
		)
	})

	t.Run("push event delivers commit metadata and valid HMAC-SHA256 signature", func(t *testing.T) {
		t.Parallel()

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			owner := suite.NewIsolatedUser(t, "wh-push")
			repo := suite.NewIsolatedRepo(t, owner, "wh-push", true, true)
			secret := "wh-secret-" + testdata.UniqueSlug("push")
			sub := suite.SubscribeWebhook(t, secret)

			var hook client.Hook
			allurex.Step(ctx, "Register repository webhook for 'push' events", func(stepCtx context.Context) {
				created, _, err := owner.Client.CreateRepoHook(stepCtx, owner.Username, repo.Name, client.CreateHookRequest{
					Type:   "gitea",
					Active: true,
					Events: []string{"push"},
					Config: map[string]string{
						"url":          sub.CallbackURL(),
						"content_type": "json",
						"secret":       secret,
					},
				})
				require.NoError(t, err)
				hook = created
			})

			const filePath = "cmd/app/main.go"
			var fileResp client.FileResponse
			allurex.Step(ctx, "Commit new file on main branch via Contents API to trigger push webhook", func(stepCtx context.Context) {
				createdFile, _, err := owner.Client.CreateFileFromBytes(
					stepCtx,
					owner.Username,
					repo.Name,
					filePath,
					"main",
					"feat: trigger push webhook",
					[]byte("package main\n\nfunc main() {}\n"),
				)
				require.NoError(t, err)
				fileResp = createdFile
			})

			var delivery webhook.Delivery
			allurex.Step(ctx, "Await async push webhook and verify HMAC-SHA256 + committed SHA", func(stepCtx context.Context) {
				d, waitErr := sub.WaitNext(stepCtx, suite.Config.WebhookDeliveryTimeout)
				require.NoError(t, waitErr)
				require.NoError(t, sub.VerifyHMAC(d))
				assert.Equal(t, "push", d.Event)
				assert.NotEmpty(t, d.DeliveryID)
				assert.Zero(t, sub.DroppedCount())
				delivery = d

				var payload struct {
					Ref     string `json:"ref"`
					After   string `json:"after"`
					Commits []struct {
						ID    string   `json:"id"`
						Added []string `json:"added"`
					} `json:"commits"`
				}
				require.NoError(t, json.Unmarshal(d.Body, &payload))
				assert.Equal(t, "refs/heads/main", payload.Ref)
				assert.Equal(t, fileResp.Commit.SHA, payload.After)
				require.NotEmpty(t, payload.Commits)
				assert.Equal(t, fileResp.Commit.SHA, payload.Commits[0].ID)
				assert.Contains(t, payload.Commits[0].Added, filePath)
			})

			allurex.Step(ctx, "Verify push hook_task and webhook.last_status in PostgreSQL", func(stepCtx context.Context) {
				assertWebhookAuditInDB(
					t,
					stepCtx,
					hook.ID,
					delivery.DeliveryID,
					"push",
					http.StatusOK,
					true,
					db.HookStatusSucceed,
					"",
				)
				assert.Empty(t, sub.Drain())
			})
		},
			allure.WithEpic("Asynchronous Event-Driven Architecture"),
			allure.WithFeature("Git Push Webhook Verification"),
			allurex.WithLayer(allurex.LayerWebhook),
			allure.WithSeverity(allurex.SeverityCritical),
		)
	})

	t.Run("pull_request event delivers PR head/base refs and valid HMAC-SHA256 signature", func(t *testing.T) {
		t.Parallel()

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			owner := suite.NewIsolatedUser(t, "wh-pr")
			repo := suite.NewIsolatedRepo(t, owner, "wh-pr", true, true)
			secret := "wh-secret-" + testdata.UniqueSlug("pr")
			sub := suite.SubscribeWebhook(t, secret)

			featBranch := testdata.UniqueBranchName("wh-pr")
			var commitResp client.FileResponse
			allurex.Step(ctx, "Create feature branch, commit change, and await pushUpdate sync in public.branch", func(stepCtx context.Context) {
				_, _, err := owner.Client.CreateBranch(stepCtx, owner.Username, repo.Name, client.CreateBranchRequest{
					NewBranchName: featBranch,
					OldRefName:    "main",
				})
				require.NoError(t, err)

				createdCommit, _, err := owner.Client.CreateFileFromBytes(
					stepCtx,
					owner.Username,
					repo.Name,
					"README_PR.md",
					featBranch,
					"docs: pr webhook test",
					[]byte("# PR Webhook\n"),
				)
				require.NoError(t, err)
				commitResp = createdCommit

				// Wait until Gitea's async `pushUpdate` worker records the new commit SHA in `public.branch`
				// before opening the PR, preventing a delayed `pushUpdate` from emitting a trailing
				// `pull_request` `"action":"synchronized"` event under heavy parallel load.
				pollCtx := allurex.WithoutHTTPAttachments(stepCtx)
				require.EventuallyWithT(t, func(collect *assert.CollectT) {
					brRow, dbErr := suite.DB.GetBranchByRepoAndName(pollCtx, repo.ID, featBranch)
					require.NoError(collect, dbErr)
					assert.Equal(collect, commitResp.Commit.SHA, brRow.CommitID)
				}, 5*time.Second, 50*time.Millisecond)
			})

			var hook client.Hook
			var pr client.PullRequest
			allurex.Step(ctx, "Register 'pull_request' webhook and open Pull Request", func(stepCtx context.Context) {
				createdHook, _, err := owner.Client.CreateRepoHook(stepCtx, owner.Username, repo.Name, client.CreateHookRequest{
					Type:   "gitea",
					Active: true,
					Events: []string{"pull_request"},
					Config: map[string]string{
						"url":          sub.CallbackURL(),
						"content_type": "json",
						"secret":       secret,
					},
				})
				require.NoError(t, err)
				hook = createdHook

				createdPR, _, err := owner.Client.CreatePullRequest(stepCtx, owner.Username, repo.Name, client.CreatePullRequestRequest{
					Title: "Webhook PR event verification",
					Head:  featBranch,
					Base:  "main",
				})
				require.NoError(t, err)
				pr = createdPR
			})

			var delivery webhook.Delivery
			allurex.Step(ctx, "Await async pull_request webhook and verify HMAC-SHA256 + head/base refs", func(stepCtx context.Context) {
				d, waitErr := sub.WaitNext(stepCtx, suite.Config.WebhookDeliveryTimeout)
				require.NoError(t, waitErr)
				require.NoError(t, sub.VerifyHMAC(d))
				assert.Equal(t, "pull_request", d.Event)
				assert.NotEmpty(t, d.DeliveryID)
				assert.Zero(t, sub.DroppedCount())
				delivery = d

				var payload struct {
					Action      string `json:"action"`
					Number      int64  `json:"number"`
					PullRequest struct {
						ID   int64 `json:"id"`
						Head struct {
							Ref string `json:"ref"`
							SHA string `json:"sha"`
						} `json:"head"`
						Base struct {
							Ref string `json:"ref"`
						} `json:"base"`
					} `json:"pull_request"`
				}
				require.NoError(t, json.Unmarshal(d.Body, &payload))
				assert.Equal(t, "opened", payload.Action)
				assert.Equal(t, pr.Number, payload.Number)
				assert.Equal(t, pr.ID, payload.PullRequest.ID)
				assert.Equal(t, featBranch, payload.PullRequest.Head.Ref)
				assert.Equal(t, commitResp.Commit.SHA, payload.PullRequest.Head.SHA)
				assert.Equal(t, "main", payload.PullRequest.Base.Ref)
			})

			allurex.Step(ctx, "Verify pull_request hook_task and webhook.last_status in PostgreSQL", func(stepCtx context.Context) {
				assertWebhookAuditInDB(
					t,
					stepCtx,
					hook.ID,
					delivery.DeliveryID,
					"pull_request",
					http.StatusOK,
					true,
					db.HookStatusSucceed,
					"",
				)
				// Gitea asynchronously initializes `refs/pull/{index}/head`, which may emit a trailing
				// `pull_request_sync` (`"action":"synchronized"`) before teardown; if it already arrived,
				// validate its HMAC-SHA256 signature and PR identity rather than racing against queue timing.
				for _, extra := range sub.Drain() {
					require.NoError(t, sub.VerifyHMAC(extra))
					assert.Equal(t, "pull_request", extra.Event)
					var syncPayload struct {
						Action string `json:"action"`
						Number int64  `json:"number"`
					}
					require.NoError(t, json.Unmarshal(extra.Body, &syncPayload))
					assert.Equal(t, "synchronized", syncPayload.Action)
					assert.Equal(t, pr.Number, syncPayload.Number)
				}
			})
		},
			allure.WithEpic("Asynchronous Event-Driven Architecture"),
			allure.WithFeature("Pull Request Webhook Verification"),
			allurex.WithLayer(allurex.LayerWebhook),
			allure.WithSeverity(allurex.SeverityCritical),
		)
	})

	t.Run("manual TriggerRepoHookTest endpoint dispatches signed push test delivery", func(t *testing.T) {
		t.Parallel()

		allure.Wrap(t, func(a *allure.Context) {
			ctx := allurex.NewContext(t, a)
			owner := suite.NewIsolatedUser(t, "wh-tst")
			repo := suite.NewIsolatedRepo(t, owner, "wh-tst", true, true)
			secret := "wh-secret-" + testdata.UniqueSlug("tst")
			sub := suite.SubscribeWebhook(t, secret)

			var hook client.Hook
			allurex.Step(ctx, "Register repository webhook for test-trigger verification", func(stepCtx context.Context) {
				created, _, err := owner.Client.CreateRepoHook(stepCtx, owner.Username, repo.Name, client.CreateHookRequest{
					Type:   "gitea",
					Active: true,
					Events: []string{"push"},
					Config: map[string]string{
						"url":          sub.CallbackURL(),
						"content_type": "json",
						"secret":       secret,
					},
				})
				require.NoError(t, err)
				hook = created
			})

			allurex.Step(ctx, "Dispatch manual webhook test via POST /hooks/{id}/tests", func(stepCtx context.Context) {
				_, err := owner.Client.TriggerRepoHookTest(stepCtx, owner.Username, repo.Name, hook.ID)
				require.NoError(t, err)
			})

			var delivery webhook.Delivery
			allurex.Step(ctx, "Await async test delivery and verify HMAC-SHA256 + repository metadata", func(stepCtx context.Context) {
				d, waitErr := sub.WaitNext(stepCtx, suite.Config.WebhookDeliveryTimeout)
				require.NoError(t, waitErr)
				require.NoError(t, sub.VerifyHMAC(d))
				assert.Equal(t, "push", d.Event)
				assert.NotEmpty(t, d.DeliveryID)
				assert.Zero(t, sub.DroppedCount())
				delivery = d

				var payload struct {
					Ref        string `json:"ref"`
					Repository struct {
						ID int64 `json:"id"`
					} `json:"repository"`
				}
				require.NoError(t, json.Unmarshal(d.Body, &payload))
				assert.Equal(t, "refs/heads/main", payload.Ref)
				assert.Equal(t, repo.ID, payload.Repository.ID)
			})

			allurex.Step(ctx, "Verify manual test hook_task and webhook.last_status in PostgreSQL", func(stepCtx context.Context) {
				assertWebhookAuditInDB(
					t,
					stepCtx,
					hook.ID,
					delivery.DeliveryID,
					"push",
					http.StatusOK,
					true,
					db.HookStatusSucceed,
					"",
				)
				assert.Empty(t, sub.Drain())
			})
		},
			allure.WithEpic("Asynchronous Event-Driven Architecture"),
			allure.WithFeature("Manual Webhook Test Trigger Endpoint"),
			allurex.WithLayer(allurex.LayerWebhook),
			allure.WithSeverity(allurex.SeverityNormal),
		)
	})
}

func TestWebhook_EventFiltering_SentinelPatternWithoutSleep(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "wh-flt")
		repo := suite.NewIsolatedRepo(t, owner, "wh-flt", true, true)
		secret := "wh-secret-" + testdata.UniqueSlug("flt")
		sub := suite.SubscribeWebhook(t, secret)

		var hook client.Hook
		allurex.Step(ctx, "Subscribe webhook strictly to 'issues' events (excluding 'push')", func(stepCtx context.Context) {
			created, _, err := owner.Client.CreateRepoHook(stepCtx, owner.Username, repo.Name, client.CreateHookRequest{
				Type:   "gitea",
				Active: true,
				Events: []string{"issues"},
				Config: map[string]string{
					"url":          sub.CallbackURL(),
					"content_type": "json",
					"secret":       secret,
				},
			})
			require.NoError(t, err)
			hook = created
		})

		var sentinelIssue client.Issue
		allurex.Step(ctx, "Trigger unsubscribed 'push' event followed immediately by sentinel 'issues' event", func(stepCtx context.Context) {
			_, _, err := owner.Client.CreateFileFromBytes(
				stepCtx,
				owner.Username,
				repo.Name,
				"filtered.txt",
				"main",
				"chore: push event that must be filtered out",
				[]byte("filtered push\n"),
			)
			require.NoError(t, err)

			iss, _, err := owner.Client.CreateIssue(stepCtx, owner.Username, repo.Name, testdata.NewIssueRequest("sentinel"))
			require.NoError(t, err)
			sentinelIssue = iss
		})

		allurex.Step(ctx, "Verify channel and PostgreSQL hook_task contain ONLY the sentinel 'issues' event (zero time.Sleep)", func(stepCtx context.Context) {
			d, err := sub.WaitNext(stepCtx, suite.Config.WebhookDeliveryTimeout)
			require.NoError(t, err)
			require.NoError(t, sub.VerifyHMAC(d))
			assert.Equal(t, "issues", d.Event, "first delivered event must be the sentinel 'issues' event, never 'push'")
			assert.Zero(t, sub.DroppedCount())

			var payload struct {
				Issue struct {
					ID int64 `json:"id"`
				} `json:"issue"`
			}
			require.NoError(t, json.Unmarshal(d.Body, &payload))
			assert.Equal(t, sentinelIssue.ID, payload.Issue.ID)

			pollCtx := allurex.WithoutHTTPAttachments(stepCtx)
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				tasks, dbErr := suite.DB.ListHookTasksByHookID(pollCtx, hook.ID)
				require.NoError(collect, dbErr)
				if !assert.Len(collect, tasks, 1, "expected exactly 1 hook_task row for hook_id=%d", hook.ID) {
					return
				}
				assert.Equal(collect, d.DeliveryID, tasks[0].UUID)
				assert.Equal(collect, "issues", tasks[0].EventType)
				assert.True(collect, tasks[0].IsDelivered)
				assert.True(collect, tasks[0].IsSucceed)

				whRow, whErr := suite.DB.GetWebhookByID(pollCtx, hook.ID)
				require.NoError(collect, whErr)
				assert.Equal(collect, db.HookStatusSucceed, whRow.LastStatus)
			}, 5*time.Second, 80*time.Millisecond)

			assert.Empty(t, sub.Drain(), "no unexpected trailing deliveries may exist in subscription channel")
		})
	},
		allure.WithEpic("Asynchronous Event-Driven Architecture"),
		allure.WithFeature("Deterministic Event Filtering (Sentinel Pattern)"),
		allurex.WithLayer(allurex.LayerWebhook),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}

func TestWebhook_NegativeDelivery_ReceiverReturns500_RecordedInHookTask(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "wh-neg")
		repo := suite.NewIsolatedRepo(t, owner, "wh-neg", true, true)
		secret := "wh-secret-" + testdata.UniqueSlug("neg")

		sub := suite.SubscribeWebhook(
			t,
			secret,
			webhook.WithResponseStatus(http.StatusInternalServerError, `{"error":"simulated downstream 500"}`),
		)

		var hook client.Hook
		allurex.Step(ctx, "Register repository webhook pointing to failing 500 receiver", func(stepCtx context.Context) {
			created, _, err := owner.Client.CreateRepoHook(stepCtx, owner.Username, repo.Name, client.CreateHookRequest{
				Type:   "gitea",
				Active: true,
				Events: []string{"issues"},
				Config: map[string]string{
					"url":          sub.CallbackURL(),
					"content_type": "json",
					"secret":       secret,
				},
			})
			require.NoError(t, err)
			hook = created
		})

		var delivery webhook.Delivery
		allurex.Step(ctx, "Trigger issue event and verify signed attempt reaches failing 500 receiver", func(stepCtx context.Context) {
			_, _, issErr := owner.Client.CreateIssue(stepCtx, owner.Username, repo.Name, testdata.NewIssueRequest("fail500"))
			require.NoError(t, issErr)

			d, waitErr := sub.WaitNext(stepCtx, suite.Config.WebhookDeliveryTimeout)
			require.NoError(t, waitErr)
			require.NoError(t, sub.VerifyHMAC(d))
			assert.Equal(t, "issues", d.Event)
			assert.Equal(t, http.StatusInternalServerError, d.ResponseStatus)
			assert.Zero(t, sub.DroppedCount())
			delivery = d
		})

		allurex.Step(ctx, "Verify failed hook_task (status 500) and webhook.last_status=Fail in PostgreSQL", func(stepCtx context.Context) {
			assertWebhookAuditInDB(
				t,
				stepCtx,
				hook.ID,
				delivery.DeliveryID,
				"issues",
				http.StatusInternalServerError,
				false,
				db.HookStatusFail,
				"simulated downstream 500",
			)
			assert.Empty(t, sub.Drain())
		})
	},
		allure.WithEpic("Asynchronous Event-Driven Architecture"),
		allure.WithFeature("Webhook Failure Handling & PostgreSQL Delivery Audit"),
		allurex.WithLayer(allurex.LayerWebhook),
		allure.WithSeverity(allurex.SeverityNormal),
	)
}

func assertWebhookAuditInDB(
	t *testing.T,
	stepCtx context.Context,
	hookID int64,
	deliveryUUID string,
	expectedEvent string,
	expectedHTTPStatus int,
	expectedSucceed bool,
	expectedHookLastStatus int,
	expectedBodySubstr string,
) {
	t.Helper()
	pollCtx := allurex.WithoutHTTPAttachments(stepCtx)

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		task, found := findHookTaskByUUID(pollCtx, collect, hookID, deliveryUUID)
		if !found {
			return
		}
		assert.Equal(collect, expectedEvent, task.EventType)
		assert.True(collect, task.IsDelivered, "attempt must be marked delivered")
		assert.Equal(collect, expectedSucceed, task.IsSucceed)

		var meta hookResponseMeta
		if assert.NoError(collect, json.Unmarshal([]byte(task.ResponseContent), &meta)) {
			assert.Equal(collect, expectedHTTPStatus, meta.Status)
			if expectedBodySubstr != "" {
				assert.Contains(collect, meta.Body, expectedBodySubstr)
			}
		}

		whRow, whErr := suite.DB.GetWebhookByID(pollCtx, hookID)
		require.NoError(collect, whErr)
		assert.True(collect, whRow.IsActive)
		assert.Equal(collect, expectedHookLastStatus, whRow.LastStatus)
	}, 5*time.Second, 80*time.Millisecond)
}

func findHookTaskByUUID(ctx context.Context, collect *assert.CollectT, hookID int64, deliveryUUID string) (db.HookTaskRow, bool) {
	tasks, err := suite.DB.ListHookTasksByHookID(ctx, hookID)
	require.NoError(collect, err)
	for _, task := range tasks {
		if task.UUID == deliveryUUID && task.IsDelivered {
			return task, true
		}
	}
	assert.Fail(collect, "hook_task not yet marked delivered", "hook_id=%d uuid=%s", hookID, deliveryUUID)
	return db.HookTaskRow{}, false
}
