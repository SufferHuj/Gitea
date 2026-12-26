# QA Go Gitea — Архитектурный журнал и прогресс по фазам

## Статус фаз

- [x] **Фаза 1:** Тулчейн (Go + GCC + Lint v2), Docker-стенд Gitea Rootless + PostgreSQL (`gitea_ro`), Каркас `allurex` и Smoke *(завершена)*
- [x] **Фаза 2:** Строгий HTTP-клиент (+ Unit-тесты), Контракты (Validator + OpenAPI), Harness и API/RBAC/BOLA-тесты *(завершена)*
- [x] **Фаза 3:** Сквозные Git-via-API бизнес-процессы и Двухуровневый Read-Only слой PostgreSQL (`pgxpool`) *(завершена)*
- [x] **Фаза 4:** Асинхронные Webhooks (In-Process Receiver `:0` + Каналы + `HMAC-SHA256` + БД) *(завершена)*
- [x] **Фаза 5:** Конкурентность, гонки и идемпотентность (`errgroup` + `-race`) *(завершена)*
- [x] **Фаза 6:** Allure Report, GitHub Actions CI + Pages и портфолио-`README.md` *(завершена)*

---

## 1. Зафиксированные версии тулчейна и инфраструктуры

| Компонент | Версия | Примечание |
|---|---|---|
| **Go** | `1.27.5` (`windows/amd64`) | Модуль `github.com/SufferHuj/Gitea` |
| **C-компилятор (Windows)** | `MinGW-w64 GCC 16.2.0` (POSIX SEH UCRT) | Обеспечивает `CGO_ENABLED=1` для полноценного `go test -race` |
| **Linter** | `golangci-lint 2.16.0` | Конфигурация `version: "2"` (`.golangci.yml`, проверки `run` и `fmt --diff`) |
| **Allure Go / CLI** | `allure-framework/allure-go/commons v1.3.1` / `Allure CLI 2.35.1` | Проверена прямая совместимость генерации HTML-отчёта |
| **Контракты и данные** | `validator/v10 v10.30.6`, `kin-openapi v0.154.0`, `gofakeit/v7 v7.20.3` | Двухуровневая валидация DTO + живой `/swagger.v1.json` |
| **Gitea SUT** | `gitea/gitea:28.5.0-rootless` | Multi-arch (`linux/amd64`, `linux/arm64`), UID 1000 (`git`), конфиг `/etc/gitea/app.ini` |
| **PostgreSQL SUT** | `postgres:16-alpine` | Multi-arch (`linux/amd64`, `linux/arm64`), healthcheck + параметризованный init-скрипт `01-readonly-role.sh` (`gitea_ro`) |

---

## 2. Результаты живой разведки стенда (Фаза 1)

### 2.1. Health, API и OpenAPI / Swagger (`/swagger.v1.json`)
- `GET /api/healthz` → `200 OK`, JSON `{"status":"pass","description":"Gitea: Git with a cup of tea","checks":{"database:ping":[...],"cache:ping":[...]}}`.
- `GET /api/v1/version` → `200 OK`, JSON `{"version":"28.5.0"}`.
- `GET /swagger.v1.json` отдаёт **Swagger 2.0** (`basePath: "/api/v1"`, **342 пути**).
- Конвертация `openapi2conv.ToV3(&docV2)` проходит без ошибок; для стабильного матчинга запросов вида `http://127.0.0.1:3000/api/v1/...` через `gorillamux.NewRouter(docV3)` необходимо нормализовать `docV3.Servers = openapi3.Servers{{URL: "/api/v1"}}`.

### 2.2. Сетевая доставка Webhooks (Docker Container → Windows Host Ephemeral Port)
- Проверена реальная асинхронная доставка события `issues` из контейнера `gitea/gitea:28.5.0-rootless` на эфемерный порт хоста `0.0.0.0:0` (`http://host.docker.internal:<port>/hooks/...`):
  - Windows Firewall не блокирует входящий запрос от Docker Desktop к тестовому процессу;
  - В Gitea 28.x настройка SSRF allowlist перенесена из `[webhook]` в `[security]`: используем `GITEA__security__ALLOWED_HOST_LIST=private,loopback,host.docker.internal`;
  - Заголовок `X-Gitea-Signature` содержит **64-символьный lowercase raw hex** (`HMAC-SHA256` по сырому телу запроса **без** префикса `sha256=`), также присутствуют `X-Gitea-Event` и `X-Gitea-Delivery` (UUID).

