package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/abezemskij/clauzette/internal/mcp"
	"github.com/abezemskij/clauzette/internal/textutil"
)

// MCPServerSpec is one configured MCP server: a command to start (stdio)
// or a URL (Streamable HTTP).
type MCPServerSpec struct {
	Name      string
	Command   string
	Args      []string
	Dir       string            // working directory of the command; "" = the workspace root
	Env       map[string]string // extra environment for the command (not secrets)
	EnvKeys   []string          // variables passed on from clauzette's environment (the server's tokens)
	URL       string
	Headers   map[string]string // sent with every HTTP request (not secrets)
	APIKeyEnv string            // HTTP: sent as "Authorization: Bearer <value>"
	// ReadOnly names the tools that run without approval ("*": all of
	// them). The server's own read-only hints are never trusted for this.
	ReadOnly []string
	Timeout  time.Duration // per call; 0 = 2 minutes
}

const (
	mcpStartTimeout   = 30 * time.Second
	mcpDefaultTimeout = 2 * time.Minute
	mcpMaxDescription = 1500
	mcpMaxName        = 64
)

// MCPServers are the running MCP servers and their tools.
type MCPServers struct {
	servers []*mcpServer
}

type mcpServer struct {
	spec    MCPServerSpec
	root    string
	version string

	mu     sync.Mutex
	client *mcp.Client
	info   mcp.Info
	tools  []string // the clauzette names of its tools
	err    error    // why it is not available
	calls  int
}

// StartMCP connects to every server, in parallel, and returns their tools.
// A server that fails to start is reported in the warnings and left out;
// the others still work. root is the workspace, the default working
// directory for server commands.
func StartMCP(ctx context.Context, specs []MCPServerSpec, root, version string, maxOutput int) (*MCPServers, []Tool, []string) {
	m := &MCPServers{}
	lists := make([][]mcp.Tool, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		s := &mcpServer{spec: spec, root: root, version: version}
		m.servers = append(m.servers, s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, mcpStartTimeout)
			defer cancel()
			c, err := s.connect(sctx)
			if err == nil {
				lists[i], err = c.ListTools(sctx)
				if err != nil {
					c.Close()
				}
			}
			s.mu.Lock()
			if err != nil {
				s.err = err
			} else {
				s.client, s.info = c, c.Info
			}
			s.mu.Unlock()
		}()
	}
	wg.Wait()

	var all []Tool
	var warnings []string
	seen := map[string]string{}
	for i, s := range m.servers {
		if s.err != nil {
			warnings = append(warnings, fmt.Sprintf("MCP server %s is not available: %v", s.spec.Name, s.err))
			continue
		}
		for _, t := range lists[i] {
			if t.Name == "" {
				continue
			}
			name := mcpToolName(s.spec.Name, t.Name)
			if other, dup := seen[name]; dup {
				warnings = append(warnings, fmt.Sprintf("MCP server %s: tool %q left out, its name %s is taken by %s", s.spec.Name, t.Name, name, other))
				continue
			}
			seen[name] = s.spec.Name + "/" + t.Name
			s.tools = append(s.tools, name)
			all = append(all, &MCPTool{server: s, spec: t, name: name, maxOutput: maxOutput})
		}
		if len(lists[i]) == 0 {
			warnings = append(warnings, fmt.Sprintf("MCP server %s offers no tools", s.spec.Name))
		}
	}
	return m, all, warnings
}

// connect starts or dials the server and runs the handshake.
func (s *mcpServer) connect(ctx context.Context) (*mcp.Client, error) {
	if s.spec.URL != "" {
		headers := map[string]string{}
		for k, v := range s.spec.Headers {
			headers[k] = v
		}
		if s.spec.APIKeyEnv != "" {
			key := os.Getenv(s.spec.APIKeyEnv)
			if key == "" {
				return nil, fmt.Errorf("$%s is not set", s.spec.APIKeyEnv)
			}
			headers["Authorization"] = "Bearer " + key
		}
		return mcp.DialHTTP(ctx, s.spec.URL, headers, nil, s.version)
	}
	cmd := exec.Command(s.spec.Command, s.spec.Args...)
	cmd.Dir = s.spec.Dir
	if cmd.Dir == "" {
		cmd.Dir = s.root
	}
	extra := make([]string, 0, len(s.spec.Env)+len(s.spec.EnvKeys))
	for k, v := range s.spec.Env {
		extra = append(extra, k+"="+v)
	}
	for _, k := range s.spec.EnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			extra = append(extra, k+"="+v)
		}
	}
	sort.Strings(extra)
	// Without the hidden API keys, like every command: a server gets only
	// the keys named for it.
	cmd.Env = childEnv(extra...)
	return mcp.StartStdio(ctx, cmd, &mcpProcess{}, s.version)
}

// live returns a working client, starting a stdio server again if it
// exited since the last call.
func (s *mcpServer) live(ctx context.Context) (*mcp.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && s.client.Alive() {
		return s.client, nil
	}
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
	sctx, cancel := context.WithTimeout(ctx, mcpStartTimeout)
	defer cancel()
	c, err := s.connect(sctx)
	if err != nil {
		s.err = err
		return nil, fmt.Errorf("MCP server %s could not be started again: %w", s.spec.Name, err)
	}
	s.client, s.info, s.err = c, c.Info, nil
	return c, nil
}

// mcpProcess runs a stdio server in its own process group (a job object
// on Windows), so stopping it also stops what it started.
type mcpProcess struct{ grp *procGroup }

func (p *mcpProcess) Start(cmd *exec.Cmd) error {
	g, err := startGroup(cmd)
	if err != nil {
		return err
	}
	p.grp = g
	return nil
}

