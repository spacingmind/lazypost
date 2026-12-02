package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type toolEnvelope struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

type postView struct {
	ID          int64      `json:"id"`
	Status      string     `json:"status"`
	Text        string     `json:"text"`
	ScheduledAt *time.Time `json:"scheduled_at"`
}

func testNow() time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
}

func newTestServer(t *testing.T, svc core.Service, opts Options) *httptest.Server {
	t.Helper()
	if opts.Now == nil {
		opts.Now = testNow
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	ts := httptest.NewServer(New(svc, opts))
	t.Cleanup(ts.Close)
	return ts
}

// testReply is the subset of http.Response the tests need. Returning this
// instead of *http.Response keeps the response body's lifecycle inside send.
type testReply struct {
	StatusCode int
	Header     http.Header
}

func send(t *testing.T, ts *httptest.Server, method string, payload any, headers map[string]string) (*testReply, []byte) {
	t.Helper()
	var body io.Reader
	switch v := payload.(type) {
	case nil:
	case []byte:
		body = bytes.NewReader(v)
	case string:
		body = strings.NewReader(v)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, ts.URL+"/mcp", body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return &testReply{StatusCode: resp.StatusCode, Header: resp.Header.Clone()}, data
}

func authHeaders(extra map[string]string) map[string]string {
	h := map[string]string{"Authorization": "Bearer " + fakeToken}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

func rpcMessage(id any, method string, params any) map[string]any {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	return m
}

func toolCall(id int, name string, args any) map[string]any {
	return rpcMessage(id, "tools/call", map[string]any{"name": name, "arguments": args})
}

func decodeEnvelope(t *testing.T, body []byte) rpcEnvelope {
	t.Helper()
	var env rpcEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode envelope %q: %v", body, err)
	}
	return env
}

func decodeTool(t *testing.T, body []byte) toolEnvelope {
	t.Helper()
	env := decodeEnvelope(t, body)
	if env.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %d %s", env.Error.Code, env.Error.Message)
	}
	var tool toolEnvelope
	if err := json.Unmarshal(env.Result, &tool); err != nil {
		t.Fatalf("decode tool result %q: %v", env.Result, err)
	}
	return tool
}

func initializeSession(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	resp, body := send(t, ts, http.MethodPost, rpcMessage(1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	}), authHeaders(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d, body %s", resp.StatusCode, body)
	}
	session := resp.Header.Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("initialize did not issue Mcp-Session-Id")
	}
	return session
}

func TestMCPInitializeAndListTools(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	resp, body := send(t, ts, http.MethodPost, rpcMessage(1, "initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	}), authHeaders(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d, body %s", resp.StatusCode, body)
	}
	session := resp.Header.Get("Mcp-Session-Id")
	if session == "" {
		t.Fatal("initialize did not issue Mcp-Session-Id")
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools struct {
				ListChanged bool `json:"listChanged"`
			} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	env := decodeEnvelope(t, body)
	if env.Error != nil {
		t.Fatalf("initialize error: %d %s", env.Error.Code, env.Error.Message)
	}
	if err := json.Unmarshal(env.Result, &init); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Errorf("protocolVersion = %q, want 2025-03-26", init.ProtocolVersion)
	}
	if init.Capabilities.Tools.ListChanged {
		t.Error("tools.listChanged = true, want false")
	}
	if init.ServerInfo.Name != "lazypost" {
		t.Errorf("serverInfo.name = %q, want lazypost", init.ServerInfo.Name)
	}

	resp, body = send(t, ts, http.MethodPost, rpcMessage(2, "tools/list", nil), authHeaders(map[string]string{"Mcp-Session-Id": session}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list status = %d, body %s", resp.StatusCode, body)
	}
	env = decodeEnvelope(t, body)
	if env.Error != nil {
		t.Fatalf("tools/list error: %d %s", env.Error.Code, env.Error.Message)
	}
	var listed struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &listed); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	want := []string{
		"list_channels", "create_post", "schedule_post", "add_to_queue", "list_posts",
		"get_post", "update_post", "cancel_post", "delete_post", "upload_media_from_url",
		"get_queue", "set_queue", "list_labels",
	}
	if len(listed.Tools) != len(want) {
		t.Fatalf("got %d tools, want %d", len(listed.Tools), len(want))
	}
	got := make(map[string]bool, len(listed.Tools))
	for _, tool := range listed.Tools {
		got[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("%s inputSchema type = %v, want object", tool.Name, tool.InputSchema["type"])
		}
		if tool.InputSchema["additionalProperties"] != false {
			t.Errorf("%s inputSchema additionalProperties = %v, want false", tool.Name, tool.InputSchema["additionalProperties"])
		}
		if _, ok := tool.InputSchema["properties"].(map[string]any); !ok {
			t.Errorf("%s inputSchema properties is not an object", tool.Name)
		}
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("missing tool %q", name)
		}
	}
}

