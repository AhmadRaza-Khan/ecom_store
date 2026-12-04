// Command api serves the Admin API, the accounts site with the OAuth/OIDC
// server, and the admin SPA's BFF (api.sooquna.com, accounts.sooquna.com,
// admin.sooquna.com/bff), routed by Host.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // time zone validation in distroless images

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/adminapi"
	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/auth"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/docsfeedback"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/leads"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/boot"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/emailart"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/storefrontapi"
	"github.com/sooquna/sooquna/internal/support"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type cfg struct {
	config.Common
	App      app.Config
	HTTPAddr string `env:"API_HTTP_ADDR" envDefault:":8081"`
	OpsAddr  string `env:"API_OPS_ADDR" envDefault:"127.0.0.1:9081"`

	AccountsURL string `env:"ACCOUNTS_URL,required"` // https://accounts.sooquna.com (OAuth issuer)
	APIURL      string `env:"API_URL,required"`      // https://api.sooquna.com (token audience)
	AdminURL    string `env:"ADMIN_URL,required"`    // https://admin.sooquna.com
	// AUTH_SIGNUP_LIMIT_PER_MINUTE: sign-ups per minute from one address
	// (default 5; the e2e workflow raises it).
	SignupPerMinute int `env:"AUTH_SIGNUP_LIMIT_PER_MINUTE"`
	// MARKETING_URL: the public website (https://sooquna.com), allowed to call
	// /public/v1 (plans, contact form) from the browser.
	// The public website's origins (comma-separated: sooquna.com and sooquna.qa).
	MarketingURLs []string `env:"MARKETING_URL" envSeparator:","`
	// CONTACT_INBOX: where the website's contact form is emailed; empty
	// turns the form off (503).
	ContactInbox string `env:"CONTACT_INBOX"`
	// SUPPORT_INBOX: where "Contact support" in the admin's help panel is
	// emailed (a helpdesk address, specs-v2/59); empty: CONTACT_INBOX.
	SupportInbox string `env:"SUPPORT_INBOX"`

	EncryptionKeys string `env:"ENCRYPTION_KEYS,required"` // kid:base64,... (first encrypts)
	// OAUTH_HMAC_SECRETS: base64 secrets, comma separated; the first signs.
	OAuthHMACSecrets string `env:"OAUTH_HMAC_SECRETS,required"`

	ClientIPSource   httpx.ClientIPSource `env:"CLIENT_IP_SOURCE" envDefault:"remote_addr"`
	WebAuthnRPID     string               `env:"WEBAUTHN_RP_ID,required"` // registrable domain, e.g. sooquna.com
	TurnstileSiteKey string               `env:"TURNSTILE_SITE_KEY"`
	TurnstileSecret  string               `env:"TURNSTILE_SECRET"`
	HIBPEnabled      bool                 `env:"HIBP_ENABLED" envDefault:"true"`
	Argon2           identity.Argon2Params
	// SMTP2GO_WEBHOOK_TOKEN: secret path segment of the SMTP2GO webhook URL
	// (https://api.../hooks/smtp2go/{token}); empty disables the endpoint.
	SMTP2GOWebhookToken string `env:"SMTP2GO_WEBHOOK_TOKEN"`
	Storage             storage.Config
	Google              auth.GoogleConfig
	Apple               auth.AppleConfig
}

