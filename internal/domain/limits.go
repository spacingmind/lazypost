package domain

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// NetworkLimits is a network's headline posting rule set. It backs the
// composer's live character counter and the MCP tool descriptions; the full
// per-network validation lives in ValidateForNetwork.
type NetworkLimits struct {
	// MaxText is the text limit. X counts weighted characters (see
	// XWeightedLength); Instagram and Facebook count characters. 0 = unknown.
	MaxText int
	// MaxImages is the maximum number of images per post. 0 = no images.
	MaxImages int
}

// Limits returns the limits of n. Unknown networks return zero values.
func Limits(n Network) NetworkLimits {
	switch n {
	case NetworkX:
		return NetworkLimits{MaxText: 280, MaxImages: 4}
	case NetworkInstagram:
		return NetworkLimits{MaxText: 2200, MaxImages: 10}
	case NetworkFacebookPage:
		return NetworkLimits{MaxText: 63206, MaxImages: 10}
	}
	return NetworkLimits{}
}

// Network-specific limits. Sources: X API weighted character counting
// (t.co wrapping), Instagram content publishing docs, Facebook Page feed limits.
const (
	xMaxWeightedLength = 280
	xMaxImages         = 4
	xMaxImageBytes     = 5 << 20 // 5 MB per image
	igMaxCaption       = 2200
	igMaxImages        = 10
	igMaxImageBytes    = 8 << 20 // 8 MB per image
	fbMaxText          = 63206
	fbMaxImages        = 10
)

