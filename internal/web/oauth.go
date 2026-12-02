package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// OAuth connect flow. The state is stored in oauth_states for ten minutes,
// the PKCE verifier encrypted at rest, and the callback URI comes from
// LAZYPOST_BASE_URL only — never from Host or forwarded headers.

const oauthStateTTL = 10 * time.Minute

type oauthInfoData struct {
	XEnabled       bool
	MetaEnabled    bool
	ThreadsEnabled bool
}

func (s *Server) registerOAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /oauth/connect", s.oauthInfoPage)
	mux.HandleFunc("GET /oauth/{network}/start", s.oauthStart)
	mux.HandleFunc("GET /oauth/{network}/callback", s.oauthCallback)
}

func (s *Server) oauthInfoPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "oauth.html", "Connect a channel", "channels", oauthInfoData{
		XEnabled:       s.Registry.Connectors[domain.NetworkX] != nil,
		MetaEnabled:    s.Registry.Connectors[domain.NetworkFacebookPage] != nil,
		ThreadsEnabled: s.Registry.Connectors[domain.NetworkThreads] != nil,
	})
}

// resolveConnector maps the URL key to a domain network and a configured
// connector. Meta login is registered under facebook_page because it yields
// both Facebook Pages and linked Instagram accounts. Threads has its own
// login (threads.net) and callback.
func (s *Server) resolveConnector(key string) (domain.Network, networks.Connector, bool) {
	var net domain.Network
	switch key {
	case "x":
		net = domain.NetworkX
	case "meta":
		net = domain.NetworkFacebookPage
	case "threads":
		net = domain.NetworkThreads
	default:
		return "", nil, false
	}
	connector := s.Registry.Connectors[net]
	if connector == nil {
		return net, nil, false
	}
	return net, connector, true
}

