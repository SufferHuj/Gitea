# Gitea

[![CI](https://github.com/SufferHuj/Gitea/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/SufferHuj/Gitea/actions/workflows/ci.yml)
[![Allure Report](https://img.shields.io/badge/Allure-Report-FF6C37)](https://sufferhuj.github.io/Gitea/)
[![Go](https://img.shields.io/github/go-mod/go-version/SufferHuj/Gitea?logo=go&logoColor=white)](go.mod)

**English** · [Русский](#ru)

A Go test automation framework for Gitea, a self-hosted Git platform. It tests the REST API, access control and how Gitea handles concurrent changes to repositories and issues.

The test environment runs Gitea and PostgreSQL in Docker. Tests validate API responses against the live OpenAPI schema, verify persisted changes in PostgreSQL and capture webhooks with an in-process HTTP server.

## Test suites

| Suite | What it checks |
| --- | --- |
| [Smoke](tests/smoke/) | Service health, admin access, Swagger and read-only database access |
| [API](tests/api/) | Token scopes, permissions, repositories, issues and response schemas from the running instance |
| [Workflow](tests/workflow/) | Branches, commits, review, merge and automatic issue closure |
| [Webhooks](tests/webhooks/) | Event payloads, HMAC signatures and delivery records in PostgreSQL |
| [Concurrency](tests/concurrency/) | Conflicting writes, issue counters and isolation of simultaneous webhook deliveries |

## Project structure

The API, workflow, webhook and concurrency suites select their dependencies in `TestMain`. The harness manages a temporary admin token per package. Individual tests register cleanup with `t.Cleanup`. Database checks use a read-only connection.

```text
cmd/
  sut/         Start, inspect and stop the Docker environment
  cisummary/   Build the CI summary and enrich Allure results
internal/
  harness/     Suite lifecycle and isolated fixtures
  factory/     Unique names and request data
  client/      Typed REST calls, authentication and retries
  contract/    DTO validation and live OpenAPI schemas
  db/          PostgreSQL queries for assertions
  webhook/     In-process HTTP receiver and signature checks
  allurex/     Steps and redacted attachments
  config/      Environment variables and .env loading
tests/         Integration suites
docker/        Gitea and PostgreSQL 16
```

## Quick start

Use the Go version in [go.mod](go.mod), a C compiler for `-race` and Docker with Compose v2. Run the commands from the repository root. Use a disposable instance because the tests create and delete accounts, organizations and repositories.

```sh
cp -n .env.example .env
go run ./cmd/sut up
go run ./cmd/sut status
go test -race -count=1 ./tests/smoke/...
```

In PowerShell, use `if (!(Test-Path .env)) { Copy-Item .env.example .env }` for the first step. Keep an existing `.env` if you already have one. See [configuration defaults](.env.example). For webhooks, the Gitea container must be able to reach the host via `WEBHOOK_CALLBACK_HOST`.

## Running tests

Unit tests run without Docker.

```sh
go test -race -count=1 ./cmd/... ./internal/...
```

With the environment running, execute the concurrency suite separately. It disables client retries so that each request represents one attempt.

```sh
go test -race -count=1 ./tests/smoke/... ./tests/api/... ./tests/workflow/... ./tests/webhooks/...
go test -race -count=1 ./tests/concurrency/...
go run ./cmd/sut down
```

`down` preserves volumes. `go run ./cmd/sut reset` **deletes the volumes** and starts a fresh instance.

## CI and reports

[GitHub Actions](.github/workflows/ci.yml) runs formatting checks, linters, `govulncheck` and tests with the race detector. After integration tests, CI checks for leftover data and scans Allure files for known test credentials before uploading them.

Download `allure-html-report` from the workflow run or open the [published report for main](https://sufferhuj.github.io/Gitea/).

---

<a id="ru"></a>

[English](#gitea) · **Русский**

Фреймворк на Go для автоматизированного тестирования Gitea — платформы для совместной работы с Git-репозиториями. Тесты проверяют REST API, разграничение доступа и обработку одновременных изменений в репозиториях и задачах.

Gitea и PostgreSQL запускаются в Docker. Тесты сверяют ответы API со схемой OpenAPI текущей версии Gitea, проверяют сохранённые данные в PostgreSQL и принимают вебхуки на встроенном HTTP-сервере.

## Что проверяется

| Набор | Проверки |
| --- | --- |
| [Smoke](tests/smoke/) | Доступность сервиса, вход администратора, Swagger и доступ к БД только на чтение |
| [API](tests/api/) | Права пользователей и токенов, репозитории, задачи и соответствие ответов схеме работающего стенда |
| [Workflow](tests/workflow/) | Ветки, коммиты, ревью, слияние и автоматическое закрытие задачи |
| [Webhooks](tests/webhooks/) | Содержимое событий, подписи HMAC и записи о доставке в PostgreSQL |
| [Concurrency](tests/concurrency/) | Конфликты при записи, счётчики задач и изоляция одновременных доставок вебхуков |

## Структура проекта

Наборы API, Workflow, Webhooks и Concurrency подключают нужные им компоненты в `TestMain`. Для пакета создаётся временный токен администратора. Каждый тест регистрирует очистку своих данных через `t.Cleanup`. Для проверок в БД используется подключение только на чтение.

```text
cmd/
  sut/         Запуск, проверка и остановка стенда Docker
  cisummary/   Сводка CI и метаданные для Allure
internal/
  harness/     Ресурсы пакета и изолированные тестовые данные
  factory/     Уникальные имена и данные запросов
  client/      REST-клиент, авторизация и повторные запросы
  contract/    Валидация DTO и схем OpenAPI со стенда
  db/          Запросы к PostgreSQL для проверок
  webhook/     HTTP-приёмник событий и проверка подписей
  allurex/     Шаги и маскирование данных во вложениях
  config/      Переменные окружения и загрузка .env
tests/         Интеграционные тесты
docker/        Gitea и PostgreSQL 16
```

## Быстрый старт

Понадобятся Go версии из [go.mod](go.mod), компилятор C для `-race` и Docker с Compose v2. Выполняйте команды из корня репозитория. Используйте отдельный тестовый стенд, поскольку тесты создают и удаляют пользователей, организации и репозитории.

```sh
cp -n .env.example .env
go run ./cmd/sut up
go run ./cmd/sut status
go test -race -count=1 ./tests/smoke/...
```

В PowerShell первая команда выглядит как `if (!(Test-Path .env)) { Copy-Item .env.example .env }`. Если `.env` уже есть, сохраните его. Значения по умолчанию приведены в [.env.example](.env.example). Для доставки вебхуков хост должен быть доступен из контейнера Gitea по адресу `WEBHOOK_CALLBACK_HOST`.

## Запуск тестов

Модульные тесты работают без Docker.

```sh
go test -race -count=1 ./cmd/... ./internal/...
```

На запущенном стенде выполните тесты конкурентных запросов отдельно от остальных. В этом наборе клиент отправляет каждый запрос один раз, без повторных попыток.

```sh
go test -race -count=1 ./tests/smoke/... ./tests/api/... ./tests/workflow/... ./tests/webhooks/...
go test -race -count=1 ./tests/concurrency/...
go run ./cmd/sut down
```

Команда `down` сохраняет тома. Команда `go run ./cmd/sut reset` **удаляет тома** и запускает чистый стенд.

## CI и отчёты

[GitHub Actions](.github/workflows/ci.yml) проверяет форматирование, запускает линтеры, `govulncheck` и тесты с детектором гонок. После интеграционных тестов CI проверяет, остались ли тестовые данные в БД, а перед загрузкой файлов Allure ищет в них известные тестовые пароли и секреты.

Скачайте `allure-html-report` из артефактов запуска или откройте [опубликованный отчёт для main](https://sufferhuj.github.io/Gitea/).