// urlPattern matches http(s) URLs and bare www. links; X shortens every one
// of them to a 23-character t.co link.
var urlPattern = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s]+`)

// XWeightedLength returns the weighted length of text as X counts it:
// every URL counts as 23 whatever its real length, characters in the CJK
// ideograph and emoji ranges count 2, zero-width joiners and variation
// selectors count 0, and everything else counts 1. The ranges are a
// deliberate approximation of twitter-text's weights: the whole CJK blocks
// and the common emoji planes (Supplementary Symbols and Pictographs,
// Miscellaneous Symbols and Dingbats) weigh 2.
func XWeightedLength(text string) int {
	total := 0
	last := 0
	for _, loc := range urlPattern.FindAllStringIndex(text, -1) {
		total += weightedRunes(text[last:loc[0]]) + 23
		last = loc[1]
	}
	return total + weightedRunes(text[last:])
}

func weightedRunes(s string) int {
	n := 0
	for _, r := range s {
		n += runeWeight(r)
	}
	return n
}

func runeWeight(r rune) int {
	switch {
	case r == 0x200B || r == 0x200C || r == 0x200D, // ZWSP, ZWNJ, ZWJ
		r >= 0xFE00 && r <= 0xFE0F, // variation selectors
		r >= 0x200E && r <= 0x200F: // LRM / RLM marks
		return 0
	case heavyRune(r):
		return 2
	default:
		return 1
	}
}

var heavyRanges = [][2]rune{
	{0x1100, 0x115F},   // Hangul Jamo
	{0x2E80, 0x303E},   // CJK radicals, Kangxi, CJK symbols
	{0x3041, 0x33FF},   // Hiragana, Katakana, CJK compatibility
	{0x3400, 0x4DBF},   // CJK Extension A
	{0x4E00, 0x9FFF},   // CJK Unified Ideographs
	{0xA000, 0xA4CF},   // Yi
	{0xAC00, 0xD7A3},   // Hangul syllables
	{0xF900, 0xFADF},   // CJK Compatibility Ideographs
	{0xFE10, 0xFE19},   // vertical forms
	{0xFE30, 0xFE6F},   // CJK Compatibility Forms
	{0xFF00, 0xFF60},   // fullwidth forms
	{0xFFE0, 0xFFE6},   // fullwidth signs
	{0x20000, 0x2FFFD}, // CJK Extension B..F
	{0x30000, 0x3FFFD}, // CJK Extension G..
	// Emoji (approximation: whole common emoji planes weigh 2).
	{0x1F300, 0x1FAFF}, // Supplementary Symbols and Pictographs
	{0x2600, 0x27BF},   // Miscellaneous Symbols, Dingbats
	{0x2B00, 0x2B5F},   // stars and other pictographic symbols
}

func heavyRune(r rune) bool {
	for _, rg := range heavyRanges {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	return false
}

// ValidateForNetwork checks text and media against a network's posting rules
// and returns field -> message for every violation (empty map = valid).
// Field paths are relative to the target being validated (e.g. "text",
// "media[1]"); the service prefixes them with "targets[i].".
//
// X: 280 weighted characters, at most 4 images, JPEG/PNG/WebP/GIF only,
// at most 5 MB per image, and empty text with no media is invalid.
//
// Instagram: 1..10 images (carousel), caption up to 2200 characters,
// JPEG recommended; PNG and WebP are accepted too (Meta transcodes both to
// JPEG on upload), at most 8 MB per image.
//
// Facebook Page: text up to 63206 characters, at most 10 photos,
// and text or media is required.
func ValidateForNetwork(n Network, text string, media []Media) map[string]string {
	fields := map[string]string{}
	switch n {
	case NetworkX:
		validateX(text, media, fields)
	case NetworkInstagram:
		validateInstagram(text, media, fields)
	case NetworkFacebookPage:
		validateFacebook(text, media, fields)
	default:
		fields["network"] = fmt.Sprintf("unknown network %q", string(n))
	}
	return fields
}

func validateX(text string, media []Media, fields map[string]string) {
	if strings.TrimSpace(text) == "" && len(media) == 0 {
		fields["text"] = "an X post needs text or at least one image"
	}
	if w := XWeightedLength(text); w > xMaxWeightedLength {
		fields["text"] = fmt.Sprintf("X text is %d weighted characters; the limit is %d (URLs count as 23, CJK/emoji characters as 2)", w, xMaxWeightedLength)
	}
	if len(media) > xMaxImages {
		fields["media"] = fmt.Sprintf("X allows at most %d images per post", xMaxImages)
	}
	for i, m := range media {
		f := fmt.Sprintf("media[%d]", i)
		switch m.Mime {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
		default:
			fields[f] = "X accepts JPEG, PNG, WebP and GIF images only"
			continue
		}
		if m.Size > xMaxImageBytes {
			fields[f] = fmt.Sprintf("image is %d bytes; X allows at most 5 MB per image", m.Size)
		}
	}
}

func validateInstagram(text string, media []Media, fields map[string]string) {
	if len(media) == 0 {
		fields["media"] = "Instagram posts require at least one image"
	}
	if len(media) > igMaxImages {
		fields["media"] = fmt.Sprintf("Instagram carousels hold at most %d images", igMaxImages)
	}
	if rc := utf8.RuneCountInString(text); rc > igMaxCaption {
		fields["text"] = fmt.Sprintf("caption is %d characters; Instagram allows %d", rc, igMaxCaption)
	}
	for i, m := range media {
		f := fmt.Sprintf("media[%d]", i)
		switch m.Mime {
		case "image/jpeg", "image/png", "image/webp":
		default:
			fields[f] = "Instagram accepts JPEG (recommended), PNG and WebP images"
			continue
		}
		if m.Size > igMaxImageBytes {
			fields[f] = fmt.Sprintf("image is %d bytes; Instagram allows at most 8 MB per image", m.Size)
		}
	}
}

func validateFacebook(text string, media []Media, fields map[string]string) {
	if strings.TrimSpace(text) == "" && len(media) == 0 {
		fields["text"] = "a Facebook post needs text or at least one photo"
	}
	if rc := utf8.RuneCountInString(text); rc > fbMaxText {
		fields["text"] = fmt.Sprintf("text is %d characters; Facebook allows %d", rc, fbMaxText)
	}
	if len(media) > fbMaxImages {
		fields["media"] = fmt.Sprintf("Facebook allows at most %d photos per post", fbMaxImages)
	}
	for i, m := range media {
		f := fmt.Sprintf("media[%d]", i)
		switch m.Mime {
		case "image/jpeg", "image/png", "image/gif":
		default:
			fields[f] = "Facebook accepts JPEG, PNG and GIF images"
		}
	}
}
