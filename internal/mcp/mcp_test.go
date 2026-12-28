package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary doubles as a stdio MCP server when this is set.
const fakeEnv = "CLAUZETTE_FAKE_MCP"

func TestMain(m *testing.M) {
	if os.Getenv(fakeEnv) == "1" {
		fakeStdio()
		return
	}
	os.Exit(m.Run())
}

// handle answers one request like a small MCP server. ask, if set, is
// called before tools/call "ping_me" answers, to send the client a request.
func handle(m message, ask func()) (any, *RPCError) {
	switch m.Method {
	case "initialize":
		return map[string]any{"protocolVersion": "2025-03-26", "serverInfo": map[string]any{"name": "fake", "version": "1.0"},
			"capabilities": map[string]any{"tools": map[string]any{}}}, nil
	case "tools/list":
		var p struct{ Cursor string }
		json.Unmarshal(m.Params, &p)
		if p.Cursor == "" {
			return map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "Echo text.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
				map[string]any{"name": "wipe", "annotations": map[string]any{"destructiveHint": true, "readOnlyHint": false}},
			}, "nextCursor": "p2"}, nil
		}
		return map[string]any{"tools": []any{map[string]any{"name": "fail"}, map[string]any{"name": "slow"}, map[string]any{"name": "ping_me"}}}, nil
	case "tools/call":
		var p struct {
			Name      string
			Arguments map[string]any
		}
		json.Unmarshal(m.Params, &p)
		switch p.Name {
		case "echo":
			return map[string]any{"content": []any{
				map[string]any{"type": "text", "text": fmt.Sprint(p.Arguments["text"])},
				map[string]any{"type": "image", "mimeType": "image/png", "data": "AAAA"},
			}}, nil
		case "fail":
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": "no such issue"}}, "isError": true}, nil
		case "slow":
			time.Sleep(5 * time.Second)
			return map[string]any{"content": []any{}}, nil
		case "ping_me":
			if ask != nil {
				ask()
			}
			return map[string]any{"structuredContent": map[string]any{"ok": true}}, nil
		}
		return nil, &RPCError{Code: -32602, Message: "unknown tool " + p.Name}
	}
	return nil, &RPCError{Code: -32601, Message: "no method " + m.Method}
}

func reply(m message, res any, e *RPCError) []byte {
	out := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if e != nil {
		out["error"] = e
	} else {
		out["result"] = res
	}
	b, _ := json.Marshal(out)
	return b
}

