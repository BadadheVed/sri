// Package wiring assembles the product API's services (settings, policy,
// credential storage, sessions, topology tickets) from the process settings.
// cmd/backend calls it; it lives here rather than in main so the same
// assembly can be exercised by tests.
package wiring

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"

	"sre-platform/backend/internal/api"
	"sre-platform/backend/internal/chat"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/settings"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/wsticket"
)

// CredentialBox returns the box that encrypts credentials entered in the UI,
// or nil (credential storage off) when SETTINGS_ENCRYPTION_KEY is not set. An
// invalid key is an error; it never contains the key.
func CredentialBox(cfg settings.Settings) (*secretbox.Box, error) {
	if cfg.SettingsEncryptionKey == "" {
		slog.Warn("credential storage disabled: SETTINGS_ENCRYPTION_KEY is not set")
		return nil, nil
	}
	return secretbox.New(cfg.SettingsEncryptionKey)
}

// Product is the assembled product backend.
type Product struct {
	Service *settingsvc.Service
	// Holder is the live remediation policy; hand it to the reconciler.
	Holder  *policy.Holder
	Tickets *wsticket.Store
	API     *api.Server
	// GeneratedSetupToken is the first-run token created at this boot because
	// no admin exists yet and SETUP_TOKEN is unset. Empty otherwise. The caller
	// logs it once; it is already in force.
	GeneratedSetupToken string
}

// NewProduct builds the settings service, loads the stored policy, mints the
// first-run setup token when one is needed, and builds the API. box and
// chatClient may be nil (credential storage off, POST /api/chat answers 503).
func NewProduct(ctx context.Context, cfg settings.Settings, st store.Full, box *secretbox.Box, chatClient chat.Client) (*Product, error) {
	holder := policy.NewHolder(policy.FailClosed())
	svc := settingsvc.New(st, box, holder,
		settingsvc.Defaults{Mode: cfg.Mode, MaxAuto: policy.DefaultMaxAuto},
		settingsvc.EnvPresence{
			LLMKey:             cfg.LLMKeyInEnv,
			LangfuseSecret:     cfg.LangfuseSecretInEnv,
			SlackChannel:       cfg.SlackApprovalChannel,
			RuntimeConfigToken: cfg.RuntimeConfigToken != "",
		},
		settingsvc.SlackEnv{Token: cfg.SlackBotToken, SigningSecret: cfg.SlackSigningSecret, Channel: cfg.SlackApprovalChannel},
	)
	if err := svc.LoadPolicy(ctx); err != nil {
		return nil, fmt.Errorf("loading the stored remediation policy: %w", err)
	}

	setupToken := cfg.SetupToken
	generated := ""
	if setupToken == "" {
		n, err := st.CountUsers(ctx)
		if err != nil {
			return nil, fmt.Errorf("counting users: %w", err)
		}
		if n == 0 {
			if generated, err = newSetupToken(); err != nil {
				return nil, err
			}
			setupToken = generated
		}
	}

	nets, err := cfg.TrustedProxyNets()
	if err != nil {
		return nil, err
	}
	tickets := wsticket.New(wsticket.DefaultTTL, nil)
	srv := api.New(api.Config{
		AllowSignup:    cfg.AuthAllowSignup,
		SetupToken:     setupToken,
		AllowedOrigins: cfg.AllowedOrigins,
		CookieSecure:   cfg.CookieSecure,
		TrustedProxies: nets,
		OAuth: api.OAuthConfig{
			RedirectBase: cfg.OAuthRedirectBase,
			GitHub:       api.OAuthProviderConfig{ClientID: cfg.OAuthGitHubClientID, ClientSecret: cfg.OAuthGitHubClientSecret},
			Google:       api.OAuthProviderConfig{ClientID: cfg.OAuthGoogleClientID, ClientSecret: cfg.OAuthGoogleClientSecret},
		},
	}, api.Deps{Store: st, Settings: svc, Tickets: tickets, Chat: chatClient})

	return &Product{Service: svc, Holder: holder, Tickets: tickets, API: srv, GeneratedSetupToken: generated}, nil
}

// newSetupToken is 24 random bytes, base64url without padding (32 characters).
func newSetupToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating the setup token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// RouterOptions mounts the product API at /api, lets /ws/topology accept
// tickets from the allowed browser origins, and serves /internal/runtime-config
// when RUNTIME_CONFIG_TOKEN is set (WithRuntimeConfig ignores an empty token).
func (p *Product) RouterOptions(cfg settings.Settings) []httpserver.RouterOption {
	return []httpserver.RouterOption{
		httpserver.WithAPI(p.API.Handler()),
		httpserver.WithTopologyTickets(p.Tickets, cfg.AllowedOrigins),
		httpserver.WithRuntimeConfig(httpserver.NewRuntimeConfigHandler(p.Service), cfg.RuntimeConfigToken),
	}
}

// WireSlack makes the Slack client follow the credentials saved in the UI: it
// applies the stored-over-env values once now and again after every change.
//
// If the stored values cannot be read (a credential that will not decrypt, a
// database error) the client keeps the environment values it was built with,
// and the error is logged; later changes still apply.
func (p *Product) WireSlack(ctx context.Context, c *slackapproval.Client) {
	// The listener passes (token, signing secret, channel); Client.Update takes
	// (token, channel, signing secret).
	p.Service.SetSlackListener(func(token, signingSecret, channel string) {
		c.Update(token, channel, signingSecret)
	})
	token, signingSecret, channel, err := p.Service.SlackEffective(ctx)
	if err != nil {
		slog.Error("could not read the stored Slack credentials; using the environment values", "error", err)
		return
	}
	c.Update(token, channel, signingSecret)
}
