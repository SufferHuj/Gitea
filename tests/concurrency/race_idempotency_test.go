package concurrency_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/client"
	"github.com/SufferHuj/Gitea/internal/db"
	"github.com/SufferHuj/Gitea/internal/testdata"
	"github.com/SufferHuj/Gitea/internal/webhook"
)

// raceAttemptResult captures the outcome of a single barrier-synchronized goroutine without
// invoking testify assertions inside worker goroutines (safe under `go test -race` and `testifylint`).
type raceAttemptResult struct {
	Worker     int    `json:"worker"`
	StatusCode int    `json:"status_code"`
	DurationMs int64  `json:"duration_ms"`
	DeliveryMs int64  `json:"delivery_ms,omitempty"`
	EntityID   int64  `json:"entity_id,omitempty"`
	EntityName string `json:"entity_name,omitempty"`
	Error      string `json:"error,omitempty"`
}

type raceSummaryReport struct {
	Scenario           string              `json:"scenario"`
	Workers            int                 `json:"workers"`
	StatusHistogram    map[int]int         `json:"status_histogram"`
	KnownSUTTOCTOU500s int                 `json:"known_sut_toctou_500_count,omitempty"`
	KnownSUTDefectNote string              `json:"known_sut_defect_note,omitempty"`
	PostRaceStatusCode int                 `json:"post_race_convergence_status,omitempty"`
	TotalElapsedMs     int64               `json:"total_elapsed_ms"`
	Attempts           []raceAttemptResult `json:"attempts"`
	DatabaseVerified   bool                `json:"database_verified"`
}

func TestConcurrency_DuplicateRepositoryCreateRace_SingleWinnerAndPostRace409(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		// Clients provisioned by suite inherit harness.WithNoRetry() configured in TestMain.
		owner := suite.NewIsolatedUser(t, "rc-repo")
		targetRepoName := testdata.UniqueRepoName("dup-repo")

		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 10*time.Second)
			defer cancel()
			if _, delErr := suite.AdminClient.DeleteRepo(cleanCtx, owner.Username, targetRepoName); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
				t.Logf("cleanup duplicate-race repo %s/%s: %v", owner.Username, targetRepoName, delErr)
			}
		})

		const workers = 10
		results := make([]raceAttemptResult, workers)
		var totalElapsedMs int64

		allurex.Step(ctx, "Fire 10 barrier-synchronized POST /user/repos requests for identical repository name", func(stepCtx context.Context) {
			totalElapsedMs = runBarrierBurst(t, stepCtx, workers, func(gCtx context.Context, idx int) {
				req := client.CreateRepoRequest{
					Name:        targetRepoName,
					Description: fmt.Sprintf("duplicate repo race worker %d", idx),
					Private:     true,
					AutoInit:    false,
				}
				started := time.Now()
				repo, raw, err := owner.Client.CreateUserRepo(gCtx, req)
				results[idx] = buildAttemptResult(idx, started, repo.ID, repo.Name, raw, err)
			})
		})

		allurex.Step(ctx, "Verify strictly 1 winner (201), PostgreSQL UQE_repository_s integrity (count=1), and post-race 409 convergence", func(stepCtx context.Context) {
			hist := statusHistogram(results)
			winners := hist[http.StatusCreated]
			cleanConflicts := hist[http.StatusConflict] + hist[http.StatusUnprocessableEntity]
			toctou500s := hist[http.StatusInternalServerError]

			report := raceSummaryReport{
				Scenario:           "duplicate-repository-create-race",
				Workers:            workers,
				StatusHistogram:    hist,
				KnownSUTTOCTOU500s: toctou500s,
				TotalElapsedMs:     totalElapsedMs,
				Attempts:           results,
			}
			defer func() {
				attachRaceSummary(stepCtx, report)
			}()

			if toctou500s > 0 {
				report.KnownSUTDefectNote = "Gitea 28.5.0 TOCTOU finding (routers/api/v1/repo/repo.go:257): concurrent losers pass pre-check and hit PostgreSQL UQE_repository_s (SQLSTATE 23505), which Gitea fails to map to 409 Conflict while preserving 100% DB uniqueness"
				t.Logf("%s (histogram=%v)", report.KnownSUTDefectNote, hist)
			}

			var winnerRepoID int64
			for _, r := range results {
				assert.Empty(t, transportErrorOnly(r), "worker %d encountered unexpected transport error", r.Worker)
				if r.StatusCode == http.StatusCreated {
					winnerRepoID = r.EntityID
				}
			}
			assert.Equal(t, 1, winners, "expected strictly 1 winner (201 Created), histogram=%v", hist)
			assert.Equal(t, workers-1, cleanConflicts+toctou500s, "all %d non-winning requests must be rejected, histogram=%v", workers-1, hist)
			require.Positive(t, winnerRepoID, "winning 201 response must carry positive repository ID")

			// Post-race convergence: once the winning transaction is committed, a sequential duplicate request
			// MUST deterministically return 409 Conflict (proving the SUT remained healthy and consistent).
			_, followUpRaw, followUpErr := owner.Client.CreateUserRepo(stepCtx, client.CreateRepoRequest{
				Name:    targetRepoName,
				Private: true,
			})
			require.Error(t, followUpErr)
			require.NotNil(t, followUpRaw)
			report.PostRaceStatusCode = followUpRaw.StatusCode
			assert.Equal(t, http.StatusConflict, followUpRaw.StatusCode)

			countInDB, dbErr := suite.DB.CountRepositoriesByOwnerAndName(stepCtx, owner.User.ID, targetRepoName)
			require.NoError(t, dbErr)
			assert.Equal(t, 1, countInDB, "UQE_repository_s must guarantee exactly 1 row in public.repository")

			dbRepo, err := suite.DB.GetRepositoryByOwnerAndName(stepCtx, owner.Username, targetRepoName)
			require.NoError(t, err)
			assert.Equal(t, winnerRepoID, dbRepo.ID, "PostgreSQL row ID must match the winning 201 worker's repository ID")
			assert.Equal(t, targetRepoName, dbRepo.Name)
			report.DatabaseVerified = countInDB == 1 && dbRepo.ID == winnerRepoID
		})
	},
		allure.WithEpic("Concurrency, Race Conditions & Idempotency"),
		allure.WithFeature("Unique Constraint Enforcement Under Thundering-Herd Repository Creation"),
		allurex.WithLayer(allurex.LayerConcurrency),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}

