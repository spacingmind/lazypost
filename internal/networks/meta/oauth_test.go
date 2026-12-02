package meta

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spacingmind/lazypost/internal/domain"
)

func TestMetaAuthURL(t *testing.T) {
	c := New(Options{
		AppID:        "my-app",
		AppSecret:    "my-secret",
		AuthBaseURL:  "https://www.facebook.test",
		GraphVersion: "v23.0",
	})
	if c.UsesPKCE() {
		t.Fatal("UsesPKCE() = true, want false (Meta does not use PKCE)")
	}

	raw := c.AuthURL("the-state", "https://lazypost.test/oauth/meta/callback", "ignored-challenge")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse auth URL: %v", err)
	}
	if got, want := u.Scheme+"://"+u.Host+u.Path, "https://www.facebook.test/v23.0/dialog/oauth"; got != want {
		t.Errorf("base = %q, want %q", got, want)
	}
	q := u.Query()
	want := map[string]string{
		"client_id":     "my-app",
		"redirect_uri":  "https://lazypost.test/oauth/meta/callback",
		"response_type": "code",
		"scope":         "pages_show_list,pages_manage_posts,pages_read_engagement,instagram_basic,instagram_content_publish,business_management",
		"state":         "the-state",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("query %q = %q, want %q", k, got, v)
		}
	}
	if got := q.Get("code_challenge"); got != "" {
		t.Errorf("code_challenge = %q, want empty (PKCE not used)", got)
	}
}

