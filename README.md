# Gitea — Backend-First Go QA Automation Framework

**English** | [Русский](README.ru.md)

[![CI Quality Gate](https://github.com/SufferHuj/Gitea/actions/workflows/ci.yml/badge.svg)](https://github.com/SufferHuj/Gitea/actions/workflows/ci.yml)
[![Live Allure Report](https://img.shields.io/badge/Allure_Report-GitHub_Pages-2ea44f?logo=qameta)](https://sufferhuj.github.io/Gitea/)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go)](go.mod)
[![Race Detector](https://img.shields.io/badge/Go_Race_Detector-enabled-success)](.github/workflows/ci.yml)
[![SUT](https://img.shields.io/badge/SUT-Gitea_28.5_Rootless_%2B_PostgreSQL_16-609926?logo=gitea)](docker/docker-compose.gitea.yml)

Production-grade, idiomatic **Go** QA/SDET automation framework targeting a self-contained **Gitea + PostgreSQL 16** Docker stand. Designed around **backend-first verification**: dual-layer REST contract enforcement (DTO tags + live converted OpenAPI 3), fine-grained RBAC/PAT scope & OWASP BOLA boundaries, triple-enforced read-only PostgreSQL state inspection, asynchronous `HMAC-SHA256` webhook verification over Go channels, barrier-synchronized concurrency/TOCTOU race testing under `go test -race`, and zero-leak Allure HTML reporting deployed to GitHub Pages.

> **Verified Live CI Metrics (`ubuntu-latest`, `CGO_ENABLED=1 -race`):** `120` automated leaf tests (`68` unit + `52` E2E), `~59s` full Docker SUT + E2E + Concurrency runtime, `0` linter/vulnerability issues across 21 enabled linters, `0` credential leaks across Allure artifacts, `0` leftover rows in PostgreSQL — live report with multi-build trend history published at **[sufferhuj.github.io/Gitea](https://sufferhuj.github.io/Gitea/)**.

---

## Architecture Overview

```mermaid
flowchart TB
    subgraph Runner["Go Test Runner (CGO_ENABLED=1 go test -race, t.Parallel, errgroup)"]
        Suites["Test Suites: smoke | api | workflow | webhooks | concurrency"]
        Harness["internal/harness (Ephemeral Admin PAT, Non-Canceled t.Cleanup)"]
    end

    subgraph Core["Framework Verification & Transport Layers"]
        Client["internal/client (auth -> allure -> idempotent-retry -> net/http)"]
        Contract["internal/contract (validator/v10 + Swagger 2.0 -> OpenAPI 3.0)"]
        DBLayer["internal/db (Lexical SQL Scanner + pgx.ReadOnly + MaxConns=4)"]
        WebhookSrv["internal/webhook (Ephemeral :0 Mux + chan Delivery + HMAC-SHA256)"]
        AllureX["internal/allurex + cmd/cisummary (Mutex-Safe Recursive Secret Redaction)"]
    end

    subgraph Stand["Self-Contained Docker SUT (cmd/sut up | status | reset | down)"]
        Gitea["gitea/gitea:28.5.0-rootless (:3000 REST API & Async Workers)"]
        Postgres["postgres:16-alpine (:5432 Role gitea_ro: SELECT-only)"]
    end

    Suites --> Harness
    Harness --> Client
    Harness --> DBLayer
    Harness --> WebhookSrv
    Client --> Contract
    Client --> AllureX
    WebhookSrv --> AllureX
    Client -->|"REST / Base64 Git API"| Gitea
    Gitea -->|"Async POST /hooks/{id} (host.docker.internal)"| WebhookSrv
    Gitea -->|"Read/Write ORM"| Postgres
    DBLayer -->|"BEGIN READ ONLY (gitea_ro)"| Postgres
```

The internal package graph is a strict **DAG** with zero circular imports: leaf packages (`internal/allurex`, `internal/config`, `internal/contract`, `internal/db`, `cmd/cisummary`) have zero internal dependencies, `internal/harness` is the sole composition root, and all `tests/*` suites run as external black-box `package *_test` binaries.

---

## Key Engineering Decisions

- **Zero Static Tokens & Guaranteed Go 1.24+ Teardown (`internal/harness`):**
  `TestMain` mints a short-lived Admin PAT over HTTP Basic Auth at suite startup and revokes it in `Harness.Close()`. Every test provisions isolated users, orgs, repos, and PATs (`testdata.UniqueSlug` backed by `crypto/rand` + `atomic.Uint64`) and cleans them up with `?purge=true` using a non-canceled `context.Background()` deadline (since `t.Context()` is already canceled when `t.Cleanup` callbacks fire).
- **Composable `http.RoundTripper` Middleware Chain (`internal/client`):**
  `authTransport -> allureTransport -> retryTransport -> baseTransport`. `authTransport` clones `*http.Request` before mutating headers; `retryTransport` retries **only idempotent** `GET`/`HEAD`/`OPTIONS` requests on transient `502`/`503`/`504` or transport errors — never `POST`/`PUT`/`PATCH`/`DELETE` or `500`, preventing masked SUT defects. Response bodies are bounded by a `16 MiB` defensive limit (`WithMaxResponseBytes`).
- **Dual-Layer Contract Validation (`internal/contract`):**
  1. Generic `client.DoJSON[T]` enforces strict non-empty bodies and validates response DTOs via `go-playground/validator/v10` (including custom `hexcolor6`).
  2. Live `/swagger.v1.json` (342 paths) is fetched from Gitea, converted to OpenAPI 3.0 via `kin-openapi`, normalized for Swagger 2.0 optional-field nullability and multi-segment `/contents/{filepath}` routes, and validated against live HTTP responses.
- **Triple-Enforced Read-Only PostgreSQL Layer (`internal/db`):**
  1. **Go Lexical Scanner (`ValidateReadOnlySQL`):** modular `sqlScanner` blocks any non-`SELECT` statement, stacked `;` queries, `SELECT INTO`, `FOR UPDATE`, and data-modifying CTEs (`WITH d AS (DELETE ...) SELECT ...`) before touching the network.
  2. **Transaction Guard:** every query runs inside `pgx.TxOptions{AccessMode: pgx.ReadOnly}` over a bounded `pgxpool` (`MaxConns = 4`).
  3. **Database Privilege Guard:** parameterized PostgreSQL init script provisions `gitea_ro` with `default_transaction_read_only = on` and `SELECT`-only privileges (verified in smoke tests against `SQLSTATE 25006` and `SQLSTATE 42501`).
- **Deterministic Async Webhooks Without `time.Sleep` (`internal/webhook`):**
  An in-process HTTP server binds to `0.0.0.0:0` and multiplexes `/hooks/<24-hex-token>` routes into per-test buffered `chan Delivery` subscriptions awaited via `select` + `context.WithTimeout`. Signatures (`X-Gitea-Signature`) are verified as 64-char lowercase raw hex `HMAC-SHA256` using constant-time `hmac.Equal`. Unsubscribed-event filtering is proven deterministically via the **Sentinel Event Pattern** + `public.hook_task` inspection.
- **Recursive Secret Redaction (`internal/allurex`):**
  Mutex-synchronized Allure attachments recursively scrub `Authorization`/`Cookie` headers, URL `user:pass@host` credentials, inline `Bearer`/`Basic`/`token` patterns, and sensitive JSON keys (`sha1`, `secret`, `password`, `token`, `token_hash`, `token_salt`) while preserving `int64` precision via `json.Number`. Enforced in CI by an automated secret-leak scan over `allure-results/` before any artifact upload.
- **Modern Go 1.27 Clean Code Gate (`.golangci.yml`):**
  Enforces 21 linters on every push (`bodyclose`, `contextcheck`, `copyloopvar`, `errcheck`, `errorlint`, `gocritic`, `gocyclo`, `gosec`, `modernize`, `nilerr`, `noctx`, `nolintlint`, `perfsprint`, `revive`, `staticcheck`, `testifylint`, `thelper`, `tparallel`, `unconvert`, `unparam`, `usestdlibvars`), using Go 1.26+ idioms (`errors.AsType[T]`, `new(expr)`, `strings.CutPrefix`, `maps.Copy`, `sync.OnceValue`).

---

## Real Upstream SUT Findings Uncovered in Gitea 28.5.0

This framework uncovered **5 real server-side defects** in `gitea/gitea:28.5.0-rootless` (documented with exact upstream source coordinates in [`docs/PROGRESS.md`](docs/PROGRESS.md)):

| Area | Endpoint | Trigger | Gitea 28.5.0 Behavior & Root Cause | Storage / ACID Invariant |
|---|---|---|---|---|
| **OpenAPI Contract** | `POST /api/v1/repos/{owner}/{repo}/branches` | Non-existent `old_ref_name` | Returns `500` instead of Swagger-declared `404` (`routers/api/v1/repo/branch.go:225` misses `git.ErrNotExist` mapping) | No phantom branch created |
| **TOCTOU Race** | `POST /api/v1/user/repos` | 10 goroutines behind barrier creating identical repo | 1 winner gets `201`; concurrent losers passing pre-check hit `UQE_repository_s (SQLSTATE 23505)` and return unmapped `500` (`repo.go:257`); post-race call returns `409` | **100% preserved** (`COUNT(*) = 1` in `public.repository`) |
| **TOCTOU Race** | `POST /api/v1/repos/{owner}/{repo}/branches` | 10 goroutines behind barrier creating identical branch | 1 winner gets `201`; 9 losers hit Git ref lock (`PushRejected: reference already exists`) returning unmapped `500` (`branch.go:258`); post-race call returns `409` | **100% preserved** (`COUNT(*) = 1` in `public.branch`) |
| **TOCTOU Race** | `PATCH /api/v1/repos/{owner}/{repo}/issues/{index}` | 8 goroutines concurrently closing open Issue #1 | Optimistic guard `WHERE is_closed = false` throws `ErrIssueAlreadyChanged` as `500` (`issue.go:961`); post-race call returns idempotent `201` | **100% preserved** (`num_closed_issues = 1`, never double-incremented) |
| **TOCTOU Race** | `DELETE /api/v1/repos/{owner}/{repo}` | 8 goroutines behind barrier deleting same repo | 1 winner gets `204`; 7 requests already past `RepoAssignment` middleware hit unmapped `ErrRepoNotExist` (`500` at `repo.go:1162`); post-race call returns `404` | **100% preserved** (`COUNT(*) = 0` in `public.repository`) |

---

## Repository Structure

```text
.
├── .github/workflows/ci.yml          # 4-stage CI quality gate + GitHub Pages Allure deployment (Node 24)
├── cmd/
│   ├── cisummary/                    # Modular CLI: main.go, parser.go, markdown.go, allure.go + unit tests
│   └── sut/                          # Cross-platform Docker Compose SUT orchestrator + unit tests
├── docker/
│   ├── docker-compose.gitea.yml      # Gitea 28.5.0-rootless + PostgreSQL 16-alpine with healthchecks
│   └── postgres-init/                # Parameterized init script creating SELECT-only `gitea_ro` role
├── docs/
│   └── PROGRESS.md                   # Detailed engineering log, live schema notes & SUT findings (RU)
├── internal/
│   ├── allurex/                      # Thread-safe Allure context bridge & recursive secret redaction
│   ├── client/                       # Typed Gitea REST client + RoundTripper middleware chain
│   ├── config/                       # Race-free env/.env loader & RFC 3986 PostgreSQL DSN builder
│   ├── contract/                     # DTO validator/v10 singleton + Swagger 2.0 -> OpenAPI 3 verifier
│   ├── db/                           # Read-only pgxpool store, modular SQL scanner & typed queries
│   ├── harness/                      # Suite bootstrap, ephemeral Admin PAT & isolated fixture cleanup
│   ├── testdata/                     # Thread-safe synthetic data factories (gofakeit/v7 + crypto/rand)
│   └── webhook/                      # Ephemeral `:0` HTTP webhook receiver & HMAC-SHA256 verifier
└── tests/
    ├── smoke/                        # Healthz, admin bootstrap, live Swagger & PG read-only enforcement
    ├── api/                          # Auth boundaries, PAT scopes, RBAC matrix, OWASP BOLA & OpenAPI
    ├── workflow/                     # Multi-user Git-via-API PR lifecycle & cryptographic DB audit
    ├── webhooks/                     # Async issues/push/PR/test webhooks, Sentinel filter & 500 audit
    └── concurrency/                  # Barrier-synchronized races, 1..15 issue burst & 8-way fan-out
```

---

## Test Suite Coverage Matrix

| Layer | Package | Focus & Invariants Verified |
|---|---|---|
| **Unit** | `internal/...`, `cmd/...` | Config/DSN escaping, RoundTripper retry/auth/16 MiB body cap & `APIError` formatting, OpenAPI nullable & wildcard routing, modular lexical SQL scanner (quoted/comment/dollar edge cases), HMAC-SHA256 lowercase verification, webhook buffer overflow & Allure redaction/truncation, `cmd/sut` probes, `cmd/cisummary` JSONL aggregation |
| **Smoke** | `tests/smoke` | `/api/healthz`, `/api/v1/version`, Basic Auth admin readiness, `/swagger.v1.json` → OpenAPI 3 conversion, dual-layer PostgreSQL `gitea_ro` write rejection (`SQLSTATE 25006` & `42501`) |
| **API & Security** | `tests/api` | Anonymous/invalid auth (`401`), fine-grained PAT scope boundaries (`read:issue` vs `write:repository`), Collaborator & Org Team RBAC (`read`/`write`), OWASP API1:2023 BOLA anti-enumeration (`404` on private repos/hooks), CRUD + negative `400`/`404`/`409`/`422`, 8 live OpenAPI route groups (incl. hook delete `204`) |
| **E2E Workflow + DB** | `tests/workflow` | Two-user lifecycle (`Org -> Team -> Repo -> Issue #1 -> Branch -> Base64 Create & Optimistic SHA Update (+ stale-SHA rejection) -> PR -> Self-Approve Blocked -> Reviewer Approve -> Merge + Branch Cleanup -> Auto-Closed Issue #1`) + PAT/password salted hash & instant revocation (`401` + DB row removal) audit |
| **Async Webhooks** | `tests/webhooks` | Real Docker-to-host delivery on `0.0.0.0:0` for `issues`, `push`, `pull_request`, and `POST /hooks/{id}/tests`; constant-time `HMAC-SHA256`; zero-sleep Sentinel filtering; `500` failure audit across `public.hook_task` and `public.webhook.last_status` |
| **Concurrency** | `tests/concurrency` | `errgroup` + `readyWg` barrier with `WithNoRetry()`: duplicate repo/branch creation races, 15-way issue burst (`issue_index 1..15` with zero gaps), 8-way webhook fan-out (`0` cross-talk), concurrent issue close counter integrity (`num_closed_issues == 1`), concurrent delete teardown |

---

## Quick Start

### Prerequisites
- **Go `1.27+`** with a C compiler (`gcc` on Linux/macOS, **MinGW-w64 GCC** on Windows) for `CGO_ENABLED=1 go test -race`
- **Docker** & **Docker Compose v2**
- **`golangci-lint` v2** (`v2.16.0+`) and **Allure CLI** (`2.35.1+`, optional for local HTML report rendering)

### Linux / macOS (Bash)

```bash
# 1. Initialize local .env and start Gitea + PostgreSQL 16 stand
cp .env.example .env
go run ./cmd/sut up
go run ./cmd/sut status

# 2. Static analysis, formatting & vulnerability checks
golangci-lint fmt --diff
golangci-lint run ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...

# 3. Run unit + E2E + concurrency suites with race detector & unified Allure output
export ALLURE_RESULTS_DIR="$(pwd)/allure-results"
mkdir -p "${ALLURE_RESULTS_DIR}" test-logs
CGO_ENABLED=1 go test -race -count=1 ./cmd/... ./internal/...
CGO_ENABLED=1 go test -race -count=1 -json ./tests/smoke/... ./tests/api/... ./tests/workflow/... ./tests/webhooks/... | tee test-logs/e2e-core.jsonl
CGO_ENABLED=1 go test -race -count=1 -json ./tests/concurrency/... | tee test-logs/e2e-concurrency.jsonl

# 4. Enrich Allure metadata, print execution summary & render HTML report
go run ./cmd/cisummary -results-dir "${ALLURE_RESULTS_DIR}" test-logs/e2e-core.jsonl test-logs/e2e-concurrency.jsonl
allure generate "${ALLURE_RESULTS_DIR}" -o allure-report --clean

# 5. Tear down containers (or `reset` to wipe volumes cleanly)
go run ./cmd/sut down
```

### Windows (PowerShell)

```powershell
Copy-Item .env.example .env
go run ./cmd/sut up
go run ./cmd/sut status

golangci-lint fmt --diff
golangci-lint run ./...

$env:CGO_ENABLED = "1"
$env:ALLURE_RESULTS_DIR = "$PWD\allure-results"
New-Item -ItemType Directory -Force -Path $env:ALLURE_RESULTS_DIR, "$PWD\test-logs" | Out-Null

go test -race -p 2 -count=1 -json ./cmd/... ./internal/... ./tests/smoke/... ./tests/api/... ./tests/workflow/... ./tests/webhooks/... | Out-File -FilePath "$PWD\test-logs\e2e-core.jsonl" -Encoding utf8
go test -race -count=1 -json ./tests/concurrency/... | Out-File -FilePath "$PWD\test-logs\e2e-concurrency.jsonl" -Encoding utf8

go run ./cmd/cisummary -results-dir $env:ALLURE_RESULTS_DIR "$PWD\test-logs\e2e-core.jsonl" "$PWD\test-logs\e2e-concurrency.jsonl"
allure generate $env:ALLURE_RESULTS_DIR -o allure-report --clean
```

---

## CI/CD Pipeline (`.github/workflows/ci.yml`)

```mermaid
flowchart LR
    Q["1. quality-gate: golangci-lint v2 (fmt + run), govulncheck, unit tests (-race)"]
    E["2. e2e-suite: cmd/sut up -> parallel E2E + isolated concurrency (-race) -> secret & DB gates"]
    B["3. build-allure-report: SHA-256 Allure CLI 2.35.1 + Pages trend history restore"]
    D["4. deploy-allure-pages: main-only GitHub Pages deploy"]

    Q --> E --> B --> D
```

1. **`quality-gate`:** Verifies SHA-256 of `golangci-lint v2.16.0`, enforces `fmt --diff` + `run ./...` across 21 linters, runs `govulncheck`, executes unit tests across `./cmd/... ./internal/...` under `-race`, and publishes a Markdown summary to `GITHUB_STEP_SUMMARY`.
2. **`e2e-suite`:** Boots the Docker SUT via `cmd/sut up`, runs functional/contract/workflow/webhook suites in parallel followed by the isolated `tests/concurrency` barrier suite under `-race`, enriches `allure-results/` via `cmd/cisummary`, and enforces **automated CI gates for 0 plaintext secret leaks (purging artifacts on leak) and 0 leftover PostgreSQL entities**.
3. **`build-allure-report`:** Gated by `outputs.allure_ready == 'true'`; verifies SHA-256 of Allure CLI `2.35.1`, restores validated historical `history/*.json` from live GitHub Pages for multi-build trend charts, and archives the generated HTML report.
4. **`deploy-allure-pages`:** Publishes the interactive Allure Report to **https://sufferhuj.github.io/Gitea/** on `main` pushes with serialized deployment concurrency and Node 24-native actions.