func TestConcurrency_DuplicateBranchCreateRace_SingleWinnerAndPostRace409(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "rc-br")
		repo := suite.NewIsolatedRepo(t, owner, "rc-br", true, true)
		targetBranch := testdata.UniqueBranchName("dup-race")

		const workers = 10
		results := make([]raceAttemptResult, workers)
		commitSHAs := make([]string, workers)
		var totalElapsedMs int64

		allurex.Step(ctx, "Fire 10 barrier-synchronized POST /repos/{owner}/{repo}/branches requests for identical branch", func(stepCtx context.Context) {
			totalElapsedMs = runBarrierBurst(t, stepCtx, workers, func(gCtx context.Context, idx int) {
				req := client.CreateBranchRequest{
					NewBranchName: targetBranch,
					OldRefName:    "main",
				}
				started := time.Now()
				br, raw, err := owner.Client.CreateBranch(gCtx, owner.Username, repo.Name, req)
				results[idx] = buildAttemptResult(idx, started, 0, br.Name, raw, err)
				commitSHAs[idx] = br.Commit.ID
			})
		})

		allurex.Step(ctx, "Verify single 201 Created winner, single row in public.branch, Git SHA match, and post-race 409", func(stepCtx context.Context) {
			hist := statusHistogram(results)
			winners := hist[http.StatusCreated]
			cleanConflicts := hist[http.StatusConflict] + hist[http.StatusUnprocessableEntity]
			toctou500s := hist[http.StatusInternalServerError]

			report := raceSummaryReport{
				Scenario:           "duplicate-branch-create-race",
				Workers:            workers,
				StatusHistogram:    hist,
				KnownSUTTOCTOU500s: toctou500s,
				TotalElapsedMs:     totalElapsedMs,
				Attempts:           results,
			}
			defer func() {
				attachRaceSummary(stepCtx, report)
			}()

			if toctou500s > 0 {
				report.KnownSUTDefectNote = "Gitea 28.5.0 TOCTOU finding (routers/api/v1/repo/branch.go:258): concurrent losers pass DoesBranchExist and hit Git ref lock (PushRejected: reference already exists), returning unmapped 500 while preserving single Git ref & DB row"
				t.Logf("%s (histogram=%v)", report.KnownSUTDefectNote, hist)
			}

			var winnerCommitSHA string
			for i, r := range results {
				assert.Empty(t, transportErrorOnly(r), "worker %d encountered unexpected transport error", r.Worker)
				if r.StatusCode == http.StatusCreated {
					winnerCommitSHA = commitSHAs[i]
				}
			}
			assert.Equal(t, 1, winners, "expected strictly 1 winner (201 Created), histogram=%v", hist)
			assert.Equal(t, workers-1, cleanConflicts+toctou500s, "all %d non-winning requests must be rejected, histogram=%v", workers-1, hist)
			require.NotEmpty(t, winnerCommitSHA, "winning 201 response must carry non-empty Git commit SHA")

			// Post-race convergence: sequential duplicate branch creation must now return 409 Conflict.
			_, followUpRaw, followUpErr := owner.Client.CreateBranch(stepCtx, owner.Username, repo.Name, client.CreateBranchRequest{
				NewBranchName: targetBranch,
				OldRefName:    "main",
			})
			require.Error(t, followUpErr)
			require.NotNil(t, followUpRaw)
			report.PostRaceStatusCode = followUpRaw.StatusCode
			assert.Equal(t, http.StatusConflict, followUpRaw.StatusCode)

			var branchCount int
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				cnt, dbErr := suite.DB.CountBranchesByRepoAndName(allurex.WithoutHTTPAttachments(stepCtx), repo.ID, targetBranch)
				require.NoError(collect, dbErr)
				assert.Equal(collect, 1, cnt)
				branchCount = cnt
			}, 5*time.Second, 80*time.Millisecond)

			apiBranch, _, err := owner.Client.GetBranch(stepCtx, owner.Username, repo.Name, targetBranch)
			require.NoError(t, err)
			dbBranch, err := suite.DB.GetBranchByRepoAndName(stepCtx, repo.ID, targetBranch)
			require.NoError(t, err)
			assert.Equal(t, winnerCommitSHA, apiBranch.Commit.ID)
			assert.Equal(t, winnerCommitSHA, dbBranch.CommitID)
			assert.False(t, dbBranch.IsDeleted)
			report.DatabaseVerified = branchCount == 1 && dbBranch.CommitID == winnerCommitSHA
		})
	},
		allure.WithEpic("Concurrency, Race Conditions & Idempotency"),
		allure.WithFeature("Git Ref Lock & PostgreSQL Branch Uniqueness Under Concurrency"),
		allurex.WithLayer(allurex.LayerConcurrency),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}

