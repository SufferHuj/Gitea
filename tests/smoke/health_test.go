package smoke_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	allure "github.com/allure-framework/allure-go/commons/gotest"
	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/qa-go-gitea/internal/allurex"
	"github.com/SufferHuj/qa-go-gitea/internal/config"
)

func TestSmoke_GiteaHealthz(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		cfg, err := config.Load()
		require.NoError(t, err)

		httpClient := &http.Client{Timeout: cfg.GiteaHTTPTimeout}

		allurex.Step(ctx, "GET /api/healthz returns 200 OK and pass status", func(stepCtx context.Context) {
			req, reqErr := http.NewRequestWithContext(stepCtx, http.MethodGet, cfg.GiteaBaseURL+"/api/healthz", http.NoBody)
			require.NoError(t, reqErr)

			status, _, body := doRequest(t, httpClient, req)
			allurex.AttachJSON(stepCtx, "healthz-response", body)
			require.Equal(t, http.StatusOK, status)

			var payload struct {
				Status      string `json:"status"`
				Description string `json:"description"`
			}
			require.NoError(t, json.Unmarshal(body, &payload))
			assert.Equal(t, "pass", payload.Status)
			assert.NotEmpty(t, payload.Description)
		})
	},
		allure.WithEpic("SUT Infrastructure"),
		allure.WithFeature("Gitea Health & Readiness"),
		allurex.WithLayer(allurex.LayerSmoke),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}

func TestSmoke_GiteaVersionAndAdminBootstrap(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		cfg, err := config.Load()
		require.NoError(t, err)

		httpClient := &http.Client{Timeout: cfg.GiteaHTTPTimeout}

		allurex.Step(ctx, "GET /api/v1/version exposes Gitea release version", func(stepCtx context.Context) {
			req, reqErr := http.NewRequestWithContext(stepCtx, http.MethodGet, cfg.GiteaBaseURL+"/api/v1/version", http.NoBody)
			require.NoError(t, reqErr)

			status, _, body := doRequest(t, httpClient, req)
			allurex.AttachJSON(stepCtx, "version-response", body)
			require.Equal(t, http.StatusOK, status)

			var ver struct {
				Version string `json:"version"`
			}
			require.NoError(t, json.Unmarshal(body, &ver))
			assert.NotEmpty(t, ver.Version)
		})

		allurex.Step(ctx, "GET /api/v1/user authenticates bootstrapped admin user", func(stepCtx context.Context) {
			req, reqErr := http.NewRequestWithContext(stepCtx, http.MethodGet, cfg.GiteaBaseURL+"/api/v1/user", http.NoBody)
			require.NoError(t, reqErr)
			req.SetBasicAuth(cfg.GiteaAdminUser, cfg.GiteaAdminPass)

			start := time.Now()
			status, respHeaders, body := doRequest(t, httpClient, req)

			allurex.AttachHTTPExchange(stepCtx, allurex.HTTPExchangeParams{
				Name:            "admin-user-exchange",
				Method:          req.Method,
				URL:             req.URL.String(),
				RequestHeaders:  req.Header,
				StatusCode:      status,
				DurationMs:      time.Since(start).Milliseconds(),
				ResponseHeaders: respHeaders,
				ResponseBody:    body,
			})

			require.Equal(t, http.StatusOK, status)

			var userDTO struct {
				ID      int64  `json:"id"`
				Login   string `json:"login"`
				Email   string `json:"email"`
				IsAdmin bool   `json:"is_admin"`
			}
			require.NoError(t, json.Unmarshal(body, &userDTO))
			assert.Positive(t, userDTO.ID)
			assert.Equal(t, cfg.GiteaAdminUser, userDTO.Login)
			assert.Equal(t, cfg.GiteaAdminEmail, userDTO.Email)
			assert.True(t, userDTO.IsAdmin)
		})
	},
		allure.WithEpic("SUT Infrastructure"),
		allure.WithFeature("Headless Admin Bootstrap"),
		allurex.WithLayer(allurex.LayerSmoke),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}

