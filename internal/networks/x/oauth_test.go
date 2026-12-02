package x

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

func TestXAuthURLContainsPKCEAndState(t *testing.T) {
	c := New(Options{
		ClientID:    "my-client",
		AuthBaseURL: "https://auth.example.test/i/oauth2/authorize",
	})
	if !c.UsesPKCE() {
		t.Fatal("UsesPKCE() = false, want true")
	}

	raw := c.AuthURL("the-state", "https://lazypost.test/oauth/x/callback", "the-challenge")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse auth URL: %v", err)
	}
	if got, want := u.Scheme+"://"+u.Host+u.Path, "https://auth.example.test/i/oauth2/authorize"; got != want {
		t.Errorf("base = %q, want %q", got, want)
	}
	q := u.Query()
	want := map[string]string{
		"response_type":         "code",
		"client_id":             "my-client",
		"redirect_uri":          "https://lazypost.test/oauth/x/callback",
		"scope":                 "tweet.read tweet.write users.read offline.access media.write",
		"state":                 "the-state",
		"code_challenge":        "the-challenge",
		"code_challenge_method": "S256",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("query %q = %q, want %q", k, got, v)
		}
	}
}

func TestXExchangeCode(t *testing.T) {
	var (
		gotBasic       string
		gotForm        url.Values
		gotAuthHeader  string
		gotUserQuery   string
		gotContentType string
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/2/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("token method = %s, want POST", r.Method)
		}
		gotBasic = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		gotForm = r.PostForm
		writeJSON(w, http.StatusOK, `{"access_token":"at-1","refresh_token":"rt-1","expires_in":7200,"token_type":"bearer"}`)
	})
	mux.HandleFunc("/2/users/me", func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader = r.Header.Get("Authorization")
		gotUserQuery = r.URL.RawQuery
		writeJSON(w, http.StatusOK, `{"data":{"id":"42","name":"Test User","username":"testuser","profile_image_url":"https://img.example/avatar.png"}}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, "https://auth.example.test/authorize")

	accounts, err := c.Exchange(context.Background(), "the-code", "https://lazypost.test/callback", "the-verifier")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	wantBasic := "Basic " + base64.StdEncoding.EncodeToString(
		[]byte(url.QueryEscape("test-client-id")+":"+url.QueryEscape("test-client-secret")))
	if gotBasic != wantBasic {
		t.Errorf("Basic auth = %q, want %q", gotBasic, wantBasic)
	}
	if !strings.HasPrefix(gotContentType, "application/x-www-form-urlencoded") {
		t.Errorf("content type = %q", gotContentType)
	}
	for k, want := range map[string]string{
		"grant_type":    "authorization_code",
		"code":          "the-code",
		"redirect_uri":  "https://lazypost.test/callback",
		"code_verifier": "the-verifier",
	} {
		if got := gotForm.Get(k); got != want {
			t.Errorf("form %q = %q, want %q", k, got, want)
		}
	}
	if gotAuthHeader != "Bearer at-1" {
		t.Errorf("user lookup auth = %q, want Bearer at-1", gotAuthHeader)
	}
	if !strings.Contains(gotUserQuery, "user.fields=profile_image_url") {
		t.Errorf("user lookup query = %q, missing user.fields", gotUserQuery)
	}

	if len(accounts) != 1 {
		t.Fatalf("accounts = %d, want 1", len(accounts))
	}
	a := accounts[0]
	if a.Network != domain.NetworkX {
		t.Errorf("network = %q, want x", a.Network)
	}
	if a.ExternalID != "42" {
		t.Errorf("external id = %q, want 42", a.ExternalID)
	}
	if a.Handle != "@testuser" {
		t.Errorf("handle = %q, want @testuser", a.Handle)
	}
	if a.DisplayName != "Test User" {
		t.Errorf("display name = %q", a.DisplayName)
	}
	if a.AvatarURL != "https://img.example/avatar.png" {
		t.Errorf("avatar = %q", a.AvatarURL)
	}
	if a.Tokens.Access != "at-1" || a.Tokens.Refresh != "rt-1" {
		t.Errorf("tokens = %+v", a.Tokens)
	}
	wantExpiry := testNow.Add(2 * time.Hour)
	if a.Tokens.ExpiresAt == nil || !a.Tokens.ExpiresAt.Equal(wantExpiry) {
		t.Errorf("expiry = %v, want %v", a.Tokens.ExpiresAt, wantExpiry)
	}
}

func TestXRefreshToken(t *testing.T) {
	var gotForm url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("/2/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.PostForm
		writeJSON(w, http.StatusOK, `{"access_token":"at-new","refresh_token":"rt-new","expires_in":7200}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, "https://auth.example.test/authorize")

	tokens, err := c.RefreshTokens(context.Background(), networks.Tokens{
		Access:  "at-old",
		Refresh: "rt-old",
	})
	if err != nil {
		t.Fatalf("RefreshTokens: %v", err)
	}
	if gotForm.Get("grant_type") != "refresh_token" {
		t.Errorf("grant_type = %q", gotForm.Get("grant_type"))
	}
	if gotForm.Get("refresh_token") != "rt-old" {
		t.Errorf("refresh_token = %q", gotForm.Get("refresh_token"))
	}
	if tokens.Access != "at-new" {
		t.Errorf("access = %q, want at-new", tokens.Access)
	}
	if tokens.Refresh != "rt-new" {
		t.Errorf("refresh = %q, want rotated rt-new", tokens.Refresh)
	}
	if tokens.ExpiresAt == nil || !tokens.ExpiresAt.Equal(testNow.Add(2*time.Hour)) {
		t.Errorf("expiry = %v", tokens.ExpiresAt)
	}
}

func TestXRefreshRevoked(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"invalid_grant", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Value passed for the token was invalid."}`},
		{"unauthorized", http.StatusUnauthorized, `{"error":"unauthorized_client"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, tc.status, tc.body)
			}))
			c := newTestClient(srv.URL, "https://auth.example.test/authorize")
			_, err := c.RefreshTokens(context.Background(), networks.Tokens{Refresh: "rt-dead"})
			if err == nil {
				t.Fatal("RefreshTokens succeeded, want error")
			}
			ne := networks.AsError(err)
			if ne.Kind != networks.KindAuthRevoked {
				t.Fatalf("kind = %v, want auth_revoked", ne.Kind)
			}
			if strings.Contains(ne.Msg, "rt-dead") {
				t.Fatalf("error message leaked the refresh token: %q", ne.Msg)
			}
		})
	}
}