func (c cfg) Validate() error {
	if err := c.Common.Validate(); err != nil {
		return err
	}
	if c.PlatformDatabaseURL == "" {
		return errors.New("DATABASE_PLATFORM_URL: required by api (identity and OAuth tables)")
	}
	switch c.ClientIPSource {
	case httpx.IPFromRemoteAddr, httpx.IPFromXFF, httpx.IPFromCloudflare:
	default:
		return fmt.Errorf("CLIENT_IP_SOURCE: unknown %q", c.ClientIPSource)
	}
	if c.Env == config.EnvProduction && (len(c.MarketingURLs) == 0 || c.ContactInbox == "") {
		return errors.New("MARKETING_URL and CONTACT_INBOX: required in production (the website's contact form)")
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "api:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c, err := config.Load[cfg]()
	if err != nil {
		return err
	}
	b, err := boot.Start(ctx, "api", c.Common, db.Options{StatementTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))

	keyring, err := crypto.ParseKeyring(c.EncryptionKeys)
	if err != nil {
		return err
	}
	hmacSecrets, err := parseSecrets(c.OAuthHMACSecrets)
	if err != nil {
		return err
	}
	jobClient, err := jobs.NewInsertClient(b.DB, b.Log)
	if err != nil {
		return err
	}
	local := c.Env == config.EnvLocal || c.Env == config.EnvTest
	platformPool := b.Platform.Pool()
	rec := audit.PlatformRecorder{Pool: platformPool, Log: b.Log}

	var breaches identity.BreachChecker
	if c.HIBPEnabled {
		breaches = identity.NewHIBP()
	}
	ids, err := identity.New(identity.Config{
		AccountsURL: c.AccountsURL, Argon2: c.Argon2,
		WebAuthnRPID: c.WebAuthnRPID, WebAuthnOrigins: []string{c.AccountsURL},
	}, identity.Deps{
		DB: b.Platform, Cache: b.Cache, Jobs: jobClient, Audit: rec, Keyring: keyring,
		Breaches: breaches, Log: b.Log,
	})
	if err != nil {
		return err
	}

	keys := oauth.NewKeyManager(platformPool, keyring, b.Log)
	if err := keys.Ensure(ctx, local); err != nil {
		return err
	}
	oauthSrv := oauth.NewServer(oauth.Config{
		Issuer: c.AccountsURL, APIAudience: c.APIURL, HMACSecret: hmacSecrets[0], RotatedSecrets: hmacSecrets[1:],
	}, platformPool, keys, ids, rec, b.Log)
	ids.SetTokenRevoker(oauthSrv.Store())

	bff := oauth.NewBFF(oauthSrv, c.AdminURL, keyring, b.Cache, b.Log)
	if err := oauthSrv.UpsertClient(ctx, oauth.ClientSpec{
		ID: bff.ClientID, Name: "Sooquna Admin", Public: true,
		RedirectURIs: []string{bff.RedirectURI()}, PostLogoutRedirectURIs: []string{strings.TrimRight(c.AdminURL, "/") + "/"},
		GrantTypes: []string{"authorization_code", "refresh_token"}, Scopes: oauth.FirstPartyScopes,
		Audience: []string{c.APIURL}, FirstParty: true,
	}); err != nil {
		return fmt.Errorf("register admin client: %w", err)
	}
	// The Sooquna merchant app (specs-v2/44): a public client with PKCE,
	// signing in through the system browser back to sooquna://auth.
	if err := oauthSrv.UpsertClient(ctx, oauth.ClientSpec{
		ID: "sooquna-mobile", Name: "Sooquna app", Public: true,
		RedirectURIs: []string{"sooquna://auth"}, PostLogoutRedirectURIs: []string{"sooquna://signed-out"},
		GrantTypes: []string{"authorization_code", "refresh_token"}, Scopes: oauth.FirstPartyScopes,
		Audience: []string{c.APIURL}, FirstParty: true,
	}); err != nil {
		return fmt.Errorf("register mobile client: %w", err)
	}
	// The sooquna CLI (specs-v2/47): a public client, PKCE, back to a loopback port.
	if err := oauthSrv.UpsertClient(ctx, oauth.CLIClient(c.APIURL)); err != nil {
		return fmt.Errorf("register CLI client: %w", err)
	}

	accountsWeb, err := auth.New(auth.Config{
		BaseURL: c.AccountsURL, Env: c.Env, ClientIPSource: c.ClientIPSource,
		TurnstileSiteKey: c.TurnstileSiteKey, TurnstileSecret: c.TurnstileSecret,
		Google: c.Google, Apple: c.Apple, AdminURL: c.AdminURL, SignupPerMinute: c.SignupPerMinute,
	}, ids, oauthSrv, ratelimit.New(b.Cache), keyring, b.Log)
	if err != nil {
		return err
	}
	oauthSrv.SetAccounts(accountsWeb)

	accounts := chi.NewRouter()
	accounts.Use(auth.SecurityHeaders)
	oauthSrv.Routes(accounts)
	accountsWeb.Routes(accounts)

	resolver := tenancy.NewResolver(b.DB, b.Cache, b.Log)
	objects := storage.New(c.Storage)
	b.Health.Add("storage", objects.Ping)
	svc := app.Build(c.App, app.Deps{Platform: platformPool, Tenant: b.Tenant, Cache: b.Cache, Jobs: jobClient,
		Identity: ids, Resolver: resolver, Storage: objects, Argon2: c.Argon2, IPSource: c.ClientIPSource, Keyring: keyring, Log: b.Log})
	svc.Apps.SetFetcher(adminapi.PublicResources(adminapi.ServiceDeps(svc))) // webhook tests and resends read payloads here
	ids.SetScreener(svc.Controls)                                            // blocklists at signup (31)
	verifier := oauth.NewVerifier(keys, c.AccountsURL, c.APIURL, b.Log)
	var captcha leads.Captcha
	if c.TurnstileSecret != "" {
		captcha = auth.NewTurnstile(c.TurnstileSecret)
	}
	contact := leads.NewService(leads.Config{Inbox: c.ContactInbox, IPSource: c.ClientIPSource},
		jobClient, ratelimit.New(b.Cache), captcha, b.Log)
	supportInbox := c.SupportInbox
	if supportInbox == "" {
		supportInbox = c.ContactInbox
	}
	help := support.NewService(support.Config{Inbox: supportInbox, AdminURL: c.AdminURL}, b.Tenant, platformPool, jobClient, ratelimit.New(b.Cache), b.Log)
	api := chi.NewRouter()
	api.Use(httpx.CORS(c.AdminURL))
	(&notify.WebhookHandler{Notify: svc.Notify, Token: c.SMTP2GOWebhookToken, Log: b.Log}).Routes(api)
	svc.Payments.WebhookRoutes(api)                // gateways call these: no session, verified per gateway
	svc.Billing.WebhookRoutes(api)                 // Sooquna's own subscriptions (SkipCash): re-checked with SkipCash
	svc.Couriers.WebhookRoutes(api)                // couriers' tracking: a per-store key in the URL
	svc.Notify.WhatsAppWebhookRoutes(api)          // Meta: verify token, then signed with the store's app secret
	api.Handle("/email-art/*", emailart.Handler()) // the logo and pictures in emails (public, immutable)
	api.Mount("/", adminapi.NewRouter(adminapi.Deps{
		Authenticate: verifier.Authenticate, Stores: resolver,
		Authz: svc.Authz, Identity: ids, Media: svc.Media, Catalog: svc.Catalog, Inventory: svc.Inventory, Customers: svc.Customers, Tax: svc.Tax, Discounts: svc.Discounts, Shipping: svc.Shipping, Checkout: svc.Checkout, Payments: svc.Payments, Orders: svc.Orders, Couriers: svc.Couriers, Invoices: svc.Invoices, Features: svc.Features, Engage: svc.Engage, Upsell: svc.Upsell, Bundles: svc.Bundles, Combined: svc.Combined, Preorders: svc.Preorders, Launchpad: svc.Launchpad, Marketplaces: svc.Marketplaces, Orgs: svc.Orgs, POS: svc.POS, Flows: svc.Flows, Loyalty: svc.Loyalty, Analytics: svc.Analytics, Marketing: svc.Marketing, GiftCards: svc.GiftCards, Downloads: svc.Downloads, Apps: svc.Apps, Controls: svc.Controls, Themes: svc.Themes, ThemeGit: svc.ThemeGit, ThemeStore: svc.ThemeStore, AppStore: svc.AppStore, Content: svc.Content, Domains: svc.Domains, Search: svc.Search, Localize: svc.Localize, AI: svc.AI, Billing: svc.Billing, Notify: svc.Notify, Inbox: svc.Inbox, WACommerce: svc.WACommerce, Store: svc.Stores,
		Partner: svc.Partner, Sample: svc.Sample, StoreExport: svc.StoreExport, Leads: contact, Support: help,
		DocsFeedback: docsfeedback.NewService(platformPool, ratelimit.New(b.Cache), c.ClientIPSource), Shell: shell.NewService(b.Tenant, b.Cache, svc.Authz, b.Log),
		Registry: authz.NewRegistry(), IPSource: c.ClientIPSource, Log: b.Log, Tenant: b.Tenant, Cache: b.Cache, OAuth: oauthSrv,
	}))

	// The Storefront API (30 §1c) is open to any origin: kept out of the
	// admin-only CORS above.
	sfAPI := chi.NewRouter()
	sfAPI.Route(storefrontapi.Prefix, svc.StorefrontAPI.Routes)
	// The website reads plans and posts the contact form from the browser:
	// only /public/v1 is open to its origin.
	public := http.Handler(api)
	if len(c.MarketingURLs) > 0 {
		public = httpx.CORS(c.MarketingURLs...)(api)
	}
	apiHost := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/storefront/"):
			sfAPI.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, adminapi.PublicPrefix+"/"):
			public.ServeHTTP(w, r)
		default:
			api.ServeHTTP(w, r)
		}
	})

	admin := chi.NewRouter()
	admin.Use(auth.SecurityHeaders)
	bff.Routes(admin) // the SPA itself is served by module 07

	r := httpx.NewRouter("api", b.Log, b.Health)
	r.Mount("/", httpx.HostRouter(map[string]http.Handler{
		hostOf(c.AccountsURL): accounts,
		hostOf(c.APIURL):      apiHost,
		hostOf(c.AdminURL):    admin,
	}))

	return httpx.Serve(ctx, b.Log, b.Health,
		httpx.ShutdownOptions{DrainDelay: c.DrainDelay, Timeout: c.ShutdownTimeout},
		httpx.NewServer(c.HTTPAddr, r, b.Log),
		httpx.NewServer(c.OpsAddr, httpx.OpsHandler(b.Health), b.Log),
	)
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Hostname()
}

func parseSecrets(spec string) ([][]byte, error) {
	var out [][]byte
	for _, s := range strings.Split(spec, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(raw) < 32 {
			return nil, errors.New("OAUTH_HMAC_SECRETS: each secret must be base64 of at least 32 bytes")
		}
		out = append(out, raw)
	}
	if len(out) == 0 {
		return nil, errors.New("OAUTH_HMAC_SECRETS: empty")
	}
	return out, nil
}
