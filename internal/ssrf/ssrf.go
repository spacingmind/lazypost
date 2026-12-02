// Package ssrf provides an HTTP client hardened against server-side request
// forgery.
//
// The central guarantee is dial-time address vetting: every connection the
// client makes resolves the target host, rejects the connection when *any*
// resolved address is blocked, and then dials one of the vetted IPs directly.
// Resolving and dialling in the same step defeats DNS rebinding, where a name
// resolves to a public address during validation and to a private one when the
// actual connection is made. Redirects go through the same dialer, so a public
// URL cannot bounce the client to a private address either.
//
// The client ignores HTTP(S) proxies from the environment: a proxy would make
// the vetting dialer connect to the proxy instead of the target and silently
// bypass the guard.
package ssrf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Sentinel errors. They are wrapped with context where useful; use errors.Is
// to test for them.
var (
	// ErrBlocked means the URL or one of its resolved addresses is not allowed.
	ErrBlocked = errors.New("ssrf: blocked address")
	// ErrInvalidURL means the URL is malformed or uses a forbidden scheme or
	// contains userinfo.
	ErrInvalidURL = errors.New("ssrf: invalid url")
	// ErrTooManyRedirects means the redirect chain exceeded MaxRedirects.
	ErrTooManyRedirects = errors.New("ssrf: too many redirects")
	// ErrBodyTooLarge means the response body exceeded the configured cap.
	ErrBodyTooLarge = errors.New("ssrf: response body too large")
)

const (
	defaultTimeout      = 15 * time.Second
	defaultMaxRedirects = 3
)

// Resolver is the subset of *net.Resolver the guard needs. Tests inject a fake
// to simulate hostile DNS answers.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Options configures NewClient and NewFetcher. The zero value is safe: a 15s
// timeout, at most 3 redirects, http and https only, and every non-public
// address blocked.
type Options struct {
	// Timeout bounds the whole request, including redirects and body reads.
	// Default 15s.
	Timeout time.Duration
	// MaxRedirects is the number of redirect hops that may be followed.
	// Default 3. A negative value disables redirects entirely.
	MaxRedirects int
	// MaxBodyBytes caps the response body for NewFetcher. Zero means no cap at
	// the client level; Fetch still accepts a per-call cap.
	MaxBodyBytes int64
	// Resolver is used for hostname lookups. Defaults to net.DefaultResolver.
	Resolver Resolver
	// AllowPrivate relaxes the classifier for tests: it permits loopback and
	// private (RFC 1918 / IPv6 ULA) addresses so tests can use httptest
	// servers. It does NOT permit link-local, metadata, multicast or other
	// blocked ranges. Never set it in production.
	AllowPrivate bool
	// AllowedSchemes defaults to http and https.
	AllowedSchemes []string
}

func (o Options) withDefaults() Options {
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.MaxRedirects == 0 {
		o.MaxRedirects = defaultMaxRedirects
	}
	if o.Resolver == nil {
		o.Resolver = net.DefaultResolver
	}
	if len(o.AllowedSchemes) == 0 {
		o.AllowedSchemes = []string{"http", "https"}
	}
	normalized := make([]string, len(o.AllowedSchemes))
	for i, s := range o.AllowedSchemes {
		normalized[i] = strings.ToLower(s)
	}
	o.AllowedSchemes = normalized
	return o
}

// NewClient returns an *http.Client whose dialer vets every resolved address
// and which revalidates scheme and host on every redirect hop.
func NewClient(opts Options) *http.Client {
	o := opts.withDefaults()

	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Environment proxies would connect to the proxy, not the target, and
	// bypass dial-time vetting entirely. Force direct connections.
	tr.Proxy = nil
	tr.DialContext = (&guard{resolver: o.Resolver, allowPrivate: o.AllowPrivate}).DialContext

	c := &http.Client{
		Transport: tr,
		Timeout:   o.Timeout,
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if o.MaxRedirects < 0 || len(via) > o.MaxRedirects {
			return ErrTooManyRedirects
		}
		// Blocked IPs are still caught at dial time; here we only need to
		// enforce the URL shape so a redirect cannot switch scheme or smuggle
		// credentials.
		return validateURLShape(req.URL, o.AllowedSchemes)
	}
	return c
}