func TestConcurrency_ParallelIssueBurst_ContiguousIndexAllocationWithoutGaps(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "rc-iss")
		repo := suite.NewIsolatedRepo(t, owner, "rc-iss", true, true)

		const burstSize = 15
		type issueOutcome struct {
			Attempt raceAttemptResult
			Number  int64
			ID      int64
		}
		outcomes := make([]issueOutcome, burstSize)
		requests := make([]client.CreateIssueRequest, burstSize)
		for i := range burstSize {
			requests[i] = testdata.NewIssueRequest(fmt.Sprintf("b%02d", i))
		}
		var totalElapsedMs int64

		allurex.Step(ctx, "Fire 15 concurrent POST /issues requests into a single repository", func(stepCtx context.Context) {
			totalElapsedMs = runBarrierBurst(t, stepCtx, burstSize, func(gCtx context.Context, idx int) {
				started := time.Now()
				iss, raw, err := owner.Client.CreateIssue(gCtx, owner.Username, repo.Name, requests[idx])
				outcomes[idx] = issueOutcome{
					Attempt: buildAttemptResult(idx, started, iss.ID, iss.Title, raw, err),
					Number:  iss.Number,
					ID:      iss.ID,
				}
			})
		})

		allurex.Step(ctx, "Verify all 15 issues succeeded with contiguous issue_index 1..15 in API and PostgreSQL", func(stepCtx context.Context) {
			attempts := make([]raceAttemptResult, burstSize)
			for i := range burstSize {
				attempts[i] = outcomes[i].Attempt
			}

			report := raceSummaryReport{
				Scenario:        "parallel-issue-burst-index-allocation",
				Workers:         burstSize,
				StatusHistogram: statusHistogram(attempts),
				TotalElapsedMs:  totalElapsedMs,
				Attempts:        attempts,
			}
			defer func() {
				attachRaceSummary(stepCtx, report)
			}()

			apiNumbers := make([]int64, 0, burstSize)
			seenIDs := make(map[int64]struct{}, burstSize)
			for _, out := range outcomes {
				require.Equal(t, http.StatusCreated, out.Attempt.StatusCode, "worker %d failed: %s", out.Attempt.Worker, out.Attempt.Error)
				apiNumbers = append(apiNumbers, out.Number)
				seenIDs[out.ID] = struct{}{}
			}
			slices.Sort(apiNumbers)

			expectedIndices := make([]int64, burstSize)
			for i := range burstSize {
				expectedIndices[i] = int64(i + 1)
			}

			assert.Len(t, seenIDs, burstSize, "every created issue must receive a distinct primary key ID")
			assert.Equal(t, expectedIndices, apiNumbers, "POST /issues responses must form contiguous 1..N sequence without gaps or duplicates")

			listed, _, err := owner.Client.ListIssues(stepCtx, owner.Username, repo.Name, url.Values{
				"state": {"all"},
				"limit": {"50"},
			})
			require.NoError(t, err)
			require.Len(t, listed, burstSize)

			listedNumbers := make([]int64, 0, len(listed))
			for _, iss := range listed {
				listedNumbers = append(listedNumbers, iss.Number)
			}
			slices.Sort(listedNumbers)
			assert.Equal(t, expectedIndices, listedNumbers, "GET /issues listing must return contiguous 1..N sequence")

			dbIndices, dbErr := suite.DB.ListIssueIndicesByRepo(stepCtx, repo.ID)
			require.NoError(t, dbErr)
			assert.Equal(t, expectedIndices, dbIndices, "PostgreSQL public.issue(repo_id, index) must match 1..N")

			var numIssuesInRepo int
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				repoRow, repoErr := suite.DB.GetRepositoryByOwnerAndName(allurex.WithoutHTTPAttachments(stepCtx), owner.Username, repo.Name)
				require.NoError(collect, repoErr)
				assert.Equal(collect, burstSize, repoRow.NumIssues)
				numIssuesInRepo = repoRow.NumIssues
			}, 5*time.Second, 80*time.Millisecond)

			report.DatabaseVerified = slices.Equal(expectedIndices, dbIndices) && numIssuesInRepo == burstSize
		})
	},
		allure.WithEpic("Concurrency, Race Conditions & Idempotency"),
		allure.WithFeature("Atomic Per-Repository Issue Sequence Allocation Under Burst Load"),
		allurex.WithLayer(allurex.LayerConcurrency),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}

