// Package mcp is a client for the Model Context Protocol: it starts or
// connects to an MCP server, lists its tools and calls them. It speaks
// JSON-RPC 2.0 over the two standard transports, stdio (the server is a
// child process; one JSON message per line) and Streamable HTTP (POST, with
// a JSON or an event-stream answer). Only the tools part of the protocol is
// used; requests the server makes of the client are answered with "not
// supported", except ping.
//
// Everything a server sends (tool names, descriptions, results) is
// untrusted: the caller decides what it may do and what the model sees.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
)

// ProtocolVersion is the version clauzette asks for. A server may answer
// with another one; the client then uses that (the tools methods have not
// changed between versions).
const ProtocolVersion = "2025-06-18"

// Tool is a tool as the server lists it.
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Annotations *Annotations   `json:"annotations,omitempty"`
}

// Annotations are the server's hints about a tool. They are only hints from
// an untrusted server: a read-only hint must not be taken as permission.
type Annotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
}

// Destructive reports whether the server says the tool may destroy data.
// Taking that hint only ever makes clauzette more careful. The protocol's
// default for a tool that is not read-only is "destructive", but most
// servers leave the hints out, so only an explicit true counts here.
func (t Tool) Destructive() bool {
	return t.Annotations != nil && t.Annotations.DestructiveHint != nil && *t.Annotations.DestructiveHint
}

// Result is the outcome of a tool call, flattened to text.
type Result struct {
	Text    string
	IsError bool // the tool ran and failed (its message is in Text)
}

// Info is what the server said about itself.
type Info struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Protocol string `json:"-"`
}

// transport carries JSON-RPC messages to one server.
type transport interface {
	// call sends a request and waits for its response.
	call(ctx context.Context, id int64, method string, params any) (json.RawMessage, error)
	// notify sends a notification (no response).
	notify(ctx context.Context, method string, params any) error
	// setProtocol tells the transport the negotiated version (HTTP sends it
	// as a header).
	setProtocol(v string)
	close() error
}

// Client is a connection to one MCP server. Calls may run concurrently.
type Client struct {
	t    transport
	id   atomic.Int64
	Info Info
}

// RPCError is a JSON-RPC error from the server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// message is any JSON-RPC message: a request (method and id), a
// notification (method, no id) or a response (id with result or error).
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func request(id int64, method string, params any) ([]byte, error) {
	m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	return json.Marshal(m)
}

func notification(method string, params any) ([]byte, error) {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		m["params"] = params
	}
	return json.Marshal(m)
}

// answer is the client's reply to a request from the server: ping is
// answered, everything else (sampling, roots, elicitation) is refused.
func answer(m message) []byte {
	var reply map[string]any
	if m.Method == "ping" {
		reply = map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{}}
	} else {
		reply = map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "clauzette does not support " + m.Method}}
	}
	b, _ := json.Marshal(reply)
	return b
}

// idOf reads a response id; clauzette only sends numbers.
func idOf(raw json.RawMessage) (int64, bool) {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	var s string // some servers echo ids as strings
	if err := json.Unmarshal(raw, &s); err == nil {
		var n int64
		if _, err := fmt.Sscan(s, &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	raw, err := c.t.call(ctx, c.id.Add(1), method, params)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: malformed result: %v", method, err)
	}
	return nil
}

// initialize runs the protocol handshake.
func (c *Client) initialize(ctx context.Context, clientVersion string) error {
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      Info   `json:"serverInfo"`
		Capabilities    struct {
			Tools *json.RawMessage `json:"tools"`
		} `json:"capabilities"`
	}
	err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "clauzette", "version": clientVersion},
	}, &res)
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if res.ProtocolVersion == "" {
		return errors.New("initialize: the server named no protocol version")
	}
	c.Info = res.ServerInfo
	c.Info.Protocol = res.ProtocolVersion
	c.t.setProtocol(res.ProtocolVersion)
	if res.Capabilities.Tools == nil {
		return errors.New("the server offers no tools")
	}
	return c.t.notify(ctx, "notifications/initialized", nil)
}

// maxToolPages bounds tools/list paging against a server that never stops.
const maxToolPages = 50

// ListTools returns every tool the server offers.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for page := 0; page < maxToolPages; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.call(ctx, "tools/list", params, &res); err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return nil, fmt.Errorf("tools/list: more than %d pages", maxToolPages)
}

// content is one block of a tool result.
type content struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	MIMEType string `json:"mimeType"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Resource *struct {
		URI      string `json:"uri"`
		MIMEType string `json:"mimeType"`
		Text     string `json:"text"`
		Blob     string `json:"blob"`
	} `json:"resource"`
}

// CallTool calls a tool and flattens its result to text: text blocks as
// they are, embedded text resources with their URI, and a note for images,
// audio and binary data (which are not passed on).
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (Result, error) {
	if args == nil {
		args = map[string]any{}
	}
	var res struct {
		Content           []content       `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return Result{}, err
	}
	var parts []string
	for _, b := range res.Content {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "resource":
			if r := b.Resource; r != nil {
				if r.Text != "" {
					parts = append(parts, "["+r.URI+"]\n"+r.Text)
				} else {
					parts = append(parts, fmt.Sprintf("[binary resource %s (%s) not shown]", r.URI, r.MIMEType))
				}
			}
		case "resource_link":
			parts = append(parts, fmt.Sprintf("[resource link: %s %s]", b.Name, b.URI))
		case "image", "audio":
			parts = append(parts, fmt.Sprintf("[%s (%s) not shown]", b.Type, b.MIMEType))
		default:
			parts = append(parts, fmt.Sprintf("[%s content not shown]", b.Type))
		}
	}
	if len(parts) == 0 && len(res.StructuredContent) > 0 && string(res.StructuredContent) != "null" {
		parts = append(parts, string(res.StructuredContent))
	}
	return Result{Text: strings.Join(parts, "\n"), IsError: res.IsError}, nil
}

// Close ends the connection (for stdio: stops the server process).
func (c *Client) Close() error { return c.t.close() }
