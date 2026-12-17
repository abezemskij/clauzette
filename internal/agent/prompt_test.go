package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abezemskij/clauzette/internal/config"
)

func TestPromptSharedLayoutAndProjectFiles(t *testing.T) {
	share := t.TempDir()
	own := filepath.Join(share, "clauzette-0")
	os.MkdirAll(own, 0o755)
	os.WriteFile(filepath.Join(share, "AGENTS.md"), []byte("COMMON RULES"), 0o644)
	os.WriteFile(filepath.Join(own, "AGENTS.md"), []byte("AGENT RULES"), 0o644)

	for _, access := range []string{"none", "read", "write"} {
		sys, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: own, Share: share, SharedAccess: access, Tools: []string{"read_file"}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sys, "Your directory: "+own) || !strings.Contains(sys, "Shared workspace: "+share) {
			t.Fatalf("%s: layout missing:\n%s", access, sys)
		}
		want := map[string]string{"none": "not accessible", "read": "writing outside your directory is not allowed", "write": "read and change files there"}[access]
		if !strings.Contains(sys, want) {
			t.Fatalf("%s: access sentence missing (%q):\n%s", access, want, sys)
		}
		common, agent := strings.Index(sys, "COMMON RULES"), strings.Index(sys, "AGENT RULES")
		if common < 0 || agent < 0 || common > agent {
			t.Fatalf("%s: both project files, common first, expected:\n%s", access, sys)
		}
	}
}

func TestPromptSingleWorkspaceUnchanged(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("RULES"), 0o644)
	sys, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sys, "- Workspace root: "+root+".") || strings.Contains(sys, "Shared workspace") {
		t.Fatalf("single-workspace environment changed:\n%s", sys)
	}
	if strings.Count(sys, "RULES") != 1 || !strings.Contains(sys, "in the workspace root)") {
		t.Fatalf("project file should appear once, from the workspace root:\n%s", sys)
	}
}

func TestPromptModes(t *testing.T) {
	root := t.TempDir()
	normal, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	rogue, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"read_file"}, Rogue: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"normal": normal, "rogue": rogue} {
		if strings.Contains(p, "{{") || strings.Contains(p, "Template comments") {
			t.Fatalf("%s prompt still contains the template comment:\n%s", name, p[:200])
		}
		if !strings.HasPrefix(p, "You are Clauzette") {
			t.Fatalf("%s prompt should start with the introduction: %q", name, p[:60])
		}
	}
	for _, want := range []string{"# Thinking", "call finish", "Nobody approves your actions"} {
		if !strings.Contains(rogue, want) {
			t.Fatalf("rogue prompt is missing %q", want)
		}
	}
	for _, unwanted := range []string{"The operator approves", "ask one focused question"} {
		if strings.Contains(rogue, unwanted) {
			t.Fatalf("rogue prompt still says %q", unwanted)
		}
	}
	if strings.Contains(normal, "rogue mode") {
		t.Fatal("the normal prompt should not mention rogue mode")
	}
}

func TestRoguePromptOverride(t *testing.T) {
	f := filepath.Join(t.TempDir(), "rogue.md")
	os.WriteFile(f, []byte("CUSTOM ROGUE for {{.Workspace}}"), 0o644)
	cfg := config.Defaults()
	cfg.Prompt.RogueBaseFile = f
	sys, notes, err := BuildSystemPrompt(cfg, PromptData{Workspace: "/w", Rogue: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sys, "CUSTOM ROGUE for /w") || len(notes) == 0 {
		t.Fatalf("prompt.rogue_base_file not used: %q %v", sys[:40], notes)
	}
	cfg.Prompt.RogueBaseFile = filepath.Join(t.TempDir(), "missing.md")
	if _, _, err := BuildSystemPrompt(cfg, PromptData{Workspace: "/w", Rogue: true}); err == nil {
		t.Fatal("a missing prompt.rogue_base_file should be an error")
	}
}

func TestPromptWebTools(t *testing.T) {
	root := t.TempDir()
	// With fetch_url/web_search present, the environment must say the web is
	// reachable via tools, not flatly "no internet".
	sys, _, err := BuildSystemPrompt(config.Defaults(), PromptData{
		Workspace: root, Tools: []string{"read_file", "fetch_url", "web_search"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sys, "reach the web with these tools: fetch_url, web_search") {
		t.Fatalf("environment should mention the web tools:\n%s", sys)
	}

	// Without any web tool, no such claim appears.
	sys, _, err = BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sys, "reach the web with these tools") {
		t.Fatalf("no web tools, but the environment claims web access:\n%s", sys)
	}
}

func TestPromptUploadsAndInternet(t *testing.T) {
	root := t.TempDir()
	plain, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "uploads/") || !strings.Contains(plain, "shell commands have no network access") {
		t.Fatalf("without the web page there are no uploads; internet_access off says so:\n%s", plain)
	}
	web, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"read_file"}, Uploads: true, Internet: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(web, "uploads from the web page are saved in uploads/") || !strings.Contains(web, "shell commands can reach the network") {
		t.Fatalf("serve mode with the web page, internet on:\n%s", web)
	}
	if strings.Contains(web, "\n\n- Context window") || strings.Contains(web, ".\n- Files the operator") == false {
		t.Fatalf("the uploads line must sit in the list without blank lines:\n%s", web)
	}
}

func TestRoguePromptMentionsOpinionOnlyWhenPresent(t *testing.T) {
	root := t.TempDir()
	without, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Rogue: true, Tools: []string{"read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	with, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Rogue: true, Tools: []string{"opinion", "read_file"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "advisor") || !strings.Contains(without, "Nobody answers questions while you work") {
		t.Fatalf("without advisors rogue mode picks the most reasonable reading:\n%s", without)
	}
	if !strings.Contains(with, "advisors of the opinion tool stand in for them") || !strings.Contains(with, "Ask an advisor rather than guess") || strings.Contains(with, "Nobody answers questions") {
		t.Fatalf("with advisors they stand in for the operator:\n%s", with)
	}
	if strings.Contains(with, "\n\n- The operator") || strings.Contains(with, "\n\n- Ask an advisor") || strings.Contains(with, "{{") {
		t.Fatalf("the lines must sit in their lists:\n%s", with)
	}
	normal, _, _ := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Tools: []string{"opinion"}})
	if strings.Contains(normal, "stand in for") {
		t.Fatal("the normal prompt leaves the opinion tool to its description")
	}
}

func TestPromptNamesTheSystem(t *testing.T) {
	root := t.TempDir()
	linux, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, Shell: "/bin/sh", Tools: []string{"exec_command"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(linux, "- You run in a Linux container. exec_command runs commands with /bin/sh") {
		t.Fatalf("the Linux wording must stay as it was:\n%s", linux)
	}
	win, _, err := BuildSystemPrompt(config.Defaults(), PromptData{Workspace: root, OS: "Windows", Shell: "powershell.exe", Tools: []string{"exec_command"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(win, "- You run in Windows. exec_command runs commands with powershell.exe") || strings.Contains(win, "Linux") {
		t.Fatalf("the Windows prompt must name Windows and its shell:\n%s", win)
	}
}