func TestConcurrency_ParallelWebhookFanOut_IsolatedRoutingAndZeroCrossTalk(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)
	require.NotNil(t, suite.Webhooks)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "rc-wh")

		const fanOut = 8
		type fanOutSlot struct {
			Repo   client.Repository
			Secret string
			Sub    *webhook.Subscription
			Hook   client.Hook
		}
		slots := make([]fanOutSlot, fanOut)
		requests := make([]client.CreateIssueRequest, fanOut)
		for i := range fanOut {
			repo := suite.NewIsolatedRepo(t, owner, fmt.Sprintf("fo%d", i), true, true)
			secret := fmt.Sprintf("wh-secret-%s-%d", testdata.UniqueSlug("fo"), i)
			sub := suite.SubscribeWebhook(t, secret)
			slots[i] = fanOutSlot{
				Repo:   repo,
				Secret: secret,
				Sub:    sub,
			}
			requests[i] = testdata.NewIssueRequest(fmt.Sprintf("fo%d", i))
		}

		allurex.Step(ctx, "Register 8 isolated repository webhooks with unique HMAC secrets and dedicated channels", func(stepCtx context.Context) {
			quietCtx := allurex.WithoutHTTPAttachments(stepCtx)
			for i := range fanOut {
				hook, _, err := owner.Client.CreateRepoHook(quietCtx, owner.Username, slots[i].Repo.Name, client.CreateHookRequest{
					Type:   "gitea",
					Active: true,
					Events: []string{"issues"},
					Config: map[string]string{
						"url":          slots[i].Sub.CallbackURL(),
						"content_type": "json",
						"secret":       slots[i].Secret,
					},
				})
				require.NoError(t, err)
				slots[i].Hook = hook
			}
		})

		type fanOutOutcome struct {
			Attempt       raceAttemptResult
			CreatedIssue  client.Issue
			Delivery      webhook.Delivery
			WaitErr       error
			HMACVerifyErr error
		}
		outcomes := make([]fanOutOutcome, fanOut)
		var totalElapsedMs int64

		allurex.Step(ctx, "Trigger 8 concurrent issue events and await multiplexed webhook deliveries in parallel", func(stepCtx context.Context) {
			totalElapsedMs = runBarrierBurst(t, stepCtx, fanOut, func(gCtx context.Context, idx int) {
				slot := slots[idx]
				started := time.Now()
				iss, raw, createErr := owner.Client.CreateIssue(gCtx, owner.Username, slot.Repo.Name, requests[idx])
				out := fanOutOutcome{
					Attempt:      buildAttemptResult(idx, started, iss.ID, slot.Repo.Name, raw, createErr),
					CreatedIssue: iss,
				}
				if createErr != nil {
					outcomes[idx] = out
					return
				}

				waitStarted := time.Now()
				d, waitErr := slot.Sub.WaitNext(gCtx, suite.Config.WebhookDeliveryTimeout)
				out.Attempt.DeliveryMs = time.Since(waitStarted).Milliseconds()
				out.Delivery = d
				out.WaitErr = waitErr
				if waitErr == nil {
					out.HMACVerifyErr = slot.Sub.VerifyHMAC(d)
				}
				outcomes[idx] = out
			})
		})

		allurex.Step(ctx, "Verify zero cross-talk, per-subscription HMAC-SHA256 isolation, zero drops, and PostgreSQL hook_task audit", func(stepCtx context.Context) {
			attempts := make([]raceAttemptResult, fanOut)
			for i := range fanOut {
				attempts[i] = outcomes[i].Attempt
			}

			report := raceSummaryReport{
				Scenario:        "parallel-webhook-fanout-isolation",
				Workers:         fanOut,
				StatusHistogram: statusHistogram(attempts),
				TotalElapsedMs:  totalElapsedMs,
				Attempts:        attempts,
			}
			defer func() {
				attachRaceSummary(stepCtx, report)
			}()

			verifiedSlots := 0
			for i, slot := range slots {
				out := outcomes[i]
				require.Equal(t, http.StatusCreated, out.Attempt.StatusCode, "slot %d issue creation failed: %s", i, out.Attempt.Error)
				require.NoError(t, out.WaitErr, "slot %d timed out waiting for webhook delivery", i)
				require.NoError(t, out.HMACVerifyErr, "slot %d HMAC-SHA256 signature verification failed", i)

				// Cross-secret check: neighbor's secret MUST reject this delivery's signature.
				neighborSecret := slots[(i+1)%fanOut].Secret
				require.Error(t, webhook.VerifySignature(neighborSecret, out.Delivery.Signature, out.Delivery.Body))

				assert.Equal(t, slot.Sub.ID(), out.Delivery.SubscriptionID)
				assert.Equal(t, "issues", out.Delivery.Event)
				assert.Zero(t, slot.Sub.DroppedCount(), "slot %d dropped deliveries", i)
				assert.Empty(t, slot.Sub.Drain(), "slot %d had unexpected trailing deliveries", i)

				var payload struct {
					Action string `json:"action"`
					Issue  struct {
						ID int64 `json:"id"`
					} `json:"issue"`
					Repository struct {
						ID   int64  `json:"id"`
						Name string `json:"name"`
					} `json:"repository"`
				}
				require.NoError(t, json.Unmarshal(out.Delivery.Body, &payload))
				assert.Equal(t, "opened", payload.Action)
				assert.Equal(t, out.CreatedIssue.ID, payload.Issue.ID, "slot %d received cross-talk issue payload", i)
				assert.Equal(t, slot.Repo.ID, payload.Repository.ID, "slot %d received cross-talk repository payload", i)

				pollCtx := allurex.WithoutHTTPAttachments(stepCtx)
				require.EventuallyWithT(t, func(collect *assert.CollectT) {
					tasks, dbErr := suite.DB.ListHookTasksByHookID(pollCtx, slot.Hook.ID)
					require.NoError(collect, dbErr)
					if !assert.Len(collect, tasks, 1) {
						return
					}
					assert.Equal(collect, out.Delivery.DeliveryID, tasks[0].UUID)
					assert.Equal(collect, "issues", tasks[0].EventType)
					assert.True(collect, tasks[0].IsDelivered)
					assert.True(collect, tasks[0].IsSucceed)

					whRow, whErr := suite.DB.GetWebhookByID(pollCtx, slot.Hook.ID)
					require.NoError(collect, whErr)
					assert.Equal(collect, db.HookStatusSucceed, whRow.LastStatus)
				}, 5*time.Second, 80*time.Millisecond)
				verifiedSlots++
			}
			report.DatabaseVerified = verifiedSlots == fanOut
		})
	},
		allure.WithEpic("Concurrency, Race Conditions & Idempotency"),
		allure.WithFeature("Concurrent Webhook Fan-Out & Per-Subscription HMAC Isolation"),
		allurex.WithLayer(allurex.LayerConcurrency),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}

