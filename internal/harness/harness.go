// Package harness bootstraps suite-level test dependencies (ephemeral Admin PAT, OpenAPI spec,
// read-only PostgreSQL pool, webhook receiver) and provides isolated per-test fixture cleanup.
package harness

import (
	"context"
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
	"github.com/SufferHuj/Gitea/internal/testdata"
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

	adminTokenID int64
}

// New bootstraps a suite Harness, minting a fresh ephemeral Admin PAT over Basic Auth
// so tests never depend on static tokens stored in `.env`.
func New(ctx context.Context, opts ...Option) (*Harness, error) {
	var cfgOpts options
	for _, opt := range opts {
		if opt != nil {
			opt(&cfgOpts)
		}
	}

	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	baseClientOpts := []client.Option{
		client.WithTimeout(cfg.GiteaHTTPTimeout),
	}
	if cfgOpts.noRetry {
		baseClientOpts = append(baseClientOpts, client.WithNoRetry())
	}

	anonClient := client.New(cfg.GiteaBaseURL, baseClientOpts...)
	quietCtx := allurex.WithoutHTTPAttachments(ctx)

	var spec *contract.OpenAPISpec
	if cfgOpts.loadOpenAPI {
		// Fetch `/swagger.v1.json` through anonClient so transient 502/503 responses during
		// cold container startup benefit from retryTransport.
		swaggerRaw, swaggerErr := anonClient.DoEmpty(quietCtx, http.MethodGet, "/swagger.v1.json", nil, nil, http.StatusOK)
		if swaggerErr != nil {
			return nil, fmt.Errorf("fetch live swagger spec: %w", swaggerErr)
		}
		spec, err = contract.LoadOpenAPIFromSwagger2(swaggerRaw.Body)
		if err != nil {
			return nil, fmt.Errorf("parse live openapi spec: %w", err)
		}
	}

	var dbStore *db.Store
	if cfgOpts.withDB {
		dbStore, err = db.NewStore(ctx, cfg.PostgresReadOnlyDSN(), 4)
		if err != nil {
			return nil, fmt.Errorf("init read-only postgres store: %w", err)
		}
	}

	var whServer *webhook.Server
	if cfgOpts.withWebhooks {
		whServer, err = webhook.NewServer(ctx, cfg.WebhookBindAddr, cfg.WebhookCallbackHost)
		if err != nil {
			if dbStore != nil {
				dbStore.Close()
			}
			return nil, fmt.Errorf("start in-process webhook server: %w", err)
		}
	}

	adminBasic := anonClient.Clone(client.WithBasicAuth(cfg.GiteaAdminUser, cfg.GiteaAdminPass))
	ephemeralTok, _, err := adminBasic.CreateAccessToken(quietCtx, cfg.GiteaAdminUser, client.CreateTokenRequest{
		Name:   testdata.UniqueSlug("ephemeral-admin"),
		Scopes: []string{"all"},
	})
	if err != nil {
		if whServer != nil {
			closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = whServer.Close(closeCtx)
			closeCancel()
		}
		if dbStore != nil {
			dbStore.Close()
		}
		return nil, fmt.Errorf("mint ephemeral admin PAT: %w", err)
	}

	adminClient := anonClient.Clone(client.WithToken(ephemeralTok.SHA1))

	return &Harness{
		Config:           cfg,
		OpenAPI:          spec,
		DB:               dbStore,
		Webhooks:         whServer,
		AdminClient:      adminClient,
		AdminBasicClient: adminBasic,
		AnonClient:       anonClient,
		adminTokenID:     ephemeralTok.ID,
	}, nil
}

// Close shuts down the webhook server, closes the read-only PostgreSQL pool, and revokes the ephemeral Admin PAT.
func (h *Harness) Close() {
	if h == nil {
		return
	}
	ctx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 10*time.Second)
	defer cancel()

	if h.Webhooks != nil {
		if whErr := h.Webhooks.Close(ctx); whErr != nil {
			fmt.Fprintf(os.Stderr, "harness close warning: shutdown webhook receiver: %v\n", whErr)
		}
	}
	if h.DB != nil {
		h.DB.Close()
	}
	if h.adminTokenID == 0 || h.AdminBasicClient == nil {
		return
	}

	if _, delErr := h.AdminBasicClient.DeleteAccessToken(
		ctx,
		h.Config.GiteaAdminUser,
		strconv.FormatInt(h.adminTokenID, 10),
	); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
		fmt.Fprintf(os.Stderr, "harness close warning: revoke ephemeral admin PAT %d: %v\n", h.adminTokenID, delErr)
	}
}