func TestMCPRequiresBearer(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	resp, body := send(t, ts, http.MethodPost, rpcMessage(1, "ping", nil), nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
	if !strings.Contains(string(body), "unauthorized") {
		t.Errorf("body = %s, want unauthorized", body)
	}

	resp, _ = send(t, ts, http.MethodPost, rpcMessage(1, "ping", nil), map[string]string{"Authorization": "Bearer wrong"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", resp.StatusCode)
	}
}

func TestMCPCreateAndSchedulePost(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})
	session := initializeSession(t, ts)
	headers := authHeaders(map[string]string{"Mcp-Session-Id": session})

	_, body := send(t, ts, http.MethodPost, toolCall(2, "create_post", map[string]any{
		"text":        "hello from MCP",
		"channel_ids": []int64{1},
	}), headers)
	createdTool := decodeTool(t, body)
	if createdTool.IsError {
		t.Fatalf("create_post error: %s", createdTool.Content[0].Text)
	}
	var created postView
	if err := json.Unmarshal(createdTool.StructuredContent, &created); err != nil {
		t.Fatalf("decode create_post: %v", err)
	}
	if created.ID == 0 || created.Status != string(domain.PostDraft) {
		t.Fatalf("created post = %+v, want a draft with an id", created)
	}

	want, err := time.Parse(time.RFC3339, "2026-02-03T04:05:06Z")
	if err != nil {
		t.Fatal(err)
	}
	_, body = send(t, ts, http.MethodPost, toolCall(3, "schedule_post", map[string]any{
		"post_id":      created.ID,
		"scheduled_at": "2026-02-03T04:05:06Z",
	}), headers)
	scheduledTool := decodeTool(t, body)
	if scheduledTool.IsError {
		t.Fatalf("schedule_post error: %s", scheduledTool.Content[0].Text)
	}
	var scheduled postView
	if err := json.Unmarshal(scheduledTool.StructuredContent, &scheduled); err != nil {
		t.Fatalf("decode schedule_post: %v", err)
	}
	if scheduled.Status != string(domain.PostScheduled) {
		t.Errorf("scheduled status = %q, want scheduled", scheduled.Status)
	}
	if scheduled.ScheduledAt == nil || !scheduled.ScheduledAt.Equal(want) {
		t.Errorf("scheduled_at = %v, want %v", scheduled.ScheduledAt, want)
	}

	svc.mu.Lock()
	if len(svc.updateInputs) != 1 {
		svc.mu.Unlock()
		t.Fatalf("service saw %d updates, want 1", len(svc.updateInputs))
	}
	in := svc.updateInputs[0]
	svc.mu.Unlock()
	if in.Mode == nil || *in.Mode != core.ModeSchedule {
		t.Errorf("update mode = %v, want schedule", in.Mode)
	}
	if in.ScheduledAt == nil || !in.ScheduledAt.Equal(want) {
		t.Errorf("service scheduled_at = %v, want %v", in.ScheduledAt, want)
	}

	_, body = send(t, ts, http.MethodPost, toolCall(4, "get_post", map[string]any{"post_id": created.ID}), headers)
	gotTool := decodeTool(t, body)
	if gotTool.IsError {
		t.Fatalf("get_post error: %s", gotTool.Content[0].Text)
	}
	var got postView
	if err := json.Unmarshal(gotTool.StructuredContent, &got); err != nil {
		t.Fatalf("decode get_post: %v", err)
	}
	if got.Status != string(domain.PostScheduled) || got.ScheduledAt == nil || !got.ScheduledAt.Equal(want) {
		t.Errorf("get_post = %+v, want scheduled at %v", got, want)
	}
}

func TestMCPAddToQueue(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	_, body := send(t, ts, http.MethodPost, toolCall(1, "add_to_queue", map[string]any{
		"text":        "queued post",
		"channel_ids": []int64{1},
	}), authHeaders(nil))
	tool := decodeTool(t, body)
	if tool.IsError {
		t.Fatalf("add_to_queue error: %s", tool.Content[0].Text)
	}
	var post postView
	if err := json.Unmarshal(tool.StructuredContent, &post); err != nil {
		t.Fatalf("decode add_to_queue: %v", err)
	}
	if post.Status != string(domain.PostQueued) {
		t.Errorf("status = %q, want queued", post.Status)
	}

	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.createInputs) != 1 {
		t.Fatalf("service saw %d creates, want 1", len(svc.createInputs))
	}
	if svc.createInputs[0].Mode != core.ModeQueue {
		t.Errorf("mode = %q, want queue", svc.createInputs[0].Mode)
	}
}