func TestConcurrency_IdempotentIssueCloseRace_PreservesClosedCounterIntegrity(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "rc-cls")
		repo := suite.NewIsolatedRepo(t, owner, "rc-cls", true, true)

		var targetIssue client.Issue
		allurex.Step(ctx, "Create open Issue #1 as target for concurrent close state transitions", func(stepCtx context.Context) {
			created, _, err := owner.Client.CreateIssue(stepCtx, owner.Username, repo.Name, testdata.NewIssueRequest("close-race"))
			require.NoError(t, err)
			targetIssue = created
		})

		const workers = 8
		results := make([]raceAttemptResult, workers)
		var totalElapsedMs int64

		allurex.Step(ctx, "Fire 8 barrier-synchronized PATCH /issues/1 {state: closed} requests concurrently", func(stepCtx context.Context) {
			closedState := "closed"
			totalElapsedMs = runBarrierBurst(t, stepCtx, workers, func(gCtx context.Context, idx int) {
				started := time.Now()
				updated, raw, err := owner.Client.UpdateIssue(gCtx, owner.Username, repo.Name, targetIssue.Number, client.UpdateIssueRequest{
					State: &closedState,
				})
				results[idx] = buildAttemptResult(idx, started, updated.ID, updated.State, raw, err)
			})
		})

		allurex.Step(ctx, "Verify converged closed state, uncorrupted num_closed_issues == 1 in PostgreSQL, and post-race idempotency", func(stepCtx context.Context) {
			hist := statusHistogram(results)
			succeeded := hist[http.StatusOK] + hist[http.StatusCreated]
			cleanConflicts := hist[http.StatusConflict] + hist[http.StatusUnprocessableEntity]
			toctou500s := hist[http.StatusInternalServerError]

			report := raceSummaryReport{
				Scenario:           "idempotent-issue-close-state-race",
				Workers:            workers,
				StatusHistogram:    hist,
				KnownSUTTOCTOU500s: toctou500s,
				TotalElapsedMs:     totalElapsedMs,
				Attempts:           results,
			}
			defer func() {
				attachRaceSummary(stepCtx, report)
			}()

			if toctou500s > 0 {
				report.KnownSUTDefectNote = "Gitea 28.5.0 TOCTOU finding (routers/api/v1/repo/issue.go:961): optimistic WHERE is_closed=false guard returns ErrIssueAlreadyChanged ('the issue is already changed') to concurrent callers as 500 while protecting repository.num_closed_issues == 1"
				t.Logf("%s (histogram=%v)", report.KnownSUTDefectNote, hist)
			}

			for _, r := range results {
				assert.Empty(t, transportErrorOnly(r), "worker %d encountered unexpected transport error", r.Worker)
				if r.StatusCode == http.StatusOK || r.StatusCode == http.StatusCreated {
					assert.Equal(t, "closed", r.EntityName)
				}
			}
			assert.GreaterOrEqual(t, succeeded, 1, "at least 1 concurrent close request must succeed, histogram=%v", hist)
			assert.Equal(t, workers, succeeded+cleanConflicts+toctou500s, "unexpected HTTP status in histogram=%v", hist)

			// Post-race idempotency: once the issue is closed in DB, repeating PATCH {state: "closed"}
			// takes Gitea's no-op idempotent path and returns 201/200 with state="closed".
			closedState := "closed"
			postIssue, postRaw, postErr := owner.Client.UpdateIssue(stepCtx, owner.Username, repo.Name, targetIssue.Number, client.UpdateIssueRequest{
				State: &closedState,
			})
			require.NoError(t, postErr)
			require.NotNil(t, postRaw)
			report.PostRaceStatusCode = postRaw.StatusCode
			assert.Equal(t, "closed", postIssue.State)

			fetchedIssue, _, getErr := owner.Client.GetIssue(stepCtx, owner.Username, repo.Name, targetIssue.Number)
			require.NoError(t, getErr)
			assert.Equal(t, "closed", fetchedIssue.State)

			dbIssue, err := suite.DB.GetIssueByRepoAndIndex(stepCtx, repo.ID, targetIssue.Number)
			require.NoError(t, err)
			assert.True(t, dbIssue.IsClosed)
			assert.Positive(t, dbIssue.ClosedUnix)

			var numClosed int
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				repoRow, repoErr := suite.DB.GetRepositoryByOwnerAndName(allurex.WithoutHTTPAttachments(stepCtx), owner.Username, repo.Name)
				require.NoError(collect, repoErr)
				assert.Equal(collect, 1, repoRow.NumIssues)
				assert.Equal(collect, 1, repoRow.NumClosedIssues, "concurrent close must never double-increment repository.num_closed_issues")
				numClosed = repoRow.NumClosedIssues
			}, 5*time.Second, 80*time.Millisecond)

			report.DatabaseVerified = dbIssue.IsClosed && numClosed == 1
		})
	},
		allure.WithEpic("Concurrency, Race Conditions & Idempotency"),
		allure.WithFeature("Idempotent Concurrent Issue State Transition & Counter Integrity"),
		allurex.WithLayer(allurex.LayerConcurrency),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}

