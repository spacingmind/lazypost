package domain

import (
	"fmt"
	"strings"
	"testing"
)

func mkMedia(mime string, size int64) Media {
	return Media{Mime: mime, Size: size}
}

func TestLimits(t *testing.T) {
	for _, tc := range []struct {
		n         Network
		maxText   int
		maxImages int
	}{
		{NetworkX, 280, 4},
		{NetworkInstagram, 2200, 10},
		{NetworkFacebookPage, 63206, 10},
		{NetworkThreads, 500, 20},
	} {
		l := Limits(tc.n)
		if l.MaxText != tc.maxText || l.MaxImages != tc.maxImages {
			t.Fatalf("Limits(%s) = %+v, want text %d images %d", tc.n, l, tc.maxText, tc.maxImages)
		}
	}
	if got := Limits(Network("tiktok")); got.MaxText != 0 || got.MaxImages != 0 {
		t.Fatalf("unknown network must return zero limits, got %+v", got)
	}
}

func TestXWeightedLength(t *testing.T) {
	fam := "Family \U0001F468\u200D\U0001F469\u200D\U0001F467" // man+ZWJ+woman+ZWJ+girl
	for _, tc := range []struct {
		name string
		in   string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "hello world", 11},
		{"cjk", "日本語のテキスト", 16},
		{"single emoji", "\U0001F680", 2},
		{"zwj family counts members only", fam, 7 + 2 + 2 + 2},
		{"mixed", "hi \U0001F680", 5},
		{"at the limit", strings.Repeat("a", 280), 280},
		{"fullwidth", "ＡＢＣ", 6},
	} {
		if got := XWeightedLength(tc.in); got != tc.want {
			t.Errorf("%s: XWeightedLength(%q) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
	if got := XWeightedLength(strings.Repeat("a", 281)); got != 281 {
		t.Errorf("over the limit: got %d", got)
	}
}

func TestXURLCountsAs23(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want int
	}{
		{"one url", "https://example.com/a/very/long/path?with=query", 23},
		{"short url", "https://x.co", 23},
		{"www url", "go to www.example.com now", 6 + 23 + 4},
		{"two urls", "https://a.example https://b.example", 23 + 1 + 23},
		{"url plus cjk", "見て https://example.com/x", 5 + 23},
		{"no scheme no match", "example.com/path", 16},
		{"text only", "no links here", 13},
		{"case insensitive scheme", "HTTPS://EXAMPLE.COM", 23},
	} {
		if got := XWeightedLength(tc.in); got != tc.want {
			t.Errorf("%s: XWeightedLength(%q) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestXValidation(t *testing.T) {
	media := []Media{mkMedia("image/jpeg", 100)}
	cases := []struct {
		name  string
		text  string
		media []Media
		bad   []string // field keys that must be reported
	}{
		{"empty text without media", "", nil, []string{"text"}},
		{"empty text with media is fine", "", media, nil},
		{"text only is fine", "hello", nil, nil},
		{"too long", strings.Repeat("a", 281), nil, []string{"text"}},
		{"urls buy room", "https://example.com/" + strings.Repeat("a", 300), nil, nil},
		{"five images", "hi", []Media{
			mkMedia("image/jpeg", 1), mkMedia("image/png", 1), mkMedia("image/gif", 1),
			mkMedia("image/webp", 1), mkMedia("image/jpeg", 1),
		}, []string{"media"}},
		{"bad mime", "hi", []Media{mkMedia("image/bmp", 1)}, []string{"media[0]"}},
		{"too big", "hi", []Media{mkMedia("image/jpeg", 5<<20+1)}, []string{"media[0]"}},
		{"ok image", "hi", []Media{mkMedia("image/jpeg", 5<<20)}, nil},
	}
	for _, tc := range cases {
		fields := ValidateForNetwork(NetworkX, tc.text, tc.media)
		if len(fields) != len(tc.bad) {
			t.Errorf("%s: got %v, want %v", tc.name, fields, tc.bad)
			continue
		}
		for _, k := range tc.bad {
			if _, ok := fields[k]; !ok {
				t.Errorf("%s: missing field %q in %v", tc.name, k, fields)
			}
		}
	}
}

func TestInstagramRequiresImage(t *testing.T) {
	if f := ValidateForNetwork(NetworkInstagram, "caption", nil); len(f) != 1 || f["media"] == "" {
		t.Fatalf("instagram without image: got %v", f)
	}
	if f := ValidateForNetwork(NetworkInstagram, "caption", []Media{mkMedia("image/jpeg", 100)}); len(f) != 0 {
		t.Fatalf("instagram with one jpeg: got %v", f)
	}
	// GIFs are not accepted for Instagram image posts.
	if f := ValidateForNetwork(NetworkInstagram, "", []Media{mkMedia("image/gif", 100)}); len(f) != 1 || f["media[0]"] == "" {
		t.Fatalf("instagram with gif: got %v", f)
	}
	// Caption at exactly the limit.
	if f := ValidateForNetwork(NetworkInstagram, strings.Repeat("あ", 2200), []Media{mkMedia("image/jpeg", 100)}); len(f) != 0 {
		t.Fatalf("2200-char caption: got %v", f)
	}
	if f := ValidateForNetwork(NetworkInstagram, strings.Repeat("a", 2201), []Media{mkMedia("image/jpeg", 100)}); len(f) != 1 || f["text"] == "" {
		t.Fatalf("2201-char caption: got %v", f)
	}
	if f := ValidateForNetwork(NetworkInstagram, "", []Media{mkMedia("image/png", 8<<20+1)}); len(f) != 1 || f["media[0]"] == "" {
		t.Fatalf("oversize image: got %v", f)
	}
}

func TestInstagramCarouselMax10(t *testing.T) {
	ten := make([]Media, 10)
	for i := range ten {
		ten[i] = mkMedia("image/jpeg", 100)
	}
	if f := ValidateForNetwork(NetworkInstagram, "", ten); len(f) != 0 {
		t.Fatalf("10-image carousel: got %v", f)
	}
	eleven := append(ten, mkMedia("image/jpeg", 100))
	if f := ValidateForNetwork(NetworkInstagram, "", eleven); len(f) != 1 || f["media"] == "" {
		t.Fatalf("11-image carousel: got %v", f)
	}
}

func TestFacebookTextLimit(t *testing.T) {
	if f := ValidateForNetwork(NetworkFacebookPage, strings.Repeat("a", 63206), nil); len(f) != 0 {
		t.Fatalf("63206 chars: got %v", f)
	}
	if f := ValidateForNetwork(NetworkFacebookPage, strings.Repeat("a", 63207), nil); len(f) != 1 || f["text"] == "" {
		t.Fatalf("63207 chars: got %v", f)
	}
	if f := ValidateForNetwork(NetworkFacebookPage, "", nil); len(f) != 1 || f["text"] == "" {
		t.Fatalf("empty post: got %v", f)
	}
	if f := ValidateForNetwork(NetworkFacebookPage, "", []Media{mkMedia("image/jpeg", 1)}); len(f) != 0 {
		t.Fatalf("photo only: got %v", f)
	}
	if f := ValidateForNetwork(NetworkFacebookPage, "", []Media{mkMedia("image/tiff", 1)}); len(f) != 1 || f["media[0]"] == "" {
		t.Fatalf("bad mime: got %v", f)
	}
}

func TestThreadsTextLimitCharacters(t *testing.T) {
	// Threads allows 500 characters; ASCII letters count one each.
	if f := ValidateForNetwork(NetworkThreads, strings.Repeat("a", 500), nil); len(f) != 0 {
		t.Fatalf("500 characters: got %v", f)
	}
	if f := ValidateForNetwork(NetworkThreads, strings.Repeat("a", 501), nil); len(f) != 1 || f["text"] == "" {
		t.Fatalf("501 characters: got %v", f)
	}
	if got := ThreadsTextLength(strings.Repeat("a", 500)); got != 500 {
		t.Fatalf("ThreadsTextLength = %d, want 500", got)
	}
	// No URL shortening: a long URL counts every character.
	longURL := "https://example.com/" + strings.Repeat("x", 490)
	if got := ThreadsTextLength(longURL); got != len(longURL) {
		t.Fatalf("URL length = %d, want %d", got, len(longURL))
	}
}

func TestThreadsVietnameseTextLimit(t *testing.T) {
	// ế (U+1EBF) is three UTF-8 bytes but one character to Threads.
	if got := ThreadsTextLength("ế"); got != 1 {
		t.Fatalf("ThreadsTextLength(ế) = %d, want 1", got)
	}
	if f := ValidateForNetwork(NetworkThreads, strings.Repeat("ế", 500), nil); len(f) != 0 {
		t.Fatalf("500 Vietnamese characters: got %v", f)
	}
	if f := ValidateForNetwork(NetworkThreads, strings.Repeat("ế", 501), nil); len(f) != 1 || f["text"] == "" {
		t.Fatalf("501 Vietnamese characters: got %v", f)
	}
}

func TestThreadsEmojiCountsAsUTF8Bytes(t *testing.T) {
	// 🚀 is one code point, four UTF-8 bytes, and costs four characters.
	if got := ThreadsTextLength("\U0001F680"); got != 4 {
		t.Fatalf("ThreadsTextLength(rocket) = %d, want 4", got)
	}
	if f := ValidateForNetwork(NetworkThreads, strings.Repeat("a", 496)+"\U0001F680", nil); len(f) != 0 {
		t.Fatalf("496 letters + emoji (500): got %v", f)
	}
	if f := ValidateForNetwork(NetworkThreads, strings.Repeat("a", 497)+"\U0001F680", nil); len(f) != 1 || f["text"] == "" {
		t.Fatalf("497 letters + emoji (501): got %v", f)
	}
}

func TestThreadsCarouselLimit(t *testing.T) {
	if f := ValidateForNetwork(NetworkThreads, "", nil); len(f) != 1 || f["text"] == "" {
		t.Fatalf("text post without text: got %v", f)
	}
	if f := ValidateForNetwork(NetworkThreads, "text", nil); len(f) != 0 {
		t.Fatalf("text-only post: got %v", f)
	}
	for _, n := range []int{1, 2, 20} {
		media := make([]Media, n)
		for i := range media {
			media[i] = mkMedia("image/jpeg", 100)
		}
		if f := ValidateForNetwork(NetworkThreads, "caption", media); len(f) != 0 {
			t.Fatalf("%d images: got %v", n, f)
		}
	}
	tooMany := make([]Media, 21)
	for i := range tooMany {
		tooMany[i] = mkMedia("image/jpeg", 100)
	}
	if f := ValidateForNetwork(NetworkThreads, "caption", tooMany); len(f) != 1 || f["media"] == "" {
		t.Fatalf("21 images: got %v", f)
	}
	if f := ValidateForNetwork(NetworkThreads, "", []Media{mkMedia("image/gif", 100)}); len(f) != 1 || f["media[0]"] == "" {
		t.Fatalf("gif image: got %v", f)
	}
}

func TestValidateForNetworkUnknown(t *testing.T) {
	f := ValidateForNetwork(Network("myspace"), "", nil)
	if len(f) != 1 || !strings.Contains(f["network"], "myspace") {
		t.Fatalf("unknown network: got %v", f)
	}
}

func TestValidateForNetworkFieldPaths(t *testing.T) {
	// The service prefixes these keys with "targets[i].", so keep them flat.
	f := ValidateForNetwork(NetworkInstagram, "", []Media{mkMedia("image/gif", 100), mkMedia("image/gif", 100)})
	if _, ok := f["media[1]"]; !ok {
		t.Fatalf("expected per-item field media[1], got %v", f)
	}
	_ = fmt.Sprint(f)
}

func TestThreadsTextLengthCountsZeroWidthJoiner(t *testing.T) {
	// man + ZWJ + woman + ZWJ + girl: three 4-byte emoji and two 3-byte joiners.
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467"
	if got := ThreadsTextLength(family); got != 3*4+2*3 {
		t.Fatalf("ThreadsTextLength(family) = %d, want %d", got, 3*4+2*3)
	}
}
