// Package harness bootstraps suite-level test dependencies (ephemeral Admin PAT, OpenAPI spec,
// read-only PostgreSQL pool, webhook receiver) and provides isolated per-test fixture cleanup.
package harness

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/allurex"
	"github.com/SufferHuj/Gitea/internal/client"
	"github.com/SufferHuj/Gitea/internal/config"
	"github.com/SufferHuj/Gitea/internal/contract"
	"github.com/SufferHuj/Gitea/internal/db"
	"github.com/SufferHuj/Gitea/internal/factory"
	"github.com/SufferHuj/Gitea/internal/webhook"
)

type options struct {
	loadOpenAPI  bool
	withDB       bool
	withWebhooks bool
	noRetry      bool
}

// Option configures optional resources initialized by Harness in TestMain.
type Option func(*options)

// WithOpenAPI fetches and converts Gitea's live `/swagger.v1.json` specification once for the test binary.
func WithOpenAPI() Option {
	return func(o *options) {
		o.loadOpenAPI = true
	}
}

// WithDB opens a bounded read-only PostgreSQL verification store (`gitea_ro` + `pgx.ReadOnly`).
func WithDB() Option {
	return func(o *options) {
		o.withDB = true
	}
}

// WithWebhooks starts the lazy in-process HTTP webhook receiver on an ephemeral port (`0.0.0.0:0`).
func WithWebhooks() Option {
	return func(o *options) {
		o.withWebhooks = true
	}
}

// WithNoRetry disables automatic HTTP GET retries on all clients minted by the Harness.
func WithNoRetry() Option {
	return func(o *options) {
		o.noRetry = true
	}
}

// IsolatedUser bundles a per-test provisioned Gitea account, its PAT, and pre-configured API clients.
type IsolatedUser struct {
	User        client.User
	Username    string
	Email       string
	Password    string
	Token       client.AccessToken
	Client      *client.Client
	BasicClient *client.Client
}

// Harness manages shared package-level test dependencies initialized in TestMain
// and provides isolated per-test fixtures with guaranteed non-canceled t.Cleanup teardown.
type Harness struct {
	Config           config.Config
	OpenAPI          *contract.OpenAPISpec
	DB               *db.Store
	Webhooks         *webhook.Server
	AdminClient      *client.Client
	AdminBasicClient *client.Client
	AnonClient       *client.Client

	adminToken string
}

// Run owns setup and teardown for one package. A cleanup error fails the package
// even if all test functions passed.
func (h *Harness) Run(m *testing.M, opts ...Option) (code int) {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	defer func() {
		if err := h.close(); err != nil {
			fmt.Fprintf(os.Stderr, "harness cleanup: %v\n", err)
			code = 1
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	err = h.setup(ctx, cfg, opts...)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "harness setup: %v\n", err)
		return 1
	}
	return m.Run()
}