// ValidateURL performs early, cheap validation: http/https only, no userinfo,
// a non-empty host, and literal (including legacy numeric) IPs are checked
// immediately. Hostnames are not resolved here; the dialer is authoritative.
func ValidateURL(raw string) error {
	return validateURL(raw, []string{"http", "https"})
}

func validateURL(raw string, schemes []string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%w: empty url", ErrInvalidURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	if err := validateURLShape(u, schemes); err != nil {
		return err
	}
	host := u.Hostname()
	if ip := parseIPLiteral(host); ip != nil {
		if isBlockedIP(ip.IP, false) {
			return fmt.Errorf("%w: %s", ErrBlocked, ip.IP)
		}
		return nil
	}
	if ip := parseLegacyIPv4(host); ip != nil {
		if isBlockedIP(ip, false) {
			return fmt.Errorf("%w: %s", ErrBlocked, ip)
		}
	}
	return nil
}

func validateURLShape(u *url.URL, schemes []string) error {
	if u == nil {
		return fmt.Errorf("%w: nil url", ErrInvalidURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: userinfo is not allowed", ErrInvalidURL)
	}
	scheme := strings.ToLower(u.Scheme)
	allowed := false
	for _, s := range schemes {
		if scheme == s {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("%w: scheme %q is not allowed", ErrInvalidURL, u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("%w: missing host", ErrInvalidURL)
	}
	return nil
}

// guard is the dial-time enforcement point.
type guard struct {
	resolver     Resolver
	allowPrivate bool
	dialer       net.Dialer
}

func (g *guard) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot split address %q: %w", ErrInvalidURL, address, err)
	}
	addrs, err := g.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	// Reject if *any* answer is blocked: a hostile resolver can otherwise race
	// a public and a private answer and win on a later connection.
	for _, addr := range addrs {
		if isBlockedIP(addr.IP, g.allowPrivate) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrBlocked, host, addr.IP)
		}
	}
	var lastErr error
	for _, addr := range addrs {
		// Dial the vetted IP, never the name, so the resolver cannot answer
		// differently between the check and the connect.
		conn, err := g.dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("ssrf: dial %s: %w", host, lastErr)
}

func (g *guard) resolve(ctx context.Context, host string) ([]net.IPAddr, error) {
	if ip := parseIPLiteral(host); ip != nil {
		return []net.IPAddr{*ip}, nil
	}
	// Browsers and inet_aton accept decimal, octal and hex IPv4 spellings that
	// net.ParseIP rejects. Resolve them ourselves so they cannot slip past the
	// classifier (http://2130706433/ is 127.0.0.1).
	if ip := parseLegacyIPv4(host); ip != nil {
		return []net.IPAddr{{IP: ip}}, nil
	}
	addrs, err := g.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("ssrf: resolve %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: %q has no addresses", ErrBlocked, host)
	}
	return addrs, nil
}

// Fetcher downloads URLs through an SSRF-safe client and caps the body size.
// It is what the core service uses for media import by URL.
type Fetcher struct {
	Client       *http.Client
	MaxBodyBytes int64
	allowPrivate bool
}

// NewFetcher builds a Fetcher around a fresh guarded client.
func NewFetcher(opts Options) *Fetcher {
	o := opts.withDefaults()
	return &Fetcher{Client: NewClient(o), MaxBodyBytes: o.MaxBodyBytes, allowPrivate: o.AllowPrivate}
}

// Fetch downloads rawURL. When maxBytes > 0 the returned body fails with
// ErrBodyTooLarge as soon as more than maxBytes have been read; when it is 0
// the Fetcher's MaxBodyBytes applies.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string, maxBytes int64) (io.ReadCloser, string, error) {
	if maxBytes <= 0 {
		maxBytes = f.MaxBodyBytes
	}
	return f.fetch(ctx, rawURL, maxBytes)
}

func (f *Fetcher) fetch(ctx context.Context, rawURL string, maxBytes int64) (io.ReadCloser, string, error) {
	if err := f.validate(rawURL); err != nil {
		return nil, "", err
	}
	return fetch(ctx, f.Client, rawURL, maxBytes)
}

// validate applies the same checks as ValidateURL, except that a Fetcher built
// with AllowPrivate (tests only) lets loopback/private literals through to the
// dialer, which enforces the same relaxation.
func (f *Fetcher) validate(rawURL string) error {
	if f.allowPrivate {
		u, err := url.Parse(rawURL)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidURL, err)
		}
		return validateURLShape(u, []string{"http", "https"})
	}
	return ValidateURL(rawURL)
}