func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("network")
	net, connector, ok := s.resolveConnector(key)
	if !ok {
		s.userError(w, r, http.StatusBadRequest, "That connection is not available. Check the network configuration and try again.")
		return
	}
	if s.Store == nil || s.Box == nil {
		s.userError(w, r, http.StatusServiceUnavailable, "Connections are not available right now.")
		return
	}
	ctx := r.Context()
	if err := s.Store.PurgeExpiredOAuthStates(ctx, s.Now()); err != nil {
		s.Logger.Warn("could not purge expired oauth states", "error", err)
	}

	state, err := randomURLToken(32)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var verifierEnc []byte
	challenge := ""
	if connector.UsesPKCE() {
		verifier, err := randomURLToken(32) // 43 base64url characters, within 43..128
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		sum := sha256.Sum256([]byte(verifier))
		challenge = base64.RawURLEncoding.EncodeToString(sum[:])
		verifierEnc, err = s.Box.Seal([]byte(verifier), "oauth-verifier")
		if err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	if err := s.Store.InsertOAuthState(ctx, state, string(net), verifierEnc, s.Now().Add(oauthStateTTL)); err != nil {
		s.serverError(w, r, err)
		return
	}
	target := connector.AuthURL(state, s.redirectURI(key), challenge)
	if target == "" {
		s.userError(w, r, http.StatusBadGateway, "The provider did not return an authorization URL. Please try again.")
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("network")
	net, connector, ok := s.resolveConnector(key)
	if !ok {
		s.userError(w, r, http.StatusBadRequest, "That connection is not available. Check the network configuration and try again.")
		return
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		// The provider's text is deliberately not echoed; the fixed message
		// is shown through the escaped flash template.
		s.redirectFlash(w, r, "/channels", "error", "The connection was cancelled or could not be completed at the provider. Please try again.")
		return
	}
	code, state := q.Get("code"), q.Get("state")
	if code == "" || state == "" {
		s.oauthExpired(w, r)
		return
	}
	if s.Store == nil || s.Box == nil {
		s.userError(w, r, http.StatusServiceUnavailable, "Connections are not available right now.")
		return
	}
	ctx := r.Context()
	st, err := s.Store.ConsumeOAuthState(ctx, state, s.Now())
	if err != nil || st.Network != string(net) {
		s.oauthExpired(w, r)
		return
	}
	verifier := ""
	if len(st.VerifierEnc) > 0 {
		plain, err := s.Box.Open(st.VerifierEnc, "oauth-verifier")
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		verifier = string(plain)
	}

	accounts, err := connector.Exchange(ctx, code, s.redirectURI(key), verifier)
	if err != nil {
		var ne *networks.Error
		if errors.As(err, &ne) {
			// Error.Msg is documented as safe to display; Err may contain
			// provider details and goes to the log only, never to the browser.
			s.Logger.Warn("oauth exchange failed", "network", string(net), "kind", ne.Kind.String(), "message", ne.Msg)
			s.redirectFlash(w, r, "/channels", "error", "Could not connect: "+ne.Msg)
		} else {
			s.Logger.Error("oauth exchange failed", "network", string(net), "error", err)
			s.redirectFlash(w, r, "/channels", "error", "Could not connect to the provider. Please try again.")
		}
		return
	}

	names := make([]string, 0, len(accounts))
	for _, acc := range accounts {
		if acc.ExternalID == "" {
			s.Logger.Warn("oauth account without external id skipped", "network", string(net))
			continue
		}
		name := strings.TrimSpace(acc.DisplayName)
		if name == "" {
			name = acc.Handle
		}
		if name == "" {
			name = string(acc.Network)
		}
		if err := s.connectAccount(ctx, net, acc); err != nil {
			s.serverError(w, r, err)
			return
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		s.redirectFlash(w, r, "/channels", "error", "The provider returned no accounts to connect.")
		return
	}
	word := "accounts"
	if len(names) == 1 {
		word = "account"
	}
	s.redirectFlash(w, r, "/channels", "ok", fmt.Sprintf("Connected %d %s: %s", len(names), word, strings.Join(names, ", ")))
}

// connectAccount upserts an OAuth account with encrypted credentials.
// UpsertChannel already stores both token blobs and the expiry, so a second
// SaveChannelTokens call would be redundant; on reconnect it also flips the
// status back to connected. Only the timezone of an existing channel is kept.
func (s *Server) connectAccount(ctx context.Context, fallback domain.Network, acc networks.Account) error {
	network := acc.Network
	if !network.Valid() {
		network = fallback
	}
	accessEnc, err := s.Box.SealString(acc.Tokens.Access, "channel-token")
	if err != nil {
		return err
	}
	refreshEnc, err := s.Box.SealString(acc.Tokens.Refresh, "channel-refresh")
	if err != nil {
		return err
	}
	tz := s.Cfg.DefaultTZ
	if tz == "" {
		tz = "UTC"
	}
	if existing, err := s.Store.GetChannelByExternalID(ctx, string(network), acc.ExternalID); err == nil {
		tz = existing.Timezone
	} else if !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	meta := acc.MetaJSON
	if meta == "" {
		meta = "{}"
	}
	_, err = s.Store.UpsertChannel(ctx, domain.Channel{
		WorkspaceID:    db.DefaultWorkspaceID,
		Network:        network,
		DisplayName:    acc.DisplayName,
		Handle:         acc.Handle,
		ExternalID:     acc.ExternalID,
		AvatarURL:      safeAvatarURL(acc.AvatarURL),
		Status:         domain.ChannelConnected,
		Timezone:       tz,
		TokenExpiresAt: acc.Tokens.ExpiresAt,
		MetaJSON:       meta,
	}, accessEnc, refreshEnc)
	return err
}

func (s *Server) oauthExpired(w http.ResponseWriter, r *http.Request) {
	s.userError(w, r, http.StatusBadRequest, "This connection link expired or was already used. Start again.")
}

// redirectURI is always built from the configured base URL: request headers
// such as Host or X-Forwarded-Host are never trusted here.
func (s *Server) redirectURI(key string) string {
	return strings.TrimRight(s.Cfg.BaseURL, "/") + "/oauth/" + key + "/callback"
}

func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
