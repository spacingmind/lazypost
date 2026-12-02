package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestLabelsCRUD(t *testing.T) {
	env := newPostsEnv(t, nil, nil)

	// Posts page links to /labels.
	_, postsBody := get(t, env.srv, "/posts")
	if !strings.Contains(postsBody, `href="/labels"`) {
		t.Fatalf("expected /posts header to link to /labels")
	}

	// Create label.
	resp, _ := postsPostForm(t, env.srv, "/labels", url.Values{
		"name":  {"Launch"},
		"color": {"#3b5bdb"},
	})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/labels" {
		t.Fatalf("create label: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Duplicate name shows inline validation error with 422.
	dupResp, dupBody := postsPostForm(t, env.srv, "/labels", url.Values{
		"name":  {"Launch"},
		"color": {"#000000"},
	})
	if dupResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate create = %d, want 422", dupResp.StatusCode)
	}
	if !strings.Contains(dupBody, "already exists") {
		t.Fatalf("expected inline duplicate error, got:\n%s", dupBody)
	}

	// Create a second label so we can test duplicate rename.
	resp, _ = postsPostForm(t, env.srv, "/labels", url.Values{"name": {"Evergreen"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create second label: %d", resp.StatusCode)
	}

	labels, err := env.eng.ListLabels(context.Background())
	if err != nil || len(labels) != 2 {
		t.Fatalf("list labels: %v (len=%d)", err, len(labels))
	}
	first, second := labels[0], labels[1]

	// Duplicate rename shows inline error with 422.
	dupRenResp, dupRenBody := postsPostForm(t, env.srv, fmt.Sprintf("/labels/%d/update", second.ID), url.Values{
		"name": {first.Name},
	})
	if dupRenResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(dupRenBody, "already exists") {
		t.Fatalf("duplicate rename: %d\n%s", dupRenResp.StatusCode, dupRenBody)
	}

	// Valid rename succeeds.
	renResp, _ := postsPostForm(t, env.srv, fmt.Sprintf("/labels/%d/update", first.ID), url.Values{
		"name":  {"Product Launch"},
		"color": {"#1b7f3b"},
	})
	if renResp.StatusCode != http.StatusSeeOther || renResp.Header.Get("Location") != "/labels" {
		t.Fatalf("rename label: %d %s", renResp.StatusCode, renResp.Header.Get("Location"))
	}
	_, listBody := get(t, env.srv, "/labels")
	if !strings.Contains(listBody, "Product Launch") {
		t.Fatalf("expected renamed label in /labels page")
	}

	// GET on update/delete rejected with 405.
	if r, _ := get(t, env.srv, fmt.Sprintf("/labels/%d/update", first.ID)); r.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /labels/{id}/update = %d, want 405", r.StatusCode)
	}
	if r, _ := get(t, env.srv, fmt.Sprintf("/labels/%d/delete", first.ID)); r.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /labels/{id}/delete = %d, want 405", r.StatusCode)
	}

	// Delete succeeds.
	delResp, _ := postsPostForm(t, env.srv, fmt.Sprintf("/labels/%d/delete", first.ID), url.Values{})
	if delResp.StatusCode != http.StatusSeeOther || delResp.Header.Get("Location") != "/labels" {
		t.Fatalf("delete label: %d", delResp.StatusCode)
	}
	remaining, err := env.eng.ListLabels(context.Background())
	if err != nil || len(remaining) != 1 || remaining[0].ID != second.ID {
		t.Fatalf("remaining labels: %+v, err=%v", remaining, err)
	}
}