func TestMetaExchangeReturnsPagesAndInstagram(t *testing.T) {
	var (
		mu           sync.Mutex
		tokenCalls   []url.Values
		accountCalls []url.Values
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/v23.0/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("token endpoint method = %s, want GET", r.Method)
		}
		q := r.URL.Query()
		if got := q.Get("client_id"); got != testAppID {
			t.Errorf("client_id = %q, want %q", got, testAppID)
		}
		if got := q.Get("client_secret"); got != testAppSecret {
			t.Errorf("client_secret = %q, want %q", got, testAppSecret)
		}
		mu.Lock()
		tokenCalls = append(tokenCalls, q)
		mu.Unlock()
		if q.Get("grant_type") == "" {
			// First call: the authorization code for a short-lived user token.
			if got := q.Get("code"); got != "the-code" {
				t.Errorf("code = %q, want the-code", got)
			}
			if got := q.Get("redirect_uri"); got != "https://lazypost.test/oauth/meta/callback" {
				t.Errorf("redirect_uri = %q", got)
			}
			writeJSON(w, http.StatusOK, `{"access_token":"short-user-token","token_type":"bearer"}`)
			return
		}
		// Second call: short-lived user token upgraded to a long-lived one.
		if got := q.Get("grant_type"); got != "fb_exchange_token" {
			t.Errorf("grant_type = %q, want fb_exchange_token", got)
		}
		if got := q.Get("fb_exchange_token"); got != "short-user-token" {
			t.Errorf("fb_exchange_token = %q, want short-user-token", got)
		}
		writeJSON(w, http.StatusOK, `{"access_token":"long-user-token","token_type":"bearer"}`)
	})

	var srvURL atomic.Value
	mux.HandleFunc("/v23.0/me/accounts", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("me/accounts method = %s, want GET", r.Method)
		}
		q := r.URL.Query()
		mu.Lock()
		accountCalls = append(accountCalls, q)
		mu.Unlock()
		if got := q.Get("access_token"); got != "long-user-token" {
			t.Errorf("me/accounts access_token = %q, want long-user-token", got)
		}
		if got, want := q.Get("appsecret_proof"), expectedProof("long-user-token"); got != want {
			t.Errorf("me/accounts appsecret_proof = %q, want %q", got, want)
		}
		fields := q.Get("fields")
		for _, need := range []string{"id", "name", "username", "picture", "access_token", "instagram_business_account"} {
			if !strings.Contains(fields, need) {
				t.Errorf("me/accounts fields = %q, missing %q", fields, need)
			}
		}
		if q.Get("after") == "" {
			next := fmt.Sprintf("%s/v23.0/me/accounts?fields=id&limit=2&after=cur2&access_token=stale-token", srvURL.Load())
			writeJSON(w, http.StatusOK, `{"data":[`+
				`{"id":"page-1","name":"Coffee Shop","username":"coffeeshopfb","access_token":"page-token-1","picture":{"data":{"url":"https://img.test/p1.png"}},`+
				`"instagram_business_account":{"id":"ig-1","username":"coffeeshop.ig","name":"Coffee Shop IG","profile_picture_url":"https://img.test/ig1.png"}},`+
				`{"id":"page-2","name":"Just A Page","access_token":"page-token-2","picture":{"url":"https://img.test/p2.png"}}`+
				`],"paging":{"next":"`+next+`"}}`)
			return
		}
		// The last page also carries a paging link to another host, which
		// must be ignored.
		writeJSON(w, http.StatusOK, `{"data":[`+
			`{"id":"page-3","name":"Third Page","username":"thirdpage","access_token":"page-token-3"}`+
			`],"paging":{"next":"https://evil.example.test/v23.0/me/accounts?after=steal"}}`)
	})

	srv := startFake(t, mux)
	srvURL.Store(srv.URL)
	c := newTestClient("", srv.URL)

	accounts, err := c.Exchange(context.Background(), "the-code", "https://lazypost.test/oauth/meta/callback", "the-verifier")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(tokenCalls) != 2 {
		t.Fatalf("token endpoint calls = %d, want 2 (short-lived then long-lived)", len(tokenCalls))
	}
	if len(accountCalls) != 2 {
		t.Fatalf("me/accounts calls = %d, want 2 (paging followed)", len(accountCalls))
	}
	if got := accountCalls[1].Get("after"); got != "cur2" {
		t.Errorf("second me/accounts after = %q, want cur2", got)
	}

	if len(accounts) != 4 {
		t.Fatalf("accounts = %d, want 4 (3 pages + 1 instagram): %+v", len(accounts), accounts)
	}

	page1 := accounts[0]
	if page1.Network != domain.NetworkFacebookPage {
		t.Errorf("accounts[0] network = %q, want facebook_page", page1.Network)
	}
	if page1.ExternalID != "page-1" || page1.DisplayName != "Coffee Shop" || page1.Handle != "coffeeshopfb" {
		t.Errorf("accounts[0] = id %q name %q handle %q", page1.ExternalID, page1.DisplayName, page1.Handle)
	}
	if page1.AvatarURL != "https://img.test/p1.png" {
		t.Errorf("accounts[0] avatar = %q (nested picture.data.url shape)", page1.AvatarURL)
	}
	if page1.Tokens.Access != "page-token-1" {
		t.Errorf("accounts[0] token = %q, want page-token-1", page1.Tokens.Access)
	}
	if page1.Tokens.ExpiresAt != nil {
		t.Errorf("accounts[0] ExpiresAt = %v, want nil (page tokens do not expire)", page1.Tokens.ExpiresAt)
	}
	if page1.MetaJSON != `{"page_id":"page-1"}` {
		t.Errorf("accounts[0] MetaJSON = %q", page1.MetaJSON)
	}

	ig := accounts[1]
	if ig.Network != domain.NetworkInstagram {
		t.Errorf("accounts[1] network = %q, want instagram", ig.Network)
	}
	if ig.ExternalID != "ig-1" || ig.Handle != "@coffeeshop.ig" || ig.DisplayName != "Coffee Shop IG" {
		t.Errorf("accounts[1] = id %q name %q handle %q", ig.ExternalID, ig.DisplayName, ig.Handle)
	}
	if ig.AvatarURL != "https://img.test/ig1.png" {
		t.Errorf("accounts[1] avatar = %q", ig.AvatarURL)
	}
	if ig.Tokens.Access != "page-token-1" {
		t.Errorf("accounts[1] token = %q, want the page token page-token-1", ig.Tokens.Access)
	}
	if ig.MetaJSON != `{"page_id":"page-1"}` {
		t.Errorf("accounts[1] MetaJSON = %q", ig.MetaJSON)
	}

	page2 := accounts[2]
	if page2.ExternalID != "page-2" || page2.Handle != "Just A Page" {
		t.Errorf("accounts[2] = id %q handle %q (username missing, want page name)", page2.ExternalID, page2.Handle)
	}
	if page2.AvatarURL != "https://img.test/p2.png" {
		t.Errorf("accounts[2] avatar = %q (flat picture.url shape)", page2.AvatarURL)
	}

	page3 := accounts[3]
	if page3.ExternalID != "page-3" || page3.Handle != "thirdpage" || page3.AvatarURL != "" {
		t.Errorf("accounts[3] = id %q handle %q avatar %q", page3.ExternalID, page3.Handle, page3.AvatarURL)
	}
}

// TestMetaPagingRejectsSchemeDowngradeAndOtherHosts: paging links carry the
// access token, so they are only followed on the same host with the same scheme.
func TestMetaPagingRejectsSchemeDowngradeAndOtherHosts(t *testing.T) {
	c := New(Options{AppID: "a", AppSecret: "s", GraphBaseURL: "https://graph.example.test"})
	for raw, want := range map[string]bool{
		"https://graph.example.test/v23.0/me/accounts?after=x": true,
		"HTTPS://graph.example.test/v23.0/me/accounts?after=x": true,
		"http://graph.example.test/v23.0/me/accounts?after=x":  false, // downgrade
		"https://evil.example.test/v23.0/me/accounts?after=x":  false,
		"https://graph.example.test.evil.test/me/accounts":     false,
		"ftp://graph.example.test/x":                           false,
		"//graph.example.test/v23.0/me/accounts":               false,
		"":                                                     false,
	} {
		if _, ok := c.sameHostURL(raw); ok != want {
			t.Errorf("sameHostURL(%q) = %v, want %v", raw, ok, want)
		}
	}
}