// Fetch validates rawURL, downloads it through client (which must be one built
// by NewClient), and returns the body and Content-Type. Bodies larger than
// maxBytes are rejected. Status codes outside 2xx are errors.
func Fetch(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) (io.ReadCloser, string, error) {
	if err := ValidateURL(rawURL); err != nil {
		return nil, "", err
	}
	return fetch(ctx, client, rawURL, maxBytes)
}

func fetch(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) (io.ReadCloser, string, error) {
	if client == nil {
		return nil, "", fmt.Errorf("%w: nil http client", ErrInvalidURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	req.Header.Set("User-Agent", "lazypost")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("ssrf: fetch: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, "", fmt.Errorf("ssrf: fetch: unexpected status %d", resp.StatusCode)
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		_ = resp.Body.Close()
		return nil, "", ErrBodyTooLarge
	}
	contentType := resp.Header.Get("Content-Type")
	if maxBytes <= 0 {
		return resp.Body, contentType, nil
	}
	return &limitedBody{rc: resp.Body, max: maxBytes}, contentType, nil
}

// limitedBody enforces a byte cap while streaming; it never buffers the body.
type limitedBody struct {
	rc    io.ReadCloser
	max   int64
	total int64
}

func (l *limitedBody) Read(p []byte) (int, error) {
	n, err := l.rc.Read(p)
	l.total += int64(n)
	if l.total > l.max {
		return 0, ErrBodyTooLarge
	}
	return n, err
}

func (l *limitedBody) Close() error { return l.rc.Close() }

// parseIPLiteral parses a literal IPv4/IPv6 address, keeping an IPv6 zone.
func parseIPLiteral(host string) *net.IPAddr {
	zone := ""
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host, zone = host[:i], host[i+1:]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	return &net.IPAddr{IP: ip, Zone: zone}
}

// parseLegacyIPv4 understands inet_aton's numeric IPv4 forms: a single 32-bit
// number, two-, three- or four-part forms, each part decimal, octal (leading
// zero) or hexadecimal (0x). It returns nil for ordinary hostnames.
func parseLegacyIPv4(host string) net.IP {
	if host == "" {
		return nil
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return nil
	}
	nums := make([]uint64, len(parts))
	for i, p := range parts {
		n, ok := parseNumericPart(p)
		if !ok {
			return nil
		}
		nums[i] = n
	}
	var v uint64
	switch len(nums) {
	case 1:
		if nums[0] > 0xffffffff {
			return nil
		}
		v = nums[0]
	case 2:
		if nums[0] > 0xff || nums[1] > 0xffffff {
			return nil
		}
		v = nums[0]<<24 | nums[1]
	case 3:
		if nums[0] > 0xff || nums[1] > 0xff || nums[2] > 0xffff {
			return nil
		}
		v = nums[0]<<24 | nums[1]<<16 | nums[2]
	case 4:
		for _, n := range nums {
			if n > 0xff {
				return nil
			}
		}
		v = nums[0]<<24 | nums[1]<<16 | nums[2]<<8 | nums[3]
	default:
		return nil
	}
	//nolint:gosec // v is bounded to 32 bits by the cases above.
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func parseNumericPart(p string) (uint64, bool) {
	if p == "" {
		return 0, false
	}
	base := 10
	digits := p
	switch {
	case len(p) > 2 && (p[:2] == "0x" || p[:2] == "0X"):
		base, digits = 16, p[2:]
	case len(p) > 1 && p[0] == '0':
		base, digits = 8, p[1:]
	}
	if digits == "" {
		return 0, true // "0"
	}
	n, err := strconv.ParseUint(digits, base, 32)
	if err != nil {
		return 0, false
	}
	return n, true
}

// isBlockedIP reports whether ip is unsuitable as a request target.
func isBlockedIP(ip net.IP, allowPrivate bool) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return isBlockedV4(v4, allowPrivate)
	}
	ip16 := ip.To16()
	if ip16 == nil {
		return true
	}
	if isLoopbackV6(ip16) {
		return !allowPrivate // ::1
	}

	// NAT64 64:ff9b::/96 carries an embedded IPv4 address.
	if ip16[0] == 0x00 && ip16[1] == 0x64 && ip16[2] == 0xff && ip16[3] == 0x9b &&
		ip16[4] == 0 && ip16[5] == 0 && ip16[6] == 0 && ip16[7] == 0 &&
		ip16[8] == 0 && ip16[9] == 0 && ip16[10] == 0 && ip16[11] == 0 {
		return isBlockedV4(net.IP(ip16[12:16]), allowPrivate)
	}
	// 6to4 2002::/16 embeds the IPv4 address in the next 32 bits.
	if ip16[0] == 0x20 && ip16[1] == 0x02 {
		return isBlockedV4(net.IP(ip16[2:6]), allowPrivate)
	}
	// Deprecated IPv4-compatible ::a.b.c.d (but not :: or ::1).
	if isZeroBytes(ip16[:12]) && !isZeroBytes(ip16[12:]) {
		return isBlockedV4(net.IP(ip16[12:16]), allowPrivate)
	}

	if allowPrivate {
		// Permit only loopback and ULA; link-local and metadata stay blocked.
		if isLoopbackV6(ip16) || ip16[0]&0xfe == 0xfc {
			return false
		}
	}
	switch {
	case isZeroBytes(ip16):
		return true // ::
	case isLoopbackV6(ip16):
		return true // ::1
	case ip16[0]&0xfe == 0xfc:
		return true // fc00::/7 unique local
	case ip16[0] == 0xfe && ip16[1]&0xc0 == 0x80:
		return true // fe80::/10 link-local
	case ip16[0] == 0xfe && ip16[1]&0xc0 == 0xc0:
		return true // fec0::/10 deprecated site-local
	case ip16[0] == 0xff:
		return true // ff00::/8 multicast
	case ip16[0] == 0x00 && ip16[1] == 0x64 && ip16[2] == 0xff && ip16[3] == 0x9b && ip16[4] == 0x00 && ip16[5] == 0x01:
		return true // 64:ff9b:1::/48 local-use NAT64 (RFC 8215): not a public destination
	case ip16[0] == 0x01 && ip16[1] == 0x00 && isZeroBytes(ip16[2:8]):
		return true // 100::/64 discard-only
	case ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x0d && ip16[3] == 0xb8:
		return true // 2001:db8::/32 documentation
	}
	return false
}

func isBlockedV4(ip net.IP, allowPrivate bool) bool {
	ip = ip.To4()
	if ip == nil {
		return true
	}
	if allowPrivate {
		if isLoopbackV4(ip) || isPrivateV4(ip) {
			return false
		}
	}
	b0, b1, b2, b3 := ip[0], ip[1], ip[2], ip[3]
	switch {
	case b0 == 0: // 0.0.0.0/8 "this network" / unspecified
		return true
	case b0 == 10: // 10/8
		return true
	case b0 == 172 && b1&0xf0 == 16: // 172.16/12
		return true
	case b0 == 192 && b1 == 168: // 192.168/16
		return true
	case b0 == 100 && b1&0xc0 == 64: // 100.64/10 CGNAT
		return true
	case b0 == 127: // 127/8 loopback
		return true
	case b0 == 169 && b1 == 254: // 169.254/16 link-local incl. metadata
		return true
	case b0 == 192 && b1 == 0 && b2 == 0: // 192.0.0/24 IETF protocol assignments
		return true
	case b0 == 192 && b1 == 0 && b2 == 2: // 192.0.2/24 TEST-NET-1
		return true
	case b0 == 198 && b1 == 18 || b0 == 198 && b1 == 19: // 198.18/15 benchmarking
		return true
	case b0 == 198 && b1 == 51 && b2 == 100: // 198.51.100/24 TEST-NET-2
		return true
	case b0 == 203 && b1 == 0 && b2 == 113: // 203.0.113/24 TEST-NET-3
		return true
	case b0 == 192 && b1 == 88 && b2 == 99: // 192.88.99/24 6to4 relay anycast
		return true
	case b0 >= 224: // 224/4 multicast, 240/4 reserved, broadcast
		return true
	}
	_ = b3
	return false
}

func isLoopbackV4(ip net.IP) bool { return ip[0] == 127 }
func isPrivateV4(ip net.IP) bool {
	return ip[0] == 10 ||
		(ip[0] == 172 && ip[1]&0xf0 == 16) ||
		(ip[0] == 192 && ip[1] == 168)
}
func isLoopbackV6(ip net.IP) bool {
	for i := 0; i < 15; i++ {
		if ip[i] != 0 {
			return false
		}
	}
	return ip[15] == 1
}
func isZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