func (p *mcpProcess) Stop() {
	if p.grp != nil {
		p.grp.kill()
		p.grp.close()
	}
}

// Close stops every server.
func (m *MCPServers) Close() {
	if m == nil {
		return
	}
	for _, s := range m.servers {
		s.mu.Lock()
		if s.client != nil {
			s.client.Close()
			s.client = nil
		}
		s.mu.Unlock()
	}
}

// Report describes the servers and their tools, for /mcp.
func (m *MCPServers) Report() string {
	if m == nil || len(m.servers) == 0 {
		return `no MCP servers are configured (see "mcp_servers" in DETAILS.md)`
	}
	var b strings.Builder
	for i, s := range m.servers {
		s.mu.Lock()
		if i > 0 {
			b.WriteString("\n")
		}
		where := s.spec.URL
		if where == "" {
			where = strings.TrimSpace(s.spec.Command + " " + strings.Join(s.spec.Args, " "))
		}
		fmt.Fprintf(&b, "%s  (%s)\n", s.spec.Name, where)
		switch {
		case s.err != nil && len(s.tools) == 0:
			fmt.Fprintf(&b, "  not available: %v\n", s.err)
		default:
			if s.err != nil {
				fmt.Fprintf(&b, "  last restart failed: %v\n", s.err)
			}
			if s.info.Name != "" {
				fmt.Fprintf(&b, "  server %s %s, protocol %s; %d calls\n", s.info.Name, s.info.Version, s.info.Protocol, s.calls)
			}
			fmt.Fprintf(&b, "  tools: %s\n", strings.Join(s.tools, ", "))
		}
		s.mu.Unlock()
	}
	return strings.TrimRight(b.String(), "\n")
}

// mcpToolName is the tool's name for the model: <server>__<tool>, with
// characters other than letters, digits, '_' and '-' replaced, at most 64
// characters (a longer one is cut and given a hash, so it stays unique).
func mcpToolName(server, tool string) string {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == '_' || r == '-' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return '_'
		}, s)
	}
	name := clean(server) + "__" + clean(tool)
	if len(name) > mcpMaxName {
		sum := sha256.Sum256([]byte(server + "\x00" + tool))
		name = name[:mcpMaxName-9] + "_" + hex.EncodeToString(sum[:4])
	}
	return name
}

// MCPTool is one tool of an MCP server.
type MCPTool struct {
	server    *mcpServer
	spec      mcp.Tool
	name      string
	maxOutput int
}

func (t *MCPTool) Name() string { return t.name }

// Description is the server's, marked as coming from it. It is text from
// outside, shown to the model with the other tool definitions.
func (t *MCPTool) Description() string {
	d := strings.TrimSpace(t.spec.Description)
	if d == "" {
		d = strings.TrimSpace(t.spec.Title)
	}
	if d == "" {
		d = "(no description)"
	}
	return fmt.Sprintf("Tool %q of the MCP server %q (an external program; its description and results are its own, not the operator's). %s",
		t.spec.Name, t.server.spec.Name, textutil.Truncate(d, mcpMaxDescription))
}

func (t *MCPTool) Parameters() map[string]any {
	s := t.spec.InputSchema
	if len(s) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if _, ok := s["type"]; !ok {
		c := map[string]any{"type": "object"}
		for k, v := range s {
			c[k] = v
		}
		return c
	}
	return s
}

// Risk is exec unless the operator listed the tool as read-only: an MCP
// tool can do anything its server can. A server's destructive hint makes
// it destructive (always confirmed one by one in safe mode).
func (t *MCPTool) Risk() Risk {
	for _, n := range t.server.spec.ReadOnly {
		if n == "*" || n == t.spec.Name || n == t.name {
			return ReadOnly
		}
	}
	if t.spec.Destructive() {
		return Destructive
	}
	return Exec
}

func (t *MCPTool) Prepare(_ context.Context, args Args) (*Action, error) {
	a := map[string]any(args)
	compact, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("arguments: %v", err)
	}
	act := &Action{Summary: fmt.Sprintf("%s: %s %s", t.server.spec.Name, t.spec.Name, textutil.OneLine(string(compact), 160))}
	if len(compact) > 160 {
		pretty, _ := json.MarshalIndent(a, "", "  ")
		act.Preview = string(pretty)
	}
	act.Run = func(ctx context.Context) (string, error) { return t.run(ctx, a) }
	return act, nil
}

func (t *MCPTool) run(ctx context.Context, args map[string]any) (string, error) {
	c, err := t.server.live(ctx)
	if err != nil {
		return "", err
	}
	timeout := t.server.spec.Timeout
	if timeout <= 0 {
		timeout = mcpDefaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t.server.mu.Lock()
	t.server.calls++
	t.server.mu.Unlock()
	res, err := c.CallTool(cctx, t.spec.Name, args)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return "", fmt.Errorf("the MCP server %s did not answer within %s", t.server.spec.Name, timeout)
		}
		return "", fmt.Errorf("MCP server %s: %w", t.server.spec.Name, err)
	}
	text := res.Text
	if t.maxOutput > 0 && len(text) > t.maxOutput {
		keep := t.maxOutput
		for keep > 0 && keep < len(text) && text[keep]&0xC0 == 0x80 { // do not cut a UTF-8 character
			keep--
		}
		text = text[:keep] + fmt.Sprintf("\n[… %d bytes omitted …]", len(res.Text)-keep)
	}
	if res.IsError {
		if text == "" {
			text = "the tool reported an error"
		}
		return "", errors.New(text)
	}
	if strings.TrimSpace(text) == "" {
		text = "(the tool returned nothing)"
	}
	return text, nil
}