func (h *Harness) setup(ctx context.Context, cfg config.Config, opts ...Option) error {
	h.Config = cfg
	var cfgOpts options
	for _, opt := range opts {
		if opt != nil {
			opt(&cfgOpts)
		}
	}

	baseClientOpts := []client.Option{
		client.WithTimeout(cfg.GiteaHTTPTimeout),
	}
	if cfgOpts.noRetry {
		baseClientOpts = append(baseClientOpts, client.WithNoRetry())
	}

	h.AnonClient = client.New(cfg.GiteaBaseURL, baseClientOpts...)
	quietCtx := allurex.WithoutHTTPAttachments(ctx)

	var err error
	if cfgOpts.loadOpenAPI {
		// Fetch `/swagger.v1.json` through anonClient so transient 502/503 responses during
		// cold container startup benefit from retryTransport.
		swaggerRaw, swaggerErr := h.AnonClient.DoEmpty(quietCtx, http.MethodGet, "/swagger.v1.json", nil, nil, http.StatusOK)
		if swaggerErr != nil {
			return fmt.Errorf("fetch live swagger spec: %w", swaggerErr)
		}
		h.OpenAPI, err = contract.LoadOpenAPIFromSwagger2(swaggerRaw.Body)
		if err != nil {
			return fmt.Errorf("parse live openapi spec: %w", err)
		}
	}

	if cfgOpts.withDB {
		h.DB, err = db.NewStore(ctx, cfg.PostgresReadOnlyDSN(), 4)
		if err != nil {
			return fmt.Errorf("init read-only postgres store: %w", err)
		}
	}

	if cfgOpts.withWebhooks {
		h.Webhooks, err = webhook.NewServer(ctx, cfg.WebhookBindAddr, cfg.WebhookCallbackHost)
		if err != nil {
			return fmt.Errorf("start in-process webhook server: %w", err)
		}
	}

	h.AdminBasicClient = h.AnonClient.Clone(client.WithBasicAuth(cfg.GiteaAdminUser, cfg.GiteaAdminPass))
	name := factory.UniqueSlug("ephemeral-admin")
	tok, raw, err := h.AdminBasicClient.CreateAccessToken(quietCtx, cfg.GiteaAdminUser, client.CreateTokenRequest{
		Name:   name,
		Scopes: []string{"all"},
	})
	// A 201 confirms creation even if decoding or DTO validation then fails.
	if created(raw) {
		h.adminToken = name
	}
	if err != nil {
		return fmt.Errorf("mint ephemeral admin PAT: %w", err)
	}
	h.adminToken = strconv.FormatInt(tok.ID, 10)
	if tok.SHA1 == "" {
		return errors.New("mint ephemeral admin PAT: missing token value")
	}
	h.AdminClient = h.AnonClient.Clone(client.WithToken(tok.SHA1))
	return nil
}

func created(raw *client.RawResponse) bool {
	return raw != nil && raw.StatusCode == http.StatusCreated
}

func (h *Harness) close() error {
	var cleanupErr error
	if h.Webhooks != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := h.Webhooks.Close(ctx); err != nil {
			cleanupErr = fmt.Errorf("shutdown webhook receiver: %w", err)
		}
		cancel()
	}
	if h.DB != nil {
		h.DB.Close()
	}
	if h.adminToken != "" {
		ctx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 10*time.Second)
		defer cancel()
		if _, err := h.AdminBasicClient.DeleteAccessToken(ctx, h.Config.GiteaAdminUser, h.adminToken); err != nil && !client.IsStatus(err, http.StatusNotFound) {
			return errors.Join(cleanupErr, fmt.Errorf("revoke ephemeral admin PAT: %w", err))
		}
	}
	return cleanupErr
}

// NewIsolatedUser creates a dedicated Gitea user and Personal Access Token with the requested scopes
// (defaulting to `["all"]`), and registers a cascade `?purge=true` teardown on a non-canceled background context.
func (h *Harness) NewIsolatedUser(t *testing.T, prefix string, scopes ...string) IsolatedUser {
	t.Helper()

	if len(scopes) == 0 {
		scopes = []string{"all"}
	}

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	req, password := factory.NewUserRequest(prefix)

	createdUser, raw, err := h.AdminClient.AdminCreateUser(setupCtx, req)
	if created(raw) {
		// IMPORTANT (Go 1.24+): t.Context() is already canceled when t.Cleanup callbacks run.
		// Always derive cleanup contexts from context.Background() with an explicit timeout.
		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 15*time.Second)
			defer cancel()
			if _, delErr := h.AdminClient.AdminDeleteUser(cleanCtx, req.Username, true); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
				t.Errorf("harness cleanup: delete isolated user %q: %v", req.Username, delErr)
			}
		})
	}
	require.NoError(t, err, "provision isolated user %q", req.Username)

	basicClient := h.AnonClient.Clone(client.WithBasicAuth(createdUser.Login, password))
	tok, _, err := basicClient.CreateAccessToken(setupCtx, createdUser.Login, client.CreateTokenRequest{
		Name:   factory.UniqueSlug("pat"),
		Scopes: scopes,
	})
	require.NoError(t, err, "create PAT for isolated user %q", createdUser.Login)
	require.NotEmpty(t, tok.SHA1, "Gitea must return plaintext PAT sha1 upon token creation")

	tokenClient := h.AnonClient.Clone(client.WithToken(tok.SHA1))

	return IsolatedUser{
		User:        createdUser,
		Username:    createdUser.Login,
		Email:       createdUser.Email,
		Password:    password,
		Token:       tok,
		Client:      tokenClient,
		BasicClient: basicClient,
	}
}

