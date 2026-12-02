package ssrf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(t *testing.T, opts Options) *http.Client {
	t.Helper()
	if opts.Timeout == 0 {
		opts.Timeout = 3 * time.Second
	}
	return NewClient(opts)
}

func TestSSRFBlocksPrivateRanges(t *testing.T) {
	client := testClient(t, Options{})

	blocked := []string{
		"http://127.0.0.1:9/",
		"http://127.1.2.3:9/",
		"http://2130706433:9/",         // decimal 127.0.0.1
		"http://0177.0.0.1:9/",         // octal 127.0.0.1
		"http://0x7f.0.0.1:9/",         // hex 127.0.0.1
		"http://0x7f000001:9/",         // hex 127.0.0.1
		"http://10.0.0.1:9/",           // private
		"http://172.16.0.1:9/",         // private
		"http://172.31.255.255:9/",     // private upper bound
		"http://192.168.1.1:9/",        // private
		"http://169.254.169.254/",      // link-local cloud metadata
		"http://100.64.0.1:9/",         // CGNAT
		"http://100.127.255.255:9/",    // CGNAT upper bound
		"http://0.0.0.0:9/",            // unspecified
		"http://224.0.0.1:9/",          // multicast
		"http://239.255.255.250:9/",    // SSDP multicast
		"http://255.255.255.255/",      // broadcast
		"http://192.0.0.1/",            // IETF protocol assignments
		"http://198.18.0.1/",           // benchmarking
		"http://240.0.0.1/",            // reserved
		"http://[::1]:9/",              // IPv6 loopback
		"http://[::]:9/",               // IPv6 unspecified
		"http://[::ffff:127.0.0.1]:9/", // IPv4-mapped loopback
		"http://[::ffff:10.0.0.1]:9/",  // IPv4-mapped private
		"http://[fc00::1]:9/",          // IPv6 ULA
		"http://[fd12:3456::1]:9/",     // IPv6 ULA
		"http://[fe80::1]:9/",          // IPv6 link-local
		"http://[ff02::1]:9/",          // IPv6 multicast
		"http://[64:ff9b::7f00:1]:9/",  // NAT64 -> 127.0.0.1
		"http://[64:ff9b::a00:1]:9/",   // NAT64 -> 10.0.0.1
		"http://[fec0::1]:9/",          // deprecated site-local
		"http://[64:ff9b:1::1]:9/",     // local-use NAT64 (RFC 8215)
		"http://[100::1]:9/",           // discard-only prefix
		"http://[2002:7f00:1::]:9/",    // 6to4 -> 127.0.0.1
		"http://[2002:c0a8:101::]:9/",  // 6to4 -> 192.168.1.1
		"http://localhost:9/",          // resolves to loopback
	}
	for _, raw := range blocked {
		t.Run(raw, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, raw, nil)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatalf("expected %s to be blocked, got status %d", raw, resp.StatusCode)
			}
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("expected ErrBlocked, got %v", err)
			}
		})
	}
}

func TestValidateURL(t *testing.T) {
	ok := []string{
		"https://example.com/hook",
		"http://example.com:8080/path?q=1",
		"https://8.8.8.8/",
		"http://[2606:4700:4700::1111]/",
	}
	for _, raw := range ok {
		if err := ValidateURL(raw); err != nil {
			t.Errorf("ValidateURL(%q) = %v, want nil", raw, err)
		}
	}

	invalid := []struct {
		raw  string
		want error
	}{
		{"", ErrInvalidURL},
		{"ftp://example.com/", ErrInvalidURL},
		{"file:///etc/passwd", ErrInvalidURL},
		{"https://user:pass@example.com/", ErrInvalidURL},
		{"https:///nohost", ErrInvalidURL},
		{"http://127.0.0.1/", ErrBlocked},
		{"http://169.254.169.254/latest/meta-data/", ErrBlocked},
		{"http://2130706433/", ErrBlocked},
		{"http://[::ffff:127.0.0.1]/", ErrBlocked},
		{"http://[64:ff9b::7f00:1]/", ErrBlocked},
	}
	for _, tc := range invalid {
		if err := ValidateURL(tc.raw); !errors.Is(err, tc.want) {
			t.Errorf("ValidateURL(%q) = %v, want %v", tc.raw, err, tc.want)
		}
	}
}