func TestMCPToolDescriptionsStateLimits(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	_, body := send(t, ts, http.MethodPost, rpcMessage(1, "tools/list", nil), authHeaders(nil))
	env := decodeEnvelope(t, body)
	if env.Error != nil {
		t.Fatalf("tools/list error: %d %s", env.Error.Code, env.Error.Message)
	}
	var listed struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &listed); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	for _, tool := range listed.Tools {
		for _, want := range []string{"280", "23", "2200", "4 images"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("%s description does not mention %q: %s", tool.Name, want, tool.Description)
			}
		}
	}
}

func TestMCPToolErrorsAreReported(t *testing.T) {
	svc := newFakeService()
	svc.createErr = &domain.ValidationError{Fields: map[string]string{
		"targets[0].text": "too long for X",
	}}
	ts := newTestServer(t, svc, Options{})

	_, body := send(t, ts, http.MethodPost, toolCall(1, "create_post", map[string]any{
		"text":        strings.Repeat("x", 300),
		"channel_ids": []int64{1},
	}), authHeaders(nil))
	tool := decodeTool(t, body)
	if !tool.IsError {
		t.Fatal("expected isError result")
	}
	if len(tool.Content) != 1 || tool.Content[0].Type != "text" {
		t.Fatalf("content = %+v, want one text item", tool.Content)
	}
	text := tool.Content[0].Text
	if !strings.Contains(text, "targets[0].text") || !strings.Contains(text, "too long for X") {
		t.Errorf("error text = %q, want field and message", text)
	}
}

func TestMCPRejectsBadOrigin(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{
		BaseURL:        "https://lazypost.example",
		AllowedOrigins: []string{"https://allowed.example"},
	})

	resp, _ := send(t, ts, http.MethodPost, rpcMessage(1, "ping", nil), authHeaders(map[string]string{
		"Origin": "https://evil.example",
	}))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin status = %d, want 403", resp.StatusCode)
	}

	resp, _ = send(t, ts, http.MethodPost, rpcMessage(2, "ping", nil), authHeaders(map[string]string{
		"Origin": "https://allowed.example",
	}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("allowed origin status = %d, want 200", resp.StatusCode)
	}

	resp, _ = send(t, ts, http.MethodPost, rpcMessage(3, "ping", nil), authHeaders(map[string]string{
		"Origin": "https://lazypost.example",
	}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("base origin status = %d, want 200", resp.StatusCode)
	}

	resp, _ = send(t, ts, http.MethodPost, rpcMessage(4, "ping", nil), authHeaders(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("absent origin status = %d, want 200", resp.StatusCode)
	}
}

func TestMCPNotificationsReturn202(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	resp, body := send(t, ts, http.MethodPost, rpcMessage(nil, "notifications/initialized", nil), authHeaders(nil))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification status = %d, want 202; body %s", resp.StatusCode, body)
	}
	if len(body) != 0 {
		t.Errorf("notification body = %q, want empty", body)
	}

	resp, body = send(t, ts, http.MethodPost, rpcMessage(nil, "some/unknown-notification", nil), authHeaders(nil))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("unknown notification status = %d, want 202; body %s", resp.StatusCode, body)
	}

	resp, body = send(t, ts, http.MethodPost, map[string]any{"jsonrpc": "2.0", "id": 9, "result": map[string]any{}}, authHeaders(nil))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("client response status = %d, want 202; body %s", resp.StatusCode, body)
	}
}

