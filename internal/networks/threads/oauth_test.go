package threads

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

func TestThreadsAuthURL(t *testing.T) {
	c := newTestClient("https://auth.example.test", "https://graph.example.test")
	if c.UsesPKCE() {
		t.Fatal("Threads must not use PKCE")
	}
	raw := c.AuthURL("state-123", "https://app.test/oauth/threads/callback", "ignored-challenge")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "auth.example.test" || u.Path != "/oauth/authorize" {
		t.Fatalf("authorize URL = %s", raw)
	}
	q := u.Query()
	for k, want := range map[string]string{
		"client_id":     testAppID,
		"redirect_uri":  "https://app.test/oauth/threads/callback",
		"response_type": "code",
		"scope":         "threads_basic,threads_content_publish",
		"state":         "state-123",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if q.Has("code_challenge") || q.Has("code_challenge_method") {
		t.Errorf("PKCE parameters must be absent: %s", raw)
	}
}

func TestThreadsExchangeLongLived(t *testing.T) {
	var shortGrant, longGrant, profileToken string
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("token exchange method = %s, want POST", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse token form: %v", err)
		}
		shortGrant = r.PostForm.Get("grant_type")
		if got := r.PostForm.Get("client_id"); got != testAppID {
			t.Errorf("client_id = %q", got)
		}
		if got := r.PostForm.Get("client_secret"); got != testAppSecret {
			t.Errorf("client_secret = %q", got)
		}
		if got := r.PostForm.Get("code"); got != "auth-code" {
			t.Errorf("code = %q", got)
		}
		if got := r.PostForm.Get("redirect_uri"); got != "https://app.test/oauth/threads/callback" {
			t.Errorf("redirect_uri = %q", got)
		}
		writeJSON(w, http.StatusOK, `{"access_token":"`+testShort+`"}`)
	})
	mux.HandleFunc("/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("long-lived exchange method = %s, want GET", r.Method)
		}
		longGrant = r.URL.Query().Get("grant_type")
		if got := r.URL.Query().Get("client_secret"); got != testAppSecret {
			t.Errorf("long-lived client_secret = %q", got)
		}
		if got := r.URL.Query().Get("access_token"); got != testShort {
			t.Errorf("short token = %q, want the code-exchange token", got)
		}
		writeJSON(w, http.StatusOK, `{"access_token":"`+testToken+`","token_type":"bearer","expires_in":5184000}`)
	})
	mux.HandleFunc("/v1.0/me", func(w http.ResponseWriter, r *http.Request) {
		profileToken = r.URL.Query().Get("access_token")
		if got := r.URL.Query().Get("fields"); got != "id,username,name,threads_profile_picture_url" {
			t.Errorf("fields = %q", got)
		}
		writeJSON(w, http.StatusOK, `{"id":"user-1","username":"lazypost_test","name":"Lazy Post","threads_profile_picture_url":"https://cdn.test/avatar.jpg"}`)
	})
	srv := startFake(t, mux)
	c := newTestClient("", srv.URL)

	accounts, err := c.Exchange(context.Background(), "auth-code", "https://app.test/oauth/threads/callback", "unused-verifier")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if shortGrant != "authorization_code" || longGrant != "th_exchange_token" {
		t.Fatalf("grants = %q and %q", shortGrant, longGrant)
	}
	if profileToken != testToken {
		t.Fatalf("profile token = %q, want the long-lived token", profileToken)
	}
	if len(accounts) != 1 {
		t.Fatalf("got %d accounts, want 1", len(accounts))
	}
	a := accounts[0]
	if a.Network != domain.NetworkThreads || a.ExternalID != "user-1" || a.Handle != "@lazypost_test" ||
		a.DisplayName != "Lazy Post" || a.AvatarURL != "https://cdn.test/avatar.jpg" {
		t.Fatalf("account = %+v", a)
	}
	if a.Tokens.Access != testToken || a.Tokens.Refresh != testToken {
		t.Fatalf("tokens = %+v, want the long-lived token in both fields", a.Tokens)
	}
	want := testNow().Add(5184000 * time.Second)
	if a.Tokens.ExpiresAt == nil || !a.Tokens.ExpiresAt.Equal(want) {
		t.Fatalf("ExpiresAt = %v, want %v", a.Tokens.ExpiresAt, want)
	}
}

func TestThreadsRefreshToken(t *testing.T) {
	var grant, sent string
	mux := http.NewServeMux()
	mux.HandleFunc("/refresh_access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("refresh method = %s, want GET", r.Method)
		}
		grant = r.URL.Query().Get("grant_type")
		sent = r.URL.Query().Get("access_token")
		writeJSON(w, http.StatusOK, `{"access_token":"refreshed-token-secret","expires_in":5184000,"token_type":"bearer"}`)
	})
	srv := startFake(t, mux)
	c := newTestClient("", srv.URL)

	tokens, err := c.RefreshTokens(context.Background(), networks.Tokens{Access: testToken, Refresh: testToken})
	if err != nil {
		t.Fatalf("RefreshTokens: %v", err)
	}
	if grant != "th_refresh_token" || sent != testToken {
		t.Fatalf("grant = %q, access_token = %q", grant, sent)
	}
	if tokens.Access != "refreshed-token-secret" || tokens.Refresh != "refreshed-token-secret" {
		t.Fatalf("tokens = %+v, want the new token in both fields", tokens)
	}
	want := testNow().Add(5184000 * time.Second)
	if tokens.ExpiresAt == nil || !tokens.ExpiresAt.Equal(want) {
		t.Fatalf("ExpiresAt = %v, want %v", tokens.ExpiresAt, want)
	}
}

func TestThreadsRefreshRevoked(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"graph code 190", `{"error":{"code":190,"message":"Invalid OAuth access token","type":"OAuthException"}}`},
		{"flat invalid token", `{"error":"invalid_token"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusBadRequest, tc.body)
			}))
			c := newTestClient("", srv.URL)
			_, err := c.RefreshTokens(context.Background(), networks.Tokens{Access: testToken, Refresh: testToken})
			ne := networks.AsError(err)
			if ne.Kind != networks.KindAuthRevoked {
				t.Fatalf("kind = %v, want auth revoked (err: %v)", ne.Kind, err)
			}
			if strings.Contains(ne.Msg, testToken) {
				t.Errorf("error message leaks the token: %q", ne.Msg)
			}
		})
	}
}