// TestSSRFBlocksDNSRebinding proves the address decision is made from the
// answer used for connecting, not from an earlier validation lookup. The fake
// resolver returns a public and a private answer for the same name; because
// any blocked answer rejects the connection, a rebinding resolver cannot win.
func TestSSRFBlocksDNSRebinding(t *testing.T) {
	t.Run("mixed answers", func(t *testing.T) {
		var calls atomic.Int32
		res := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			calls.Add(1)
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("127.0.0.1")},
			}, nil
		})
		client := testClient(t, Options{Resolver: res})
		resp, err := client.Get("http://rebind.test:9/")
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected mixed DNS answers to be blocked")
		}
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked for mixed DNS answers, got %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("resolver called %d times, want exactly 1 dial-time lookup", calls.Load())
		}
	})

	t.Run("private answer", func(t *testing.T) {
		res := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("10.1.2.3")}}, nil
		})
		client := testClient(t, Options{Resolver: res})
		resp, err := client.Get("http://evil.test:9/")
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected private DNS answer to be blocked")
		}
		if !errors.Is(err, ErrBlocked) || !strings.Contains(err.Error(), "10.1.2.3") {
			t.Fatalf("expected ErrBlocked naming 10.1.2.3, got %v", err)
		}
	})

	t.Run("vetted ip is dialled directly", func(t *testing.T) {
		// Point the name at the test listener's address; the guard must use the
		// resolved IP and the request must succeed.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}))
		defer srv.Close()
		u := strings.TrimPrefix(srv.URL, "http://") // 127.0.0.1:port
		_, port, _ := net.SplitHostPort(u)
		res := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		})
		client := testClient(t, Options{Resolver: res, AllowPrivate: true})
		resp, err := client.Get("http://rebind.test:" + port + "/")
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if string(body) != "ok" {
			t.Fatalf("body = %q, want ok", body)
		}
	})
}

type resolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (f resolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestSSRFBlocksRedirectToPrivate(t *testing.T) {
	t.Run("metadata ip", func(t *testing.T) {
		var targetHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		}))
		defer srv.Close()

		// AllowPrivate lets the test reach the loopback server; link-local and
		// metadata addresses remain blocked.
		client := testClient(t, Options{AllowPrivate: true})
		resp, err := client.Get(srv.URL)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected redirect to metadata IP to be blocked")
		}
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected redirect to metadata IP to be blocked, got %v", err)
		}
		if targetHits.Load() != 1 {
			t.Fatalf("redirect origin hits = %d, want 1", targetHits.Load())
		}
	})

	t.Run("bad scheme", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "ftp://example.com/file", http.StatusFound)
		}))
		defer srv.Close()

		client := testClient(t, Options{AllowPrivate: true})
		resp, err := client.Get(srv.URL)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected redirect scheme rejection")
		}
		if !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("expected redirect scheme rejection, got %v", err)
		}
	})
}

func TestSSRFRedirectLimit(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	defer srv.Close()

	client := testClient(t, Options{AllowPrivate: true, MaxRedirects: 2})
	resp, err := client.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected redirect limit error")
	}
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("expected ErrTooManyRedirects, got %v", err)
	}
	// Initial request plus two followed redirects.
	if hits.Load() != 3 {
		t.Fatalf("server hits = %d, want 3", hits.Load())
	}
}