func TestSmoke_LiveSwaggerOpenAPIConversion(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		cfg, err := config.Load()
		require.NoError(t, err)

		httpClient := &http.Client{Timeout: cfg.GiteaHTTPTimeout}

		var docV3 *openapi3.T
		allurex.Step(ctx, "Fetch /swagger.v1.json and convert Swagger 2.0 -> OpenAPI 3.0", func(stepCtx context.Context) {
			req, reqErr := http.NewRequestWithContext(stepCtx, http.MethodGet, cfg.GiteaBaseURL+"/swagger.v1.json", http.NoBody)
			require.NoError(t, reqErr)

			status, _, specBytes := doRequest(t, httpClient, req)
			require.Equal(t, http.StatusOK, status)

			var docV2 openapi2.T
			require.NoError(t, json.Unmarshal(specBytes, &docV2))
			assert.Equal(t, "/api/v1", docV2.BasePath)

			converted, convErr := openapi2conv.ToV3(&docV2)
			require.NoError(t, convErr)
			require.Greater(t, converted.Paths.Len(), 100)

			converted.Servers = openapi3.Servers{{URL: "/api/v1"}}
			docV3 = converted
		})

		allurex.Step(ctx, "Validate live GET /api/v1/version against OpenAPI router", func(stepCtx context.Context) {
			router, routerErr := gorillamux.NewRouter(docV3)
			require.NoError(t, routerErr)

			req, reqErr := http.NewRequestWithContext(stepCtx, http.MethodGet, cfg.GiteaBaseURL+"/api/v1/version", http.NoBody)
			require.NoError(t, reqErr)

			status, respHeaders, body := doRequest(t, httpClient, req)

			route, pathParams, findErr := router.FindRoute(req)
			require.NoError(t, findErr)

			input := &openapi3filter.ResponseValidationInput{
				RequestValidationInput: &openapi3filter.RequestValidationInput{
					Request:    req,
					PathParams: pathParams,
					Route:      route,
				},
				Status: status,
				Header: respHeaders,
				Body:   io.NopCloser(bytes.NewReader(body)),
			}
			require.NoError(t, openapi3filter.ValidateResponse(stepCtx, input))
		})
	},
		allure.WithEpic("SUT Infrastructure"),
		allure.WithFeature("Swagger / OpenAPI Contract Readiness"),
		allurex.WithLayer(allurex.LayerSmoke),
		allure.WithSeverity(allurex.SeverityCritical),
	)
}

func TestSmoke_PostgreSQLReadOnlySecurity(t *testing.T) {
	t.Parallel()

	allure.Wrap(t, func(a *allure.Context) {
		ctx := allurex.NewContext(t, a)
		cfg, err := config.Load()
		require.NoError(t, err)

		poolCfg, err := pgxpool.ParseConfig(cfg.PostgresReadOnlyDSN())
		require.NoError(t, err)
		poolCfg.MaxConns = 4

		pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
		require.NoError(t, err)
		t.Cleanup(func() {
			pool.Close()
		})

		allurex.Step(ctx, "Verify SELECT against public.\"user\" inside pgx.ReadOnly tx", func(stepCtx context.Context) {
			tx, txErr := pool.BeginTx(stepCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			require.NoError(t, txErr)
			defer func() {
				_ = tx.Rollback(stepCtx)
			}()

			var (
				id      int64
				login   string
				isAdmin bool
			)
			qErr := tx.QueryRow(
				stepCtx,
				`SELECT id, name, is_admin FROM public."user" WHERE lower_name = LOWER($1)`,
				cfg.GiteaAdminUser,
			).Scan(&id, &login, &isAdmin)
			require.NoError(t, qErr)
			require.NoError(t, tx.Commit(stepCtx))

			assert.Positive(t, id)
			assert.Equal(t, cfg.GiteaAdminUser, login)
			assert.True(t, isAdmin)
		})

		allurex.Step(ctx, "Verify DML mutations are blocked by read-only tx and role privileges", func(stepCtx context.Context) {
			// Layer 1: default_transaction_read_only = on rejects DELETE with SQLSTATE 25006 (read_only_sql_transaction).
			_, execErr := pool.Exec(stepCtx, `DELETE FROM public.repository WHERE id = -1`)
			require.Error(t, execErr)
			var pgErr *pgconn.PgError
			require.ErrorAs(t, execErr, &pgErr)
			assert.Equal(t, "25006", pgErr.Code)

			// Layer 2: even when a session explicitly opens BEGIN READ WRITE, role gitea_ro lacks DML privileges
			// and PostgreSQL rejects the mutation with SQLSTATE 42501 (insufficient_privilege).
			tx, txErr := pool.BeginTx(stepCtx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
			require.NoError(t, txErr)
			defer func() {
				_ = tx.Rollback(stepCtx)
			}()

			_, mutErr := tx.Exec(stepCtx, `DELETE FROM public.repository WHERE id = -1`)
			require.Error(t, mutErr)
			var mutPgErr *pgconn.PgError
			require.ErrorAs(t, mutErr, &mutPgErr)
			assert.Equal(t, "42501", mutPgErr.Code)
		})
	},
		allure.WithEpic("SUT Infrastructure"),
		allure.WithFeature("PostgreSQL Dual-Layer Read-Only Guard"),
		allurex.WithLayer(allurex.LayerSmoke),
		allure.WithSeverity(allurex.SeverityBlocker),
	)
}

func doRequest(t *testing.T, client *http.Client, req *http.Request) (int, http.Header, []byte) {
	t.Helper()
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() {
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header.Clone(), body
}