func TestConcurrency_DeleteRepositoryRace_Single204WinnerAndPostRace404(t *testing.T) {
	t.Parallel()
	require.NotNil(t, suite.DB)

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		owner := suite.NewIsolatedUser(t, "rc-del")
		repo := suite.NewIsolatedRepo(t, owner, "del-race", true, true)

		const workers = 8
		results := make([]raceAttemptResult, workers)
		var totalElapsedMs int64

		allurex.Step(ctx, "Fire 8 barrier-synchronized DELETE /repos/{owner}/{repo} requests against the same repository", func(stepCtx context.Context) {
			totalElapsedMs = runBarrierBurst(t, stepCtx, workers, func(gCtx context.Context, idx int) {
				started := time.Now()
				raw, err := owner.Client.DeleteRepo(gCtx, owner.Username, repo.Name)
				results[idx] = buildAttemptResult(idx, started, repo.ID, repo.Name, raw, err)
			})
		})

		allurex.Step(ctx, "Verify single 204 No Content winner, 0 rows in public.repository, and post-race 404 Not Found", func(stepCtx context.Context) {
			hist := statusHistogram(results)
			deletedCount := hist[http.StatusNoContent]
			cleanNotFound := hist[http.StatusNotFound]
			toctou500s := hist[http.StatusInternalServerError]

			report := raceSummaryReport{
				Scenario:           "concurrent-delete-repository-race",
				Workers:            workers,
				StatusHistogram:    hist,
				KnownSUTTOCTOU500s: toctou500s,
				TotalElapsedMs:     totalElapsedMs,
				Attempts:           results,
			}
			defer func() {
				attachRaceSummary(stepCtx, report)
			}()

			if toctou500s > 0 {
				report.KnownSUTDefectNote = "Gitea 28.5.0 TOCTOU finding (routers/api/v1/repo/repo.go:1162): concurrent requests pass RepoAssignment lookup before winner commits delete, hitting unmapped ErrRepoNotExist (500) while guaranteeing 1x 204 and clean DB teardown"
				t.Logf("%s (histogram=%v)", report.KnownSUTDefectNote, hist)
			}

			for _, r := range results {
				assert.Empty(t, transportErrorOnly(r), "worker %d encountered unexpected transport error", r.Worker)
			}
			assert.Equal(t, 1, deletedCount, "expected strictly 1 delete winner (204 No Content), histogram=%v", hist)
			assert.Equal(t, workers-1, cleanNotFound+toctou500s, "all %d losing DELETE requests must fail cleanly, histogram=%v", workers-1, hist)

			// Post-race convergence: subsequent DELETE after teardown settles must deterministically return 404 Not Found.
			followUpRaw, followUpErr := owner.Client.DeleteRepo(stepCtx, owner.Username, repo.Name)
			require.Error(t, followUpErr)
			require.NotNil(t, followUpRaw)
			report.PostRaceStatusCode = followUpRaw.StatusCode
			assert.Equal(t, http.StatusNotFound, followUpRaw.StatusCode)

			countInDB, dbErr := suite.DB.CountRepositoriesByOwnerAndName(stepCtx, owner.User.ID, repo.Name)
			require.NoError(t, dbErr)
			assert.Zero(t, countInDB, "deleted repository must have 0 rows in public.repository")
			report.DatabaseVerified = countInDB == 0
		})
	},
		allure.WithEpic("Concurrency, Race Conditions & Idempotency"),
		allure.WithFeature("Concurrent DELETE Race & Post-Teardown 404 Convergence"),
		allurex.WithLayer(allurex.LayerConcurrency),
		allure.WithSeverity(allurex.SeverityNormal),
	)
}