func TestSSRFAllowsPublicHTTPS(t *testing.T) {
	public := []string{
		"8.8.8.8",
		"1.1.1.1",
		"93.184.216.34",
		"203.0.114.1", // just outside TEST-NET-3
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
		"2a00:1450:4001:80b::200e",
	}
	for _, s := range public {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("bad test IP %q", s)
		}
		if isBlockedIP(ip, false) {
			t.Errorf("isBlockedIP(%s) = true, want false", s)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "hello")
	}))
	defer srv.Close()

	f := NewFetcher(Options{AllowPrivate: true})
	body, contentType, err := f.Fetch(context.Background(), srv.URL, 1024)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	defer func() { _ = body.Close() }()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("body = %q, want hello", got)
	}
	if !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("content type = %q", contentType)
	}
}

func TestSSRFSizeCap(t *testing.T) {
	t.Run("content length", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "4096")
			_, _ = w.Write(make([]byte, 4096))
		}))
		defer srv.Close()
		f := NewFetcher(Options{AllowPrivate: true})
		_, _, err := f.Fetch(context.Background(), srv.URL, 100)
		if !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("expected ErrBodyTooLarge from Content-Length, got %v", err)
		}
	})

	t.Run("streamed body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Flushing forces chunked encoding, so the cap must be enforced
			// while streaming rather than from Content-Length.
			w.(http.Flusher).Flush()
			_, _ = w.Write(make([]byte, 64*1024))
		}))
		defer srv.Close()
		f := NewFetcher(Options{AllowPrivate: true})
		body, _, err := f.Fetch(context.Background(), srv.URL, 100)
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		defer func() { _ = body.Close() }()
		_, err = io.ReadAll(body)
		if !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("expected ErrBodyTooLarge while streaming, got %v", err)
		}
	})
}

func TestSSRFIgnoresEnvProxy(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "proxy should not be used", http.StatusBadGateway)
	}))
	defer proxy.Close()

	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("https_proxy", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "direct")
	}))
	defer srv.Close()

	client := testClient(t, Options{AllowPrivate: true})
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("request through guarded client: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "direct" {
		t.Fatalf("body = %q, want direct", body)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("environment proxy was used %d time(s)", proxyHits.Load())
	}
}

func TestFetchValidation(t *testing.T) {
	f := NewFetcher(Options{AllowPrivate: true})

	t.Run("blocked literal rejected before dial", func(t *testing.T) {
		_, _, err := f.Fetch(context.Background(), "http://169.254.169.254/", 10)
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked, got %v", err)
		}
	})

	t.Run("non-2xx", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", http.StatusTeapot)
		}))
		defer srv.Close()
		_, _, err := f.Fetch(context.Background(), srv.URL, 10)
		if err == nil || !strings.Contains(err.Error(), "418") {
			t.Fatalf("expected status error, got %v", err)
		}
	})

	t.Run("no max bytes streams", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(make([]byte, 128*1024))
		}))
		defer srv.Close()
		body, _, err := f.Fetch(context.Background(), srv.URL, 0)
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		defer func() { _ = body.Close() }()
		n, err := io.Copy(io.Discard, body)
		if err != nil {
			t.Fatalf("Copy: %v", err)
		}
		if n != 128*1024 {
			t.Fatalf("read %d bytes, want %d", n, 128*1024)
		}
	})
}

func TestIPClassifierDocumentsBlockedRanges(t *testing.T) {
	// Spot-check ranges that are easy to get wrong, plus the AllowPrivate
	// relaxation boundary.
	cases := []struct {
		ip      string
		allow   bool
		blocked bool
	}{
		{"127.0.0.1", true, false},
		{"10.0.0.5", true, false},
		{"192.168.0.1", true, false},
		{"169.254.169.254", true, true},
		{"100.64.0.1", true, true},
		{"::1", true, false},
		{"fd00::1", true, false},
		{"fe80::1", true, true},
		{"8.8.8.8", false, false},
		{"8.8.8.8", true, false},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("%s/allow=%v", tc.ip, tc.allow)
		t.Run(name, func(t *testing.T) {
			got := isBlockedIP(net.ParseIP(tc.ip), tc.allow)
			if got != tc.blocked {
				t.Fatalf("isBlockedIP(%s, %v) = %v, want %v", tc.ip, tc.allow, got, tc.blocked)
			}
		})
	}
}
