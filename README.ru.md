# Gitea — Backend-First Go QA Automation Framework

[English](README.md) | **Русский**

[![CI Quality Gate](https://github.com/SufferHuj/Gitea/actions/workflows/ci.yml/badge.svg)](https://github.com/SufferHuj/Gitea/actions/workflows/ci.yml)
[![Live Allure Report](https://img.shields.io/badge/Allure_Report-GitHub_Pages-2ea44f?logo=qameta)](https://sufferhuj.github.io/Gitea/)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go)](go.mod)
[![Race Detector](https://img.shields.io/badge/Go_Race_Detector-enabled-success)](.github/workflows/ci.yml)
[![SUT](https://img.shields.io/badge/SUT-Gitea_28.5_Rootless_%2B_PostgreSQL_16-609926?logo=gitea)](docker/docker-compose.gitea.yml)

Идиоматичный **Go**-фреймворк для автоматизации backend-тестирования на базе автономного Docker-стенда **Gitea + PostgreSQL 16**. Построен вокруг **backend-first проверок**: двухуровневая контрактная валидация REST API (DTO-теги + живой OpenAPI 3 из `/swagger.v1.json`), матрица прав RBAC/PAT-скоупов и защита от OWASP BOLA, трёхуровневый read-only слой PostgreSQL, асинхронная проверка `HMAC-SHA256` вебхуков через Go-каналы, барьерные тесты гонок и TOCTOU под `go test -race`, а также отчёт Allure на GitHub Pages с автоматической редакцией секретов.

> **Фактические метрики живого CI (`ubuntu-latest`, `CGO_ENABLED=1 -race`):** `120` листовых тестов (`68` unit + `52` E2E), `~59s` полный цикл Docker SUT + E2E + Concurrency, `0` замечаний по 21 линтеру и `govulncheck`, `0` утечек секретов в артефактах Allure, `0` остаточных строк в PostgreSQL — интерактивный отчёт с историей трендов доступен на **[sufferhuj.github.io/Gitea](https://sufferhuj.github.io/Gitea/)**.

---

## Обзор архитектуры

```mermaid
flowchart TB
    subgraph Runner["Go Test Runner (CGO_ENABLED=1 go test -race, t.Parallel, errgroup)"]
        Suites["Тест-сьюты: smoke | api | workflow | webhooks | concurrency"]
        Harness["internal/harness (Эфемерный Admin PAT, t.Cleanup без отмены)"]
    end

    subgraph Core["Слои транспорта и верификации"]
        Client["internal/client (auth -> allure -> idempotent-retry -> net/http)"]
        Contract["internal/contract (validator/v10 + Swagger 2.0 -> OpenAPI 3.0)"]
        DBLayer["internal/db (Лексический SQL-сканер + pgx.ReadOnly + MaxConns=4)"]
        WebhookSrv["internal/webhook (Эфемерный :0 Mux + chan Delivery + HMAC-SHA256)"]
        AllureX["internal/allurex + cmd/cisummary (Рекурсивная редакция секретов)"]
    end

    subgraph Stand["Автономный Docker-стенд (cmd/sut up | status | reset | down)"]
        Gitea["gitea/gitea:28.5.0-rootless (:3000 REST API и фоновые воркеры)"]
        Postgres["postgres:16-alpine (:5432 Роль gitea_ro: только SELECT)"]
    end

    Suites --> Harness
    Harness --> Client
    Harness --> DBLayer
    Harness --> WebhookSrv
    Client --> Contract
    Client --> AllureX
    WebhookSrv --> AllureX
    Client -->|"REST / Base64 Git API"| Gitea
    Gitea -->|"Асинхронный POST /hooks/{id} (host.docker.internal)"| WebhookSrv
    Gitea -->|"Read/Write ORM"| Postgres
    DBLayer -->|"BEGIN READ ONLY (gitea_ro)"| Postgres
```

Граф внутренних пакетов — строгий **DAG** без циклических импортов: листовые пакеты (`internal/allurex`, `internal/config`, `internal/contract`, `internal/db`, `cmd/cisummary`) не имеют внутренних зависимостей, `internal/harness` является единственным composition root, а все `tests/*` работают как внешние black-box пакеты `package *_test`.

---

## Ключевые инженерные решения

- **Ноль статических токенов и гарантированный teardown в Go 1.24+ (`internal/harness`):**
  `TestMain` выпускает короткоживущий Admin PAT через HTTP Basic Auth при старте сьюта и отзывает его в `Harness.Close()`. Каждый тест создаёт изолированных пользователей, организации, репозитории и PAT (`testdata.UniqueSlug` на `crypto/rand` + `atomic.Uint64`) и очищает их с `?purge=true` через отдельный `context.Background()` с таймаутом (так как `t.Context()` уже отменён в момент вызова `t.Cleanup`).
- **Композитная цепочка `http.RoundTripper` (`internal/client`):**
  `authTransport -> allureTransport -> retryTransport -> baseTransport`. `authTransport` клонирует `*http.Request` до изменения заголовков; `retryTransport` повторяет **только идемпотентные** `GET`/`HEAD`/`OPTIONS` при транзиентных `502`/`503`/`504` или сетевых сбоях — никогда `POST`/`PUT`/`PATCH`/`DELETE` и не `500`, чтобы не маскировать дефекты SUT. Чтение ответа защищено лимитом `16 MiB` (`WithMaxResponseBytes`).
- **Двухуровневая контрактная валидация (`internal/contract`):**
  1. Обобщённый `client.DoJSON[T]` отклоняет пустые тела и проверяет DTO-инварианты через `go-playground/validator/v10` (включая кастомный тег `hexcolor6`).
  2. Живой `/swagger.v1.json` (342 пути) загружается из Gitea, конвертируется в OpenAPI 3.0 через `kin-openapi`, нормализуется под nullable необязательных полей Swagger 2.0 и многосегментные маршруты `/contents/{filepath}`, после чего проверяет реальные HTTP-ответы.
- **Трёхуровневая read-only защита PostgreSQL (`internal/db`):**
  1. **Go-сканер SQL (`ValidateReadOnlySQL`):** декомпозированный `sqlScanner` блокирует любые не-`SELECT` запросы, stacked queries (`;`), `SELECT INTO`, `FOR UPDATE` и модифицирующие CTE (`WITH d AS (DELETE ...) SELECT ...`) до отправки в сеть.
  2. **Транзакционный слой:** каждый запрос выполняется в `pgx.TxOptions{AccessMode: pgx.ReadOnly}` поверх ограниченного `pgxpool` (`MaxConns = 4`).
  3. **Уровень привилегий СУБД:** параметризованный init-скрипт создаёт роль `gitea_ro` с `default_transaction_read_only = on` и правами исключительно `SELECT` (проверяется в smoke-тестах по `SQLSTATE 25006` и `SQLSTATE 42501`).
- **Детерминированные асинхронные вебхуки без `time.Sleep` (`internal/webhook`):**
  In-process HTTP-сервер слушает `0.0.0.0:0` и мультиплексирует маршруты `/hooks/<24-hex-token>` в изолированные буферизованные каналы `chan Delivery`, ожидаемые через `select` + `context.WithTimeout`. Подпись `X-Gitea-Signature` проверяется как 64-символьный lowercase raw-hex `HMAC-SHA256` через константный `hmac.Equal`. Фильтрация неподписанных событий доказывается детерминированно через **Sentinel Pattern** + аудит `public.hook_task`.
- **Рекурсивная редакция секретов (`internal/allurex`):**
  Потокобезопасные вложения Allure рекурсивно маскируют заголовки `Authorization`/`Cookie`, пароли в URL `user:pass@host`, inline-паттерны `Bearer`/`Basic`/`token` и чувствительные JSON-ключи (`sha1`, `secret`, `password`, `token`, `token_hash`, `token_salt`) с сохранением точности `int64` через `json.Number`. Контролируется в CI автоматическим сканом `allure-results/` до публикации любых артефактов.
- **Строгий стандарт чистоты кода Go 1.27 (`.golangci.yml`):**
  На каждом пуше проверяется **21 линтер** (`bodyclose`, `contextcheck`, `copyloopvar`, `errcheck`, `errorlint`, `gocritic`, `gocyclo`, `gosec`, `modernize`, `nilerr`, `noctx`, `nolintlint`, `perfsprint`, `revive`, `staticcheck`, `testifylint`, `thelper`, `tparallel`, `unconvert`, `unparam`, `usestdlibvars`) с идиомами Go 1.26+ (`errors.AsType[T]`, `new(expr)`, `strings.CutPrefix`, `maps.Copy`, `sync.OnceValue`).

---

## Реальные дефекты Gitea 28.5.0, найденные фреймворком

Фреймворк выявил **5 реальных серверных дефектов** в `gitea/gitea:28.5.0-rootless` (подробно с точными координатами в исходниках Gitea — в [`docs/PROGRESS.md`](docs/PROGRESS.md)):

| Область | Эндпоинт | Триггер | Поведение Gitea 28.5.0 и причина | ACID-инвариант хранилища |
|---|---|---|---|---|
| **Контракт OpenAPI** | `POST /api/v1/repos/{owner}/{repo}/branches` | Несуществующий `old_ref_name` | Возвращает `500` вместо объявленного в Swagger `404` (`routers/api/v1/repo/branch.go:225` не мапит `git.ErrNotExist`) | Фантомная ветка не создаётся |
| **TOCTOU-гонка** | `POST /api/v1/user/repos` | 10 горутин за барьером создают один репозиторий | 1 победитель получает `201`; проигравшие попадают на `UQE_repository_s (SQLSTATE 23505)` и получают немапленный `500` (`repo.go:257`); post-race запрос → `409` | **100% сохранён** (`COUNT(*) = 1` в `public.repository`) |
| **TOCTOU-гонка** | `POST /api/v1/repos/{owner}/{repo}/branches` | 10 горутин за барьером создают одну ветку | 1 победитель получает `201`; 9 проигравших упираются в Git ref lock (`PushRejected: reference already exists`) и получают `500` (`branch.go:258`); post-race → `409` | **100% сохранён** (`COUNT(*) = 1` в `public.branch`) |
| **TOCTOU-гонка** | `PATCH /api/v1/repos/{owner}/{repo}/issues/{index}` | 8 горутин одновременно закрывают Issue #1 | Оптимистичный гард `WHERE is_closed = false` возвращает `ErrIssueAlreadyChanged` как `500` (`issue.go:961`); post-race → идемпотентный `201` | **100% сохранён** (`num_closed_issues = 1`, без двойного инкремента) |
| **TOCTOU-гонка** | `DELETE /api/v1/repos/{owner}/{repo}` | 8 горутин за барьером удаляют один репозиторий | 1 победитель получает `204`; 7 запросов после middleware `RepoAssignment` получают немапленный `ErrRepoNotExist` (`500` на `repo.go:1162`); post-race → `404` | **100% сохранён** (`COUNT(*) = 0` в `public.repository`) |

---

## Структура репозитория

```text
.
├── .github/workflows/ci.yml          # 4-стадийный CI гейт + публикация Allure на GitHub Pages (Node 24)
├── cmd/
│   ├── cisummary/                    # Модульный CLI: main.go, parser.go, markdown.go, allure.go + unit-тесты
│   └── sut/                          # Кроссплатформенный оркестратор Docker Compose + unit-тесты
├── docker/
│   ├── docker-compose.gitea.yml      # Gitea 28.5.0-rootless + PostgreSQL 16-alpine с healthchecks
│   └── postgres-init/                # Параметризованный init-скрипт роли `gitea_ro` (только SELECT)
├── docs/
│   └── PROGRESS.md                   # Журнал разработки, схема БД и находки по Gitea 28.5.0
├── internal/
│   ├── allurex/                      # Потокобезопасный мост Allure и рекурсивная редакция секретов
│   ├── client/                       # Типизированный REST-клиент Gitea + RoundTripper middleware
│   ├── config/                       # Потокобезопасный загрузчик env/.env и RFC 3986 DSN-билдер
│   ├── contract/                     # Синглтон validator/v10 + Swagger 2.0 -> OpenAPI 3 верификатор
│   ├── db/                           # Read-only pgxpool, модульный SQL-сканер и типизированные запросы
│   ├── harness/                      # Инициализация сьюта, эфемерный Admin PAT и изолированный cleanup
│   ├── testdata/                     # Потокобезопасные фабрики данных (gofakeit/v7 + crypto/rand)
│   └── webhook/                      # Эфемерный `:0` HTTP-ресивер и HMAC-SHA256 верификатор
└── tests/
    ├── smoke/                        # Healthz, bootstrap админа, живой Swagger и read-only гард PostgreSQL
    ├── api/                          # Границы auth, PAT-скоупы, матрица RBAC, OWASP BOLA и OpenAPI
    ├── workflow/                     # Многопользовательский Git-via-API PR-цикл и крипто-аудит БД
    ├── webhooks/                     # Асинхронные issues/push/PR/test вебхуки, Sentinel-фильтр и 500-аудит
    └── concurrency/                  # Барьерные гонки, burst 1..15 issue и 8-канальный fan-out
```

---

## Матрица покрытия тестов

| Уровень | Пакет | Что проверяется |
|---|---|---|
| **Unit** | `internal/...`, `cmd/...` | Экранирование DSN/конфига, retry/auth/лимит ответа 16 MiB и `APIError.Error()`, nullable/wildcard-роутинг OpenAPI, модульный лексический SQL-сканер, lowercase `HMAC-SHA256`, переполнение буфера вебхуков и редакция/усечение Allure, пробы `cmd/sut`, агрегация `cmd/cisummary` |
| **Smoke** | `tests/smoke` | `/api/healthz`, `/api/v1/version`, готовность Basic Auth админа, конвертация `/swagger.v1.json` → OpenAPI 3, двухуровневый запрет записи для `gitea_ro` (`SQLSTATE 25006` и `42501`) |
| **API и Security** | `tests/api` | Анонимный/невалидный доступ (`401`), границы скоупов PAT (`read:issue` против `write:repository`), RBAC коллабораторов и команд (`read`/`write`), OWASP API1:2023 BOLA anti-enumeration (`404` на приватные репо/хуки), CRUD + негативные `400`/`404`/`409`/`422`, 8 живых групп OpenAPI (вкл. `DELETE` хука `204`) |
| **E2E Workflow + DB** | `tests/workflow` | Жизненный цикл двух пользователей (`Org -> Team -> Repo -> Issue #1 -> Branch -> Base64 Create и optimistic SHA Update (+ отказ на устаревшем SHA) -> PR -> Запрет self-approve -> Approve ревьюера -> Merge + удаление ветки -> Автозакрытие Issue #1`) + аудит солёных хешей PAT/пароля и мгновенного отзыва токена (`401` + удаление строки в БД) |
| **Асинхронные Webhooks** | `tests/webhooks` | Реальная доставка Docker → хост (`0.0.0.0:0`) для `issues`, `push`, `pull_request` и `POST /hooks/{id}/tests`; константный `HMAC-SHA256`; Sentinel-фильтрация без `time.Sleep`; аудит отказов `500` в `public.hook_task` и `public.webhook.last_status` |
| **Конкурентность** | `tests/concurrency` | Барьер `errgroup` + `readyWg` с `WithNoRetry()`: гонки создания репо/ветки, burst из 15 issue (непрерывные `issue_index 1..15`), fan-out 8 вебхуков (`0` cross-talk), конкурентное закрытие issue (`num_closed_issues == 1`), гонка удаления репо |

---

## Быстрый старт

### Требования
- **Go `1.27+`** и C-компилятор (`gcc` на Linux/macOS, **MinGW-w64 GCC** на Windows) для `CGO_ENABLED=1 go test -race`
- **Docker** и **Docker Compose v2**
- **`golangci-lint` v2** (`v2.16.0+`) и **Allure CLI** (`2.35.1+`, опционально для локального HTML-отчёта)

### Linux / macOS (Bash)

```bash
# 1. Инициализация .env и запуск стенда Gitea + PostgreSQL 16
cp .env.example .env
go run ./cmd/sut up
go run ./cmd/sut status

# 2. Статический анализ, проверка форматирования и уязвимостей
golangci-lint fmt --diff
golangci-lint run ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...

# 3. Прогон unit + E2E + concurrency сьютов под -race с общим ALLURE_RESULTS_DIR
export ALLURE_RESULTS_DIR="$(pwd)/allure-results"
mkdir -p "${ALLURE_RESULTS_DIR}" test-logs
CGO_ENABLED=1 go test -race -count=1 ./cmd/... ./internal/...
CGO_ENABLED=1 go test -race -count=1 -json ./tests/smoke/... ./tests/api/... ./tests/workflow/... ./tests/webhooks/... | tee test-logs/e2e-core.jsonl
CGO_ENABLED=1 go test -race -count=1 -json ./tests/concurrency/... | tee test-logs/e2e-concurrency.jsonl

# 4. Обогащение метаданных Allure, сводка и генерация HTML-отчёта
go run ./cmd/cisummary -results-dir "${ALLURE_RESULTS_DIR}" test-logs/e2e-core.jsonl test-logs/e2e-concurrency.jsonl
allure generate "${ALLURE_RESULTS_DIR}" -o allure-report --clean

# 5. Остановка контейнеров (`reset` полностью очищает volumes)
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

## CI/CD пайплайн (`.github/workflows/ci.yml`)

```mermaid
flowchart LR
    Q["1. quality-gate: golangci-lint v2 (fmt + run), govulncheck, unit tests (-race)"]
    E["2. e2e-suite: cmd/sut up -> parallel E2E + isolated concurrency (-race) -> secret & DB gates"]
    B["3. build-allure-report: SHA-256 Allure CLI 2.35.1 + Pages trend history restore"]
    D["4. deploy-allure-pages: main-only GitHub Pages deploy"]

    Q --> E --> B --> D
```

1. **`quality-gate`:** проверяет SHA-256 бинарника `golangci-lint v2.16.0`, прогоняет `fmt --diff` и `run ./...` по 21 линтеру, `govulncheck`, unit-тесты `./cmd/... ./internal/...` под `-race` и публикует сводку в `GITHUB_STEP_SUMMARY`.
2. **`e2e-suite`:** поднимает Docker-стенд через `cmd/sut up`, параллельно прогоняет функциональные/контрактные/workflow/webhook сьюты и отдельно изолированный `tests/concurrency` под `-race`, обогащает `allure-results/` через `cmd/cisummary` и блокирует сборку при **любой утечке секретов (с удалением артефактов)** или **остаточных сущностях в PostgreSQL**.
3. **`build-allure-report`:** запускается только при `outputs.allure_ready == 'true'`; проверяет SHA-256 Allure CLI `2.35.1`, восстанавливает валидные `history/*.json` с живого GitHub Pages для трендов и собирает HTML-отчёт.
4. **`deploy-allure-pages`:** публикует интерактивный Allure Report на **https://sufferhuj.github.io/Gitea/** только для пушей в `main` с сериализованным `concurrency` и Node 24-экшенами.