// runBarrierBurst spawns `workers` goroutines behind a ready-barrier so all requests release
// simultaneously upon `close(startCh)` without per-request Allure HTTP spam, returning total elapsed ms.
func runBarrierBurst(
	t *testing.T,
	stepCtx context.Context,
	workers int,
	fn func(ctx context.Context, idx int),
) int64 {
	t.Helper()

	burstCtx := allurex.WithoutHTTPAttachments(stepCtx)
	g, gCtx := errgroup.WithContext(burstCtx)

	var readyWg sync.WaitGroup
	readyWg.Add(workers)
	startCh := make(chan struct{})

	for idx := range workers {
		g.Go(func() error {
			readyWg.Done()
			select {
			case <-startCh:
			case <-gCtx.Done():
				return nil
			}
			fn(gCtx, idx)
			return nil
		})
	}

	readyWg.Wait()
	burstStart := time.Now()
	close(startCh)
	require.NoError(t, g.Wait())
	return time.Since(burstStart).Milliseconds()
}

func buildAttemptResult(
	worker int,
	started time.Time,
	entityID int64,
	entityName string,
	raw *client.RawResponse,
	err error,
) raceAttemptResult {
	res := raceAttemptResult{
		Worker:     worker,
		DurationMs: time.Since(started).Milliseconds(),
		EntityID:   entityID,
		EntityName: entityName,
	}
	if raw != nil {
		res.StatusCode = raw.StatusCode
	}
	if err != nil {
		if apiErr, ok := client.AsAPIError(err); ok && res.StatusCode == 0 {
			res.StatusCode = apiErr.StatusCode
		}
		res.Error = err.Error()
	}
	return res
}

func transportErrorOnly(r raceAttemptResult) string {
	if r.StatusCode == 0 && r.Error != "" {
		return r.Error
	}
	return ""
}

func statusHistogram(results []raceAttemptResult) map[int]int {
	hist := make(map[int]int)
	for _, r := range results {
		hist[r.StatusCode]++
	}
	return hist
}

func attachRaceSummary(ctx context.Context, report raceSummaryReport) {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return
	}
	allurex.AttachJSON(ctx, report.Scenario+"-summary.json", encoded)
}
