package config

import (
	"strings"
	"testing"
)

func TestMCPServersValidate(t *testing.T) {
	c := Defaults()
	c.MCPServers = []MCPServer{
		{Name: "github", Command: "github-mcp-server", Args: []string{"stdio"}, EnvKeys: []string{"GITHUB_TOKEN"}},
		{Name: "docs", URL: "https://docs.example/mcp", APIKeyEnv: "DOCS_TOKEN", ReadOnlyTools: []string{"*"}},
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	names := strings.Join(c.KeyEnvNames(), " ")
	if !strings.Contains(names, "GITHUB_TOKEN") || !strings.Contains(names, "DOCS_TOKEN") {
		t.Errorf("the servers' keys are hidden from commands: %s", names)
	}
	for _, tc := range []struct {
		m    MCPServer
		want string
	}{
		{MCPServer{Command: "x"}, "name is required"},
		{MCPServer{Name: "a b", Command: "x"}, "use letters"},
		{MCPServer{Name: "a"}, "either command"},
		{MCPServer{Name: "a", Command: "x", URL: "http://h"}, "either command"},
		{MCPServer{Name: "a", URL: "ftp://h"}, "http:// or https://"},
		{MCPServer{Name: "a", URL: "http://h", Args: []string{"x"}}, "not a url"},
		{MCPServer{Name: "a", Command: "x", APIKeyEnv: "K"}, "not a command"},
		{MCPServer{Name: "a", URL: "http://h", Headers: map[string]string{"authorization": "Bearer x"}}, "api_key_env"},
		{MCPServer{Name: "a", Command: "x", TimeoutSeconds: -1}, "timeout_seconds"},
	} {
		c := Defaults()
		c.MCPServers = []MCPServer{tc.m}
		if err := c.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v (want %q)", tc.m, err, tc.want)
		}
	}
	c = Defaults()
	c.MCPServers = []MCPServer{{Name: "a", Command: "x"}, {Name: "a", URL: "http://h"}}
	if err := c.validate(); err == nil || !strings.Contains(err.Error(), "used twice") {
		t.Errorf("duplicate names: %v", err)
	}
}