### 2.3. Фактическая схема таблиц и индексов PostgreSQL
- **Двухуровневая защита `gitea_ro` подтверждена:**
  1. Любой DML по умолчанию отклоняется с `SQLSTATE 25006` (`cannot execute DELETE in a read-only transaction`).
  2. Даже при попытке принудительного `SET transaction_read_only = off` / `AccessMode: pgx.ReadWrite` СУБД отклоняет мутацию с `SQLSTATE 42501` (`permission denied for table ...`).
- **Ключевые колонки целевых таблиц (`public`):**
  - `"user"` *(зарезервированное слово — экранировать кавычками!)*: `id`, `lower_name`, `name`, `email`, `passwd`, `passwd_hash_algo`, `salt`, `is_active`, `is_admin`, `prohibit_login`, `num_repos`.
  - `access_token`: `id`, `uid`, `name`, `token_hash`, `token_salt`, `token_last_eight`, `scope`, `created_unix`, `updated_unix` *(подтверждено: plaintext токен не хранится в БД)*.
  - `repository`: `id`, `owner_id`, `owner_name`, `lower_name`, `name`, `default_branch`, `num_issues`, `num_closed_issues`, `num_pulls`, `num_closed_pulls`, `is_private`, `is_empty`.
  - `branch`: `id`, `repo_id`, `name`, `commit_id`, `commit_message`, `pusher_id`, `is_deleted`.
  - `issue`: `id`, `repo_id`, `index`, `poster_id`, `name`, `content`, `is_closed`, `is_pull`, `num_comments`, `closed_unix`.
  - `pull_request`: `id`, `status`, `issue_id`, `index`, `head_repo_id`, `base_repo_id`, `head_branch`, `base_branch`, `has_merged`, `merged_commit_id`, `merger_id`, `merged_unix`.
  - `webhook`: `id`, `repo_id`, `owner_id`, `url`, `http_method`, `content_type`, `secret`, `events`, `is_active`, `type`, `last_status`.
  - `hook_task`: `id`, `hook_id`, `uuid`, `payload_content`, `event_type`, `is_delivered`, `delivered`, `is_succeed`, `request_content`, `response_content` *(HTTP-код ответа ресивера хранится в JSON-строке `response_content`, например `{"status":200,"headers":{...},"body":"..."}`)*.
- **Уникальные индексы (критично для Фазы 5 — Race & Concurrency):**
  - `public."user"`: `UQE_user_lower_name (lower_name)`, `UQE_user_name (name)`.
  - `public.repository`: `UQE_repository_s (owner_id, lower_name)`.
  - `public.branch`: `UQE_branch_s (repo_id, name)`.
  - `public.issue`: `UQE_issue_repo_index (repo_id, index)`.
  - `public.label`: **только `label_pkey (id)` — уникального индекса на `(repo_id, name)` в Gitea НЕТ!** Поэтому `Duplicate Create Race` в Фазе 5 строим на `repository` и `branch` (или `organization`/`"user"`), где уникальность строго гарантирована на уровне БД.

---

## 3. Архитектурные решения и находки Фазы 2

1. **Цепочка `RoundTripper` (`authTransport -> allureTransport -> retryTransport -> baseTransport`):**
   - `authTransport` клонирует `*http.Request` (соблюдая контракт иммутабельности `net/http`) и выставляет `token` или `Basic` до снятия Allure-снапшота, благодаря чему в отчёте видно наличие заголовка `Authorization: [REDACTED]`, но секрет никогда не утекает.
   - `retryTransport` ретраит **только идемпотентные** `GET`/`HEAD`/`OPTIONS` на транзиентных `502`/`503`/`504` и сетевых сбоях; неидемпотентные методы и `500 Internal Server Error` не ретраятся, чтобы не маскировать дефекты SUT.
