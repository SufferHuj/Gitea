# qa-go-gitea — Backend-First Go QA Automation Framework

Idiomatic **Go** QA/SDET automation framework targeting a self-contained **Gitea + PostgreSQL 16** Docker stand: strict DTO & live OpenAPI contract validation, RBAC/PAT scopes & OWASP BOLA tests, dual-layer read-only PostgreSQL verification, async `HMAC-SHA256` webhook receiver, concurrency/race testing (`-race`), and Allure reporting with automatic secret redaction.

---

## Tech Stack

- **Language & Concurrency:** Go `1.27+`, Generics, `context.Context`, `t.Parallel()`, `-race`
- **Assertions & Contracts:** `stdlib testing` + `stretchr/testify`, `go-playground/validator/v10`, `getkin/kin-openapi` (`/swagger.v1.json` → OpenAPI 3)
- **HTTP Layer:** `stdlib net/http` custom `RoundTripper` chain (auth cloning, idempotent-only `GET`/`HEAD`/`OPTIONS` retry on `502`/`503`/`504`, sanitized Allure attachments)
- **Database Verification:** `jackc/pgx/v5/pgxpool` (`pgx.ReadOnly` transactions + dedicated `gitea_ro` PostgreSQL role)
- **Quality Gate:** `golangci-lint` v2 (`bodyclose`, `noctx`, `contextcheck`, `copyloopvar`, `testifylint`, `thelper`, `tparallel`, `errorlint`, `gosec`, `staticcheck`)
- **Reporting & SUT:** `allure-framework/allure-go`, Docker Compose (`gitea/gitea:28.5.0-rootless` + `postgres:16-alpine`), cross-platform Go SUT orchestrator (`cmd/sut`)

---

## Quick Start

```bash
# 1. Copy local environment configuration
cp .env.example .env

# 2. Boot Gitea + PostgreSQL stand and bootstrap headless admin user
go run ./cmd/sut up
go run ./cmd/sut status

# 3. Run static analysis & formatting checks
golangci-lint fmt --diff
golangci-lint run ./...

# 4. Run unit, smoke, and API test suites with Go race detector
ALLURE_RESULTS_DIR="$(pwd)/allure-results" go test -race -v ./internal/... ./tests/...
```

See [docs/PROGRESS.md](docs/PROGRESS.md) for phase tracking and architectural notes.
