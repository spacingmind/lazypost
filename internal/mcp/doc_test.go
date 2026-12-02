package mcp

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestMCPToolListDocMatches keeps docs/mcp.md honest: its tool table lists
// exactly the tools the server can advertise (the approval tools included, and
// flagged as conditional), and no page claims a fixed tool count that the
// conditional tools would break.
func TestMCPToolListDocMatches(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "mcp.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)

	row := regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\|(.*)\\|\\s*$")
	documented := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(text, -1) {
		documented[m[1]] = m[2]
	}
	var want []string
	for _, tool := range toolsFor(true) {
		want = append(want, tool.Name)
		if _, ok := documented[tool.Name]; !ok {
			t.Errorf("docs/mcp.md does not list the tool %q", tool.Name)
		}
	}
	var extra []string
	for name := range documented {
		found := false
		for _, w := range want {
			found = found || w == name
		}
		if !found {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Errorf("docs/mcp.md lists tools the server does not have: %v", extra)
	}

	// The approval tools are conditional, and the default tool list agrees.
	for _, name := range []string{"approve_post", "reject_post"} {
		if !strings.Contains(documented[name], "agent_can_approve") {
			t.Errorf("the %s row must say it needs agent_can_approve", name)
		}
		if !isApprovalTool(name) {
			t.Errorf("%s is documented as conditional but is not an approval tool", name)
		}
		for _, tool := range toolsFor(false) {
			if tool.Name == name {
				t.Errorf("%s is listed while agent_can_approve is false", name)
			}
		}
	}
	if got, base := len(toolsFor(true)), len(toolsFor(false)); got != base+2 {
		t.Errorf("approval adds %d tools, want 2", got-base)
	}

	for _, banned := range []string{"exactly 13", "exactly thirteen"} {
		if strings.Contains(strings.ToLower(text), banned) {
			t.Errorf("docs/mcp.md must not claim %q", banned)
		}
	}
	for _, want := range []string{"per_channel_reply_control", "500 characters", "pending_review", "human review", "agent_can_approve"} {
		if !strings.Contains(text, want) {
			t.Errorf("docs/mcp.md does not mention %q", want)
		}
	}
	// What the document says about the argument matches the schema.
	for _, tool := range allTools() {
		if props, _ := tool.InputSchema["properties"].(map[string]any); props["per_channel_text"] != nil && props["per_channel_reply_control"] == nil {
			t.Errorf("%s takes per_channel_text but not per_channel_reply_control", tool.Name)
		}
	}
}