2. **Нормализация `Nullable` при конвертации Swagger 2.0 → OpenAPI 3.0 (`internal/contract/openapi.go`):**
   - В Swagger 2.0 нет атрибута `nullable`, тогда как Go-сервер Gitea сериализует `nil`-слайсы и `nil`-указатели (`Issue.assignee`, `Issue.milestone`, `PayloadCommit.removed`, `PayloadCommit.verification.signer` и др.) в JSON `null`.
   - Реализован рекурсивный проход `relaxSwagger2OptionalNullability`, выставляющий `Nullable = true` только для **необязательных** (не входящих в `required`) полей объекта при полном сохранении строгой проверки типов, форматов и обязательных полей.
3. **Найденные реальные особенности и дефекты Gitea 28.5.0:**
   - В `POST /api/v1/repos/{owner}/{repo}/branches` при передаче несуществующего `old_ref_name` Gitea 28.5.0 возвращает `500 Internal Server Error` (`api/v1/repo/branch.go:225` не мапит `git.ErrNotExist` на задекларированный в Swagger `404 Not Found`).
   - `DELETE /api/v1/orgs/{org}` отклоняется с ошибкой, пока у организации остаются репозитории (`user still has ownership of repositories`); в `harness.NewIsolatedOrg` добавлена предварительная очистка репозиториев организации в `t.Cleanup`.
   - `PATCH /api/v1/repos/{owner}/{repo}/issues/{index}` в Gitea возвращает `201 Created` вместо `200 OK` — учтено в `Client.UpdateIssue`.

---

## 4. Архитектурные решения и находки Фазы 3

1. **Трёхуровневый Read-Only контур PostgreSQL (`internal/db`):**
   - **Go-слой (`ValidateReadOnlySQL`):** лексический SQL-гард до отправки запроса в сеть разрешает только `SELECT` и немодифицирующие `WITH ... SELECT`, блокируя DML/DDL, stacked queries (`;`) и data-modifying CTE (`WITH d AS (DELETE ...) SELECT ...`).
   - **Транзакционный слой (`pgx.ReadOnly`):** каждый запрос исполняется строго внутри `BEGIN READ ONLY` через `pgxpool` с лимитом `MaxConns = 4`.
   - **Уровень привилегий СУБД (`gitea_ro`):** роль имеет исключительно `GRANT SELECT` и `default_transaction_read_only = on`.
2. **Многосегментные wildcard-пути в OpenAPI-роутере (`collapseWildcardPathForRouter`):**
   - В Swagger 2.0 Gitea маршрут Contents API описан как `/repos/{owner}/{repo}/contents/{filepath}`, где Chi-роутер Gitea принимает многосегментный путь (`internal/service/handler.go`), тогда как `gorilla/mux` в `kin-openapi` матчит `{filepath}` как один сегмент. Реализована прозрачная нормализация `RawPath` для wildcard-хвостов (`/contents/`, `/raw/`, `/media/`), сохраняющая полную валидацию JSON-схемы `FileResponse`.
3. **Сверка REST API vs PostgreSQL в сквозном Git/PR-процессе:**
   - Подтверждено различие имён поля коммита слияния: `merge_commit_sha` в JSON DTO `PullRequest` против `merged_commit_id` в таблице `public.pull_request`.
   - Подтверждён запрет self-approve (`422`/`403`) при попытке автора PR заапрувить собственный PR, асинхронное обновление `public.branch` и автозакрытие связанного `Issue` по ключевому слову `Fixes #1` после `MergePullRequest`.
   - Проверено криптографическое хранение PAT в `public.access_token`: `token_hash` (с уникальной `token_salt`) никогда не содержит plaintext `sha1`, а `token_last_eight` совпадает с суффиксом выданного токена.

---

## 5. Архитектурные решения и находки Фазы 4

1. **Изолированный In-Process Webhook Receiver (`internal/webhook`):**
   - Ленивый старт на эфемерном порту `0.0.0.0:0` (`harness.WithWebhooks()`) устраняет конфликт портов при параллельном запуске нескольких тестовых бинарников (`go test ./...`).
   - Потокобезопасная маршрутизация `/hooks/<24-hex-id>` (`sync.RWMutex`), защита тела `http.MaxBytesReader` (1 MiB -> `413`), таймауты против slowloris и ожидание через `chan Delivery` + `select` с контекстным дедлайном (0 `time.Sleep`).
   - При `Unsubscribe` маршрут удаляется из карты под мьютексом без закрытия буферизованного канала — исключает `panic: send on closed channel` при конкурентных in-flight доставках под `-race`.