// NewIsolatedRepo provisions a repository owned by owner and schedules cleanup.
func (h *Harness) NewIsolatedRepo(
	t *testing.T,
	owner IsolatedUser,
	prefix string,
	private, autoInit bool,
) client.Repository {
	t.Helper()

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	repoReq := factory.NewRepoRequest(prefix, private, autoInit)

	repo, raw, err := owner.Client.CreateUserRepo(setupCtx, repoReq)
	if created(raw) {
		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 10*time.Second)
			defer cancel()
			if _, delErr := h.AdminClient.DeleteRepo(cleanCtx, owner.Username, repoReq.Name); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
				t.Errorf("harness cleanup: delete isolated repo %s/%s: %v", owner.Username, repoReq.Name, delErr)
			}
		})
	}
	require.NoError(t, err, "provision isolated repo %q for %q", repoReq.Name, owner.Username)

	return repo
}

// NewIsolatedOrg provisions an organization owned by owner and schedules cleanup.
func (h *Harness) NewIsolatedOrg(
	t *testing.T,
	owner IsolatedUser,
	prefix, visibility string,
) client.Organization {
	t.Helper()

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	orgReq := factory.NewOrgRequest(prefix, visibility)

	org, raw, err := owner.Client.CreateOrg(setupCtx, orgReq)
	h.RegisterOrgCleanup(setupCtx, t, orgReq.Username, raw)
	require.NoError(t, err, "provision isolated org %q", orgReq.Username)
	return org
}

// RegisterOrgCleanup schedules safe teardown of an organization (including any repositories inside it)
// using a non-canceled background context when the test finishes.
func (h *Harness) RegisterOrgCleanup(ctx context.Context, t *testing.T, orgName string, raw *client.RawResponse) {
	t.Helper()
	if !created(raw) {
		return
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.WithoutCancel(ctx)), 15*time.Second)
		defer cancel()
		// Gitea refuses to delete an organization while it still owns repositories; purge org repos first.
		if repos, _, listErr := h.AdminClient.ListOrgRepos(cleanCtx, orgName); listErr == nil {
			for _, r := range repos {
				if _, repoDelErr := h.AdminClient.DeleteRepo(cleanCtx, orgName, r.Name); repoDelErr != nil && !client.IsStatus(repoDelErr, http.StatusNotFound) {
					t.Errorf("harness cleanup: delete org repo %s/%s: %v", orgName, r.Name, repoDelErr)
				}
			}
		} else if !client.IsStatus(listErr, http.StatusNotFound) {
			t.Errorf("harness cleanup: list repos for %q: %v", orgName, listErr)
		}
		if _, delErr := h.AdminClient.DeleteOrg(cleanCtx, orgName); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
			t.Errorf("harness cleanup: delete isolated org %q: %v", orgName, delErr)
		}
	})
}

// SubscribeWebhook allocates an isolated `/hooks/<id>` route on the suite's in-process webhook receiver
// and automatically unsubscribes it in `t.Cleanup`.
func (h *Harness) SubscribeWebhook(t *testing.T, secret string, opts ...webhook.SubOption) *webhook.Subscription {
	t.Helper()
	require.NotNil(t, h.Webhooks, "in-process webhook server is not initialized; pass harness.WithWebhooks() in TestMain")

	allOpts := make([]webhook.SubOption, 0, len(opts)+1)
	if secret != "" {
		allOpts = append(allOpts, webhook.WithSecret(secret))
	}
	allOpts = append(allOpts, opts...)

	sub := h.Webhooks.Subscribe(allOpts...)
	t.Cleanup(func() {
		h.Webhooks.Unsubscribe(sub.ID())
	})
	return sub
}