func TestMCPBatchRequests(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	batch := []any{
		rpcMessage(1, "ping", nil),
		rpcMessage(2, "tools/list", nil),
		rpcMessage(nil, "notifications/initialized", nil),
	}
	resp, body := send(t, ts, http.MethodPost, batch, authHeaders(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("batch status = %d, want 200; body %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var envs []rpcEnvelope
	if err := json.Unmarshal(body, &envs); err != nil {
		t.Fatalf("decode batch response %q: %v", body, err)
	}
	if len(envs) != 2 {
		t.Fatalf("batch returned %d responses, want 2", len(envs))
	}
	if string(envs[0].ID) != "1" || envs[0].Error != nil {
		t.Errorf("first response = %+v, want id 1 without error", envs[0])
	}
	if string(envs[1].ID) != "2" || envs[1].Error != nil {
		t.Errorf("second response = %+v, want id 2 without error", envs[1])
	}
}

func TestMCPUnknownMethod(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	_, body := send(t, ts, http.MethodPost, rpcMessage(7, "does/not/exist", nil), authHeaders(nil))
	env := decodeEnvelope(t, body)
	if env.Error == nil || env.Error.Code != codeMethodNotFound {
		t.Fatalf("error = %+v, want code %d", env.Error, codeMethodNotFound)
	}
	if string(env.ID) != "7" {
		t.Errorf("id = %s, want 7", env.ID)
	}
}

func TestMCPInvalidJSON(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	resp, body := send(t, ts, http.MethodPost, []byte("{not json"), authHeaders(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", resp.StatusCode, body)
	}
	env := decodeEnvelope(t, body)
	if env.Error == nil || env.Error.Code != codeParseError {
		t.Fatalf("error = %+v, want code %d", env.Error, codeParseError)
	}
	if string(env.ID) != "null" {
		t.Errorf("id = %s, want null", env.ID)
	}
}

func TestMCPSessionLifecycle(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})
	session := initializeSession(t, ts)

	resp, body := send(t, ts, http.MethodDelete, nil, authHeaders(map[string]string{"Mcp-Session-Id": session}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d, want 200; body %s", resp.StatusCode, body)
	}

	resp, _ = send(t, ts, http.MethodPost, rpcMessage(1, "ping", nil), authHeaders(map[string]string{"Mcp-Session-Id": session}))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("ping after delete status = %d, want 404", resp.StatusCode)
	}

	resp, _ = send(t, ts, http.MethodDelete, nil, authHeaders(map[string]string{"Mcp-Session-Id": "deadbeef"}))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete unknown status = %d, want 404", resp.StatusCode)
	}
}

func TestMCPUnknownArgumentRejected(t *testing.T) {
	svc := newFakeService()
	ts := newTestServer(t, svc, Options{})

	_, body := send(t, ts, http.MethodPost, toolCall(1, "create_post", map[string]any{
		"text":        "hi",
		"channel_ids": []int64{1},
		"bogus":       true,
	}), authHeaders(nil))
	tool := decodeTool(t, body)
	if !tool.IsError {
		t.Fatal("expected isError for unknown argument")
	}
	if !strings.Contains(tool.Content[0].Text, "bogus") {
		t.Errorf("error text = %q, want it to name bogus", tool.Content[0].Text)
	}

	_, body = send(t, ts, http.MethodPost, toolCall(2, "create_post", map[string]any{
		"text":        "hi",
		"channel_ids": "one",
	}), authHeaders(nil))
	tool = decodeTool(t, body)
	if !tool.IsError {
		t.Fatal("expected isError for wrong argument type")
	}
	if !strings.Contains(tool.Content[0].Text, "channel_ids") {
		t.Errorf("error text = %q, want it to name channel_ids", tool.Content[0].Text)
	}
}

// TestMCPBatchSizeIsCapped: one request cannot smuggle an unbounded number of
// tool calls past the per-request limits.
func TestMCPBatchSizeIsCapped(t *testing.T) {
	ts := newTestServer(t, newFakeService(), Options{RateLimitPerMinute: -1})
	big := make([]any, 0, maxBatch+1)
	for i := 0; i <= maxBatch; i++ {
		big = append(big, rpcMessage(i+1, "ping", nil))
	}
	_, body := send(t, ts, http.MethodPost, big, authHeaders(nil))
	env := decodeEnvelope(t, body)
	if env.Error == nil || !strings.Contains(env.Error.Message, "batch too large") {
		t.Fatalf("a %d-message batch must be rejected, got %s", len(big), body)
	}
	// Exactly the maximum is fine.
	if resp, body := send(t, ts, http.MethodPost, big[:maxBatch], authHeaders(nil)); resp.StatusCode != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(string(body)), "[") {
		t.Fatalf("a %d-message batch must be served: %d %s", maxBatch, resp.StatusCode, body)
	}
}

// TestMCPRateLimit: requests are limited per token (a batch is charged per
// message) and answered with 429 + Retry-After.
func TestMCPRateLimit(t *testing.T) {
	ts := newTestServer(t, newFakeService(), Options{RateLimitPerMinute: 5})
	for i := 0; i < 5; i++ {
		if resp, body := send(t, ts, http.MethodPost, rpcMessage(i+1, "ping", nil), authHeaders(nil)); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d inside the budget: %d %s", i+1, resp.StatusCode, body)
		}
	}
	resp, _ := send(t, ts, http.MethodPost, rpcMessage(99, "ping", nil), authHeaders(nil))
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("the 6th request must be limited: %d retry-after=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	// A batch is charged per message: 3 messages exceed what is left.
	ts2 := newTestServer(t, newFakeService(), Options{RateLimitPerMinute: 5})
	for i := 0; i < 4; i++ { // 4 used, 1 left
		send(t, ts2, http.MethodPost, rpcMessage(i+1, "ping", nil), authHeaders(nil))
	}
	batch := []any{rpcMessage(1, "ping", nil), rpcMessage(2, "ping", nil), rpcMessage(3, "ping", nil)}
	if resp, _ := send(t, ts2, http.MethodPost, batch, authHeaders(nil)); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a 3-message batch with 1 token left must be limited, got %d", resp.StatusCode)
	}
}