2. **Криптографическая проверка `X-Gitea-Signature` (`signature.go`):**
   - Строгая валидация 64-символьного lowercase raw-hex формата Gitea (без префикса `sha256=`), декодирование в байты и сравнение в константное время через `hmac.Equal`.
3. **Детерминированная проверка фильтрации событий (Sentinel Pattern), `TriggerRepoHookTest` и отказов `500`:**
   - Покрыты события `issues`, `push`, `pull_request` и ручной тестовый триггер `POST /repos/{owner}/{repo}/hooks/{id}/tests` (`TriggerRepoHookTest`).
   - Вместо хрупких `time.Sleep`/`time.After` на отсутствие события используется sentinel-паттерн: сначала триггерится отфильтрованный `push`, следом — подписанный `issues`; проверяется, что в канал и в таблицу `public.hook_task` поступила ровно 1 запись `issues` (0 записей `push`).
   - Для всех сценариев сверяются обе таблицы PostgreSQL: `public.hook_task` (`event_type`, `is_delivered`, `is_succeed`, JSON `response_content`) и `public.webhook` (`last_status = 1` при `200 OK` и `last_status = 2` при `500 Internal Server Error`).

---

## 6. Архитектурные решения и находки Фазы 5 (`tests/concurrency`)

1. **Потокобезопасная барьерная оркестрация (`errgroup` + `readyWg` + `close(startCh)` + `WithNoRetry()`):**
   - Весь пакет `tests/concurrency` инициализируется с `harness.WithNoRetry()` и дополнительно клонирует клиентов с `client.WithNoRetry()`, исключая скрытые HTTP-повторы при замерах гонок.
   - Внутри дочерних горутин `errgroup` никогда не вызываются `require.*`/`t.FailNow()` (соблюдение контракта `testing.T` и `testifylint`): результаты каждого воркера пишутся в предвыделенный слот `results[idx]` без lock-контеншена, а HTTP-спам подавляется через `allurex.WithoutHTTPAttachments(ctx)` с прикреплением единого агрегированного JSON-отчёта (`status_histogram`, тайминги, счётчики TOCTOU, сверка с БД).
2. **Атомарность аллокации `issue_index` и изоляция Webhook Fan-Out под нагрузкой:**
   - **Parallel Issue Burst (15 горутин):** все 15 конкурентных `POST /issues` завершаются с `201 Created`, формируя строго непрерывную последовательность `1..15` без пропусков и дубликатов как в REST API, так и в `public.issue (repo_id, index)` и денормализованном счётчике `public.repository.num_issues == 15`.
   - **Parallel Webhook Fan-Out (8 горутин / 8 репозиториев / 8 секретов):** одновременная отправка событий на мультиплексированный `webhook.Server` подтверждает `0` cross-talk между каналами, валидность индивидуальных `HMAC-SHA256` подписей (и отклонение подписи соседним секретом), `0` потерянных доставок и корректную запись `hook_task` + `webhook.last_status = 1`.
