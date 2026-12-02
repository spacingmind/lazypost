package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/spacingmind/lazypost/internal/domain"
)

// JSON-RPC 2.0 and MCP error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
)

const (
	latestProtocolVersion = "2025-06-18"
)

var supportedProtocolVersions = []string{
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func errorResponse(id json.RawMessage, code int, message string) *rpcResponse {
	if id == nil {
		id = json.RawMessage("null")
	}
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	}
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type contentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content           []contentItem `json:"content"`
	StructuredContent any           `json:"structuredContent,omitempty"`
	IsError           bool          `json:"isError,omitempty"`
}

// processMessage handles one JSON-RPC message. It returns either a response to
// write, or nil for notifications and client responses (which get 202), plus a
// session id to advertise when initialize created one.
func (h *handler) processMessage(ctx context.Context, raw json.RawMessage) (*rpcResponse, string) {
	var msg rpcRequest
	if err := json.Unmarshal(raw, &msg); err != nil {
		return errorResponse(nil, codeInvalidRequest, "invalid request"), ""
	}
	if msg.Method == "" {
		// A message with result or error and no method is a client response to
		// a server request. We have no server requests, so ignore it.
		if len(msg.Result) > 0 || len(msg.Error) > 0 {
			return nil, ""
		}
		return errorResponse(msg.ID, codeInvalidRequest, "invalid request"), ""
	}
	if msg.ID == nil {
		// Notifications never get a response. notifications/initialized has no
		// side effects; unknown notifications are ignored per JSON-RPC 2.0.
		return nil, ""
	}
	result, sessionID, rerr := h.dispatch(ctx, msg.Method, msg.Params)
	if rerr != nil {
		return errorResponse(msg.ID, rerr.Code, rerr.Message), sessionID
	}
	return &rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: result}, sessionID
}

func (h *handler) dispatch(ctx context.Context, method string, params json.RawMessage) (any, string, *rpcError) {
	switch method {
	case "initialize":
		var p initializeParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, "", &rpcError{Code: codeInvalidParams, Message: "invalid params: " + err.Error()}
			}
		}
		sessionID, err := h.sessions.create()
		if err != nil {
			h.logger.Error("mcp: cannot create session", "error", err)
			return nil, "", &rpcError{Code: codeInternalError, Message: "internal error"}
		}
		result := map[string]any{
			"protocolVersion": negotiateProtocolVersion(p.ProtocolVersion),
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    h.opts.ServerName,
				"version": h.opts.ServerVersion,
			},
		}
		return result, sessionID, nil

	case "notifications/initialized":
		return map[string]any{}, "", nil

	case "ping":
		return map[string]any{}, "", nil

	case "tools/list":
		return map[string]any{"tools": toolList(h.canApprove(ctx))}, "", nil

	case "tools/call":
		var p callToolParams
		if len(params) == 0 {
			return nil, "", &rpcError{Code: codeInvalidParams, Message: "invalid params: name is required"}
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, "", &rpcError{Code: codeInvalidParams, Message: "invalid params: " + err.Error()}
		}
		if p.Name == "" {
			return nil, "", &rpcError{Code: codeInvalidParams, Message: "invalid params: name is required"}
		}
		// Approval tools are hidden from tools/list and cannot be invoked
		// unless the server setting explicitly allows MCP to approve.
		if !isKnownTool(p.Name) || (isApprovalTool(p.Name) && !h.canApprove(ctx)) {
			return nil, "", &rpcError{Code: codeInvalidParams, Message: "unknown tool: " + p.Name}
		}
		value, err := h.callTool(ctx, p.Name, p.Arguments)
		if err != nil {
			msg := h.toolErrorText(p.Name, err)
			return toolResult{
				Content: []contentItem{{Type: "text", Text: msg}},
				IsError: true,
			}, "", nil
		}
		text, err := json.Marshal(value)
		if err != nil {
			h.logger.Error("mcp: cannot encode tool result", "tool", p.Name, "error", err)
			return nil, "", &rpcError{Code: codeInternalError, Message: "internal error"}
		}
		return toolResult{
			Content:           []contentItem{{Type: "text", Text: string(text)}},
			StructuredContent: value,
		}, "", nil

	default:
		return nil, "", &rpcError{Code: codeMethodNotFound, Message: "method not found: " + method}
	}
}

type toolDTO struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func toolList(canApprove bool) []toolDTO {
	defs := toolsFor(canApprove)
	out := make([]toolDTO, 0, len(defs))
	for _, d := range defs {
		out = append(out, toolDTO(d))
	}
	return out
}

// toolErrorText renders a tool failure for an isError result. Validation
// fields are listed explicitly so an agent can fix the request.
func (h *handler) toolErrorText(toolName string, err error) string {
	var ae *argumentError
	if errors.As(err, &ae) {
		return ae.msg
	}
	var ve *domain.ValidationError
	if errors.As(err, &ve) {
		if len(ve.Fields) == 0 {
			return "validation failed"
		}
		keys := make([]string, 0, len(ve.Fields))
		for k := range ve.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+": "+ve.Fields[k])
		}
		return "validation failed: " + strings.Join(parts, "; ")
	}
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return "not found"
	case errors.Is(err, domain.ErrConflict):
		return err.Error()
	case errors.Is(err, domain.ErrUnauthorized):
		return "unauthorized"
	default:
		h.logger.Error("mcp: tool failed", "tool", toolName, "error", err)
		return "internal error"
	}
}

func negotiateProtocolVersion(requested string) string {
	for _, v := range supportedProtocolVersions {
		if requested == v {
			return v
		}
	}
	return latestProtocolVersion
}