// NewIsolatedUser creates a dedicated Gitea user and Personal Access Token with the requested scopes
// (defaulting to `["all"]`), and registers a cascade `?purge=true` teardown on a non-canceled background context.
func (h *Harness) NewIsolatedUser(t *testing.T, prefix string, scopes ...string) IsolatedUser {
	t.Helper()

	if len(scopes) == 0 {
		scopes = []string{"all"}
	}

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	req, password := testdata.NewUserRequest(prefix)

	createdUser, _, err := h.AdminClient.AdminCreateUser(setupCtx, req)
	require.NoError(t, err, "provision isolated user %q", req.Username)

	// IMPORTANT (Go 1.24+): t.Context() is already canceled when t.Cleanup callbacks run.
	// Always derive cleanup contexts from context.Background() with an explicit timeout.
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 15*time.Second)
		defer cancel()
		if _, delErr := h.AdminClient.AdminDeleteUser(cleanCtx, createdUser.Login, true); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
			t.Logf("harness cleanup warning: delete isolated user %q: %v", createdUser.Login, delErr)
		}
	})

	basicClient := h.AnonClient.Clone(client.WithBasicAuth(createdUser.Login, password))
	tok, _, err := basicClient.CreateAccessToken(setupCtx, createdUser.Login, client.CreateTokenRequest{
		Name:   testdata.UniqueSlug("pat"),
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

// NewIsolatedRepo provisions a repository owned by owner and schedules best-effort cleanup.
func (h *Harness) NewIsolatedRepo(
	t *testing.T,
	owner IsolatedUser,
	prefix string,
	private, autoInit bool,
) client.Repository {
	t.Helper()

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	repoReq := testdata.NewRepoRequest(prefix, private, autoInit)

	repo, _, err := owner.Client.CreateUserRepo(setupCtx, repoReq)
	require.NoError(t, err, "provision isolated repo %q for %q", repoReq.Name, owner.Username)

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 10*time.Second)
		defer cancel()
		if _, delErr := h.AdminClient.DeleteRepo(cleanCtx, owner.Username, repo.Name); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
			t.Logf("harness cleanup warning: delete isolated repo %s/%s: %v", owner.Username, repo.Name, delErr)
		}
	})

	return repo
}

// NewIsolatedOrg provisions an organization owned by owner and schedules best-effort cleanup.
func (h *Harness) NewIsolatedOrg(
	t *testing.T,
	owner IsolatedUser,
	prefix, visibility string,
) client.Organization {
	t.Helper()

	setupCtx := allurex.WithoutHTTPAttachments(t.Context())
	orgReq := testdata.NewOrgRequest(prefix, visibility)

	org, _, err := owner.Client.CreateOrg(setupCtx, orgReq)
	require.NoError(t, err, "provision isolated org %q", orgReq.Username)

	h.RegisterOrgCleanup(t, org.Name)
	return org
}

// RegisterOrgCleanup schedules safe teardown of an organization (including any repositories inside it)
// using a non-canceled background context when the test finishes.
func (h *Harness) RegisterOrgCleanup(t *testing.T, orgName string) {
	t.Helper()

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(allurex.WithoutHTTPAttachments(context.Background()), 15*time.Second)
		defer cancel()
		// Gitea refuses to delete an organization while it still owns repositories; purge org repos first.
		if repos, _, listErr := h.AdminClient.ListOrgRepos(cleanCtx, orgName); listErr == nil {
			for _, r := range repos {
				if _, repoDelErr := h.AdminClient.DeleteRepo(cleanCtx, orgName, r.Name); repoDelErr != nil && !client.IsStatus(repoDelErr, http.StatusNotFound) {
					t.Logf("harness cleanup warning: delete org repo %s/%s: %v", orgName, r.Name, repoDelErr)
				}
			}
		}
		if _, delErr := h.AdminClient.DeleteOrg(cleanCtx, orgName); delErr != nil && !client.IsStatus(delErr, http.StatusNotFound) {
			t.Logf("harness cleanup warning: delete isolated org %q: %v", orgName, delErr)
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