3. **Четыре реальных TOCTOU-дефекта HTTP-слоя Gitea 28.5.0 при 100% сохранности ACID-инвариантов PostgreSQL и Git:**
   - При одновременном старте горутин по закрытию `startCh` запросы успевают пройти неатомарные pre-check проверки Gitea до коммита победившей транзакции; уровень хранения (PostgreSQL / Git ref lock) надёжно блокирует порчу данных, но контроллеры Gitea 28.5.0 не мапят ошибки конкурентного отказа в `409`/`404`, отдавая `500 Internal Server Error` внутри окна гонки (тогда как повторный вызов сразу после завершения гонки детерминированно возвращает `409` / `404` / идемпотентный `201`):
     1. `POST /api/v1/user/repos` (`routers/api/v1/repo/repo.go:257`): нарушение уникального индекса `UQE_repository_s (SQLSTATE 23505)` → строго `1 × 201 Created` и `COUNT(*) = 1` в `public.repository`, post-race вызов → `409 Conflict`.
     2. `POST /api/v1/repos/{owner}/{repo}/branches` (`routers/api/v1/repo/branch.go:258`): отказ атомарной блокировки Git ref (`PushRejected: cannot lock ref ... reference already exists`) → строго `1 × 201 Created` и `COUNT(*) = 1` в `public.branch`, post-race вызов → `409 Conflict`.
     3. `PATCH /api/v1/repos/{owner}/{repo}/issues/{index}` с `{"state":"closed"}` (`routers/api/v1/repo/issue.go:961`): оптимистичный SQL-гард `WHERE is_closed = false` возвращает `ErrIssueAlreadyChanged ("the issue is already changed")`, предотвращая двойной инкремент `public.repository.num_closed_issues == 1`, post-race вызов → идемпотентный `201 Created (state="closed")`.
     4. `DELETE /api/v1/repos/{owner}/{repo}` (`routers/api/v1/repo/repo.go:1162`): запросы, прошедшие `RepoAssignment` middleware до удаления строки победителем, получают немапленный `ErrRepoNotExist` → строго `1 × 204 No Content` и `COUNT(*) = 0` в `public.repository`, post-race вызов → `404 Not Found`.

---

## 7. Архитектурные решения Фазы 6 (`cmd/cisummary`, CI/CD и Allure GitHub Pages)

1. **Агрегатор `cmd/cisummary` (+ unit-тесты `cmd/cisummary/main_test.go`):**
   - Парсит один или несколько потоков `go test -json` с буфером `4 MiB` на строку и дедупликацией родительских `t.Run`-контейнеров (считаются только листовые тест-кейсы, совпадая с метриками Allure).
   - Публикует в `GITHUB_STEP_SUMMARY` сводную Markdown-таблицу по пакетам, упавшим тестам и топ-5 самым долгим тестам, а также обогащает `allure-results/` файлами `environment.properties`, `categories.json` (5 доменных категорий) и `executor.json` со ссылками на CI run и GitHub Pages.
2. **Четырёхстадийный пайплайн `.github/workflows/ci.yml`:**
   - `quality-gate`: установка `golangci-lint v2.16.0` с проверкой SHA-256, `fmt --diff`, `run ./...`, `govulncheck` и unit-тесты (`./cmd/cisummary/... ./internal/...`) под `-race`.
   - `e2e-suite`: подъём стенда через `go run ./cmd/sut up`, двухэтапный прогон (`smoke/api/workflow/webhooks` параллельно + `concurrency` изолированно) с единым `ALLURE_RESULTS_DIR`, после чего автоматические CI-гарды проверяют **0 утечек секретов** в артефактах Allure и **0 остаточных записей** в PostgreSQL.
   - `build-allure-report` и `deploy-allure-pages`: загрузка Allure CLI `2.35.1` с проверкой SHA-256, подтягивание `history/*.json` с опубликованного GitHub Pages для сохранения графиков трендов и защищённый деплой отчёта только из ветки `main`.
3. **Финальная полировка по итогам сквозного ревью проекта:**
   - Все GitHub Actions экшены в `.github/workflows/ci.yml` переведены на актуальные Node 24-совместимые мажорные теги (`checkout@v7`, `setup-go@v7`, `setup-java@v6`, `upload-artifact@v7`, `download-artifact@v8`, `upload-pages-artifact@v5`, `configure-pages@v6`, `deploy-pages@v5`), добавлен `outputs.allure_ready` для чистого пропуска `build-allure-report` при срабатывании `secret-audit`.
   - В `internal/client` добавлен защитный лимит чтения ответа (`WithMaxResponseBytes`, по умолчанию `16 MiB`) с unit-тестом; удалена неиспользуемая поверхность API (`FetchOpenAPI`, `Client.BaseURL`/`OpenAPI`, `AttachText`); дедуплицирована OpenAPI-проверка в `tests/smoke`.
   - Добавлены unit-тесты `cmd/sut/main_test.go`, а в E2E покрыты `UpdateFileFromBytes` (optimistic blob SHA + отказ на устаревшем SHA), `ListAccessTokens`/`GetUser`/`DeleteAccessToken` (`401` + `pgx.ErrNoRows` в `public.access_token`) и `DeleteRepoHook` (`204` по OpenAPI).