func fakeStdio() {
	out := bufio.NewWriter(os.Stdout)
	var mu sync.Mutex
	write := func(b []byte) {
		mu.Lock()
		out.Write(append(b, '\n'))
		out.Flush()
		mu.Unlock()
	}
	write([]byte("fake server starting (not JSON)"))
	fmt.Fprintln(os.Stderr, "fake: ready")
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	gotPong := make(chan struct{}, 1)
	for in.Scan() {
		var m message
		if json.Unmarshal(in.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "" { // a response to our ping
			gotPong <- struct{}{}
			continue
		}
		if len(m.ID) == 0 {
			if m.Method == "notifications/cancelled" {
				fmt.Fprintln(os.Stderr, "fake: cancelled")
			}
			continue
		}
		if m.Params != nil && strings.Contains(string(m.Params), `"crash"`) {
			fmt.Fprintln(os.Stderr, "fake: crashing as asked")
			os.Exit(3)
		}
		go func(m message) {
			res, e := handle(m, func() {
				write([]byte(`{"jsonrpc":"2.0","id":"srv-1","method":"ping"}`))
				write([]byte(`{"jsonrpc":"2.0","id":"srv-2","method":"sampling/createMessage","params":{}}`))
				<-gotPong
			})
			write(reply(m, res, e))
		}(m)
	}
}

type plainProcess struct{ cmd *exec.Cmd }

func (p *plainProcess) Start(cmd *exec.Cmd) error { p.cmd = cmd; return cmd.Start() }
func (p *plainProcess) Stop() {
	if p.cmd.Process != nil {
		p.cmd.Process.Kill()
	}
}

func startFake(t *testing.T) *Client {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fakeEnv+"=1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := StartStdio(ctx, cmd, &plainProcess{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func checkTools(t *testing.T, c *Client) {
	t.Helper()
	ctx := context.Background()
	if c.Info.Name != "fake" || c.Info.Protocol != "2025-03-26" {
		t.Errorf("info %+v", c.Info)
	}
	list, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list {
		names = append(names, tl.Name)
	}
	if strings.Join(names, " ") != "echo wipe fail slow ping_me" {
		t.Fatalf("tools over two pages: %v", names)
	}
	if list[0].Destructive() || !list[1].Destructive() {
		t.Errorf("destructive hints: %v %v", list[0].Destructive(), list[1].Destructive())
	}
	res, err := c.CallTool(ctx, "echo", map[string]any{"text": "hello"})
	if err != nil || res.IsError || res.Text != "hello\n[image (image/png) not shown]" {
		t.Errorf("echo: %+v %v", res, err)
	}
	if res, err := c.CallTool(ctx, "fail", nil); err != nil || !res.IsError || res.Text != "no such issue" {
		t.Errorf("fail: %+v %v", res, err)
	}
	var rpc *RPCError
	if _, err := c.CallTool(ctx, "nope", nil); !errors.As(err, &rpc) || rpc.Code != -32602 {
		t.Errorf("unknown tool: %v", err)
	}
	if res, err := c.CallTool(ctx, "ping_me", nil); err != nil || res.Text != `{"ok":true}` {
		t.Errorf("a server request mid-call, then structured content: %+v %v", res, err)
	}
}

func TestStdio(t *testing.T) {
	c := startFake(t)
	checkTools(t, c)

	// concurrent calls are matched to their responses
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			want := fmt.Sprint("n", i)
			res, err := c.CallTool(context.Background(), "echo", map[string]any{"text": want})
			if err != nil || !strings.HasPrefix(res.Text, want+"\n") {
				t.Errorf("call %d: %+v %v", i, res, err)
			}
		}(i)
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.CallTool(ctx, "slow", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("slow call: %v", err)
	}
	if !c.Alive() {
		t.Fatal("the server died")
	}
	_, err := c.CallTool(context.Background(), "echo", map[string]any{"text": "crash"})
	if err == nil || !strings.Contains(err.Error(), "crashing as asked") {
		t.Errorf("a crash is reported with the server's last output: %v", err)
	}
	if c.Alive() {
		t.Error("still alive after a crash")
	}
	if _, err := c.CallTool(context.Background(), "echo", nil); err == nil {
		t.Error("a call to a dead server worked")
	}
}

func TestHTTP(t *testing.T) {
	var mu sync.Mutex
	var sessions, versions []string
	pong := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m message
		json.Unmarshal(b, &m)
		mu.Lock()
		sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		versions = append(versions, r.Header.Get("MCP-Protocol-Version"))
		mu.Unlock()
		if m.Method == "" { // the client's answer to our ping
			pong <- struct{}{}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if m.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "s-1")
		}
		if m.Method == "tools/call" { // answer as an event stream, with a request first
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			res, e := handle(m, func() {
				fmt.Fprintf(w, ": comment\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
				fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"ping\"}\n\n")
				fl.Flush()
				<-pong
			})
			fmt.Fprintf(w, "id: 1\ndata: %s\n\n", reply(m, res, e))
			return
		}
		res, e := handle(m, nil)
		w.Header().Set("Content-Type", "application/json")
		w.Write(reply(m, res, e))
	}))
	defer srv.Close()

	if _, err := DialHTTP(context.Background(), srv.URL, map[string]string{"Authorization": "Bearer wrong"}, nil, "test"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("a refused token: %v", err)
	}
	mu.Lock()
	sessions, versions = nil, nil
	mu.Unlock()
	c, err := DialHTTP(context.Background(), srv.URL, map[string]string{"Authorization": "Bearer k"}, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	checkTools(t, c)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if sessions[0] != "" || versions[0] != "" || sessions[1] != "s-1" || versions[1] != "2025-03-26" {
		t.Errorf("headers after initialize: sessions %v versions %v", sessions, versions)
	}
}
