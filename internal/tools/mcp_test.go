package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMCPToolName(t *testing.T) {
	if n := mcpToolName("git-hub", "create issue/v2"); n != "git-hub__create_issue_v2" {
		t.Errorf("%q", n)
	}
	long := mcpToolName("server", strings.Repeat("x", 100))
	other := mcpToolName("server", strings.Repeat("x", 99)+"y")
	if len(long) != mcpMaxName || long == other {
		t.Errorf("long names: %q %q", long, other)
	}
}

// fakeMCP is a minimal Streamable HTTP MCP server with two tools.
func fakeMCP(t *testing.T, calls *[]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&m)
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var res any
		switch m.Method {
		case "initialize":
			res = map[string]any{"protocolVersion": "2025-06-18", "serverInfo": map[string]any{"name": "docs", "version": "2"}, "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			res = map[string]any{"tools": []any{
				map[string]any{"name": "search", "description": "Search the docs.", "annotations": map[string]any{"readOnlyHint": true}},
				map[string]any{"name": "delete_page", "description": "Delete a page.", "annotations": map[string]any{"destructiveHint": true}},
			}}
		case "tools/call":
			*calls = append(*calls, m.Params.Name)
			text := "found: " + strings.Repeat("é", 50)
			res = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": m.Params.Name == "delete_page"}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": res})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMCPTools(t *testing.T) {
	var calls []string
	srv := fakeMCP(t, &calls)
	specs := []MCPServerSpec{
		{Name: "docs", URL: srv.URL, ReadOnly: []string{"search"}},
		{Name: "down", URL: "http://127.0.0.1:1/mcp"},
		{Name: "nokey", URL: srv.URL, APIKeyEnv: "CLAUZETTE_TEST_UNSET_KEY"},
	}
	servers, list, warnings := StartMCP(context.Background(), specs, t.TempDir(), "test", 40)
	defer servers.Close()
	if len(warnings) != 2 || !strings.Contains(warnings[0], "down is not available") || !strings.Contains(warnings[1], "CLAUZETTE_TEST_UNSET_KEY is not set") {
		t.Fatalf("warnings: %q", warnings)
	}
	if len(list) != 2 {
		t.Fatalf("tools: %d", len(list))
	}
	search, del := list[0].(*MCPTool), list[1].(*MCPTool)
	if search.Name() != "docs__search" || search.Risk() != ReadOnly {
		t.Errorf("search: %s %v", search.Name(), search.Risk())
	}
	if del.Risk() != Destructive {
		t.Errorf("a destructive hint: %v", del.Risk())
	}
	if !strings.Contains(search.Description(), `MCP server "docs"`) || !strings.Contains(search.Description(), "Search the docs.") {
		t.Errorf("description: %s", search.Description())
	}
	if p := search.Parameters(); p["type"] != "object" {
		t.Errorf("parameters without a schema: %v", p)
	}

	act, err := search.Prepare(context.Background(), Args{"q": "install"})
	if err != nil || act.Summary != `docs: search {"q":"install"}` {
		t.Fatalf("prepare: %+v %v", act, err)
	}
	out, err := act.Run(context.Background())
	if err != nil || !strings.HasPrefix(out, "found: ") || !strings.Contains(out, "bytes omitted") {
		t.Errorf("run, cut to 40 bytes: %q %v", out, err)
	}
	if s := strings.SplitN(out, "\n", 2)[0]; !utf8Valid(s) {
		t.Errorf("cut inside a character: %q", s)
	}
	act, _ = del.Prepare(context.Background(), Args{})
	if _, err := act.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "found") {
		t.Errorf("isError becomes an error: %v", err)
	}
	if strings.Join(calls, ",") != "search,delete_page" {
		t.Errorf("calls: %v", calls)
	}
	r := servers.Report()
	for _, want := range []string{"docs  (" + srv.URL + ")", "server docs 2, protocol 2025-06-18; 2 calls", "tools: docs__search, docs__delete_page", "down", "not available"} {
		if !strings.Contains(r, want) {
			t.Errorf("report lacks %q:\n%s", want, r)
		}
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "?") == s }

// A stdio server gets the workspace as its directory and only the keys
// named for it; one that exits is started again on the next call.
func TestMCPStdioRestart(t *testing.T) {
	sh := posixShell(t)
	t.Setenv("CLAUZETTE_TEST_SECRET", "s3cret-value")
	t.Setenv("CLAUZETTE_TEST_OWN", "own-token")
	HideEnv("CLAUZETTE_TEST_SECRET", "CLAUZETTE_TEST_OWN")
	t.Cleanup(func() { HideEnv() })
	// a shell MCP server: answers initialize and tools/list, then reports its
	// environment and directory on the first call and exits
	script := `
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  [ -z "$id" ] && continue
  case "$line" in
  *'"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","serverInfo":{"name":"sh"},"capabilities":{"tools":{}}}}\n' "$id" ;;
  *'"tools/list"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"env"}]}}\n' "$id" ;;
  *'"tools/call"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"secret=%s own=%s extra=%s dir=%s"}]}}\n' "$id" "${CLAUZETTE_TEST_SECRET:-none}" "$CLAUZETTE_TEST_OWN" "$EXTRA" "$(basename "$PWD")"; exit 0 ;;
  esac
done`
	root := t.TempDir()
	specs := []MCPServerSpec{{Name: "sh", Command: sh, Args: []string{"-c", script}, EnvKeys: []string{"CLAUZETTE_TEST_OWN"}, Env: map[string]string{"EXTRA": "x"}, Timeout: 10 * time.Second}}
	servers, list, warnings := StartMCP(context.Background(), specs, root, "test", 0)
	defer servers.Close()
	if len(warnings) > 0 || len(list) != 1 {
		t.Fatalf("%v %d", warnings, len(list))
	}
	want := "secret=none own=own-token extra=x dir=" + baseName(root)
	for i := 0; i < 2; i++ { // the second call starts the server again
		act, _ := list[0].Prepare(context.Background(), Args{})
		out, err := act.Run(context.Background())
		if err != nil || out != want {
			t.Fatalf("call %d: %q %v (want %q)", i, out, err, want)
		}
		deadline := time.Now().Add(5 * time.Second)
		for servers.servers[0].client.Alive() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func baseName(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	return p[strings.LastIndex(p, "/")+1:]
}
