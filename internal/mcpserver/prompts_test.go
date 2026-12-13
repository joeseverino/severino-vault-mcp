package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// getPrompt runs a prompt as the client does and returns its one message.
func getPrompt(t *testing.T, s *mcp.ClientSession, name string, args map[string]string) string {
	t.Helper()
	res, err := s.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Role != "user" {
		t.Fatalf("%s: %d messages", name, len(res.Messages))
	}
	return res.Messages[0].Content.(*mcp.TextContent).Text
}

// promptVault is a vault whose example-tracker project lists the repo a
// session runs in, and an Agent Lessons note with entries for it and for
// another repo; dir is that session's project directory.
func promptVault(t *testing.T, sensitivity string) (s *mcp.ClientSession, dir string) {
	t.Helper()
	reg, root := labsOnly(t)
	tk.Doc(t, filepath.Join(root, "01 Projects/Example Tracker/index.md"),
		"doc_id: project-example-tracker\ntitle: Example Tracker\ndoc_type: architecture_note\nsystem: Example\n"+
			"environment: other\nstatus: active\nsensitivity: internal\nqueue_prefix: ex\nrepos: [example-tracker]", "# Example Tracker\n")
	tk.Write(t, filepath.Join(root, "02 Infrastructure", "Agent Lessons.md"), "---\ndoc_id: infra-example-lessons\ntitle: Agent Lessons\n"+
		"doc_type: architecture_note\nsystem: Example\nenvironment: other\nstatus: active\nsensitivity: "+sensitivity+"\nlast_reviewed: 2025-01-01\n---\n\n"+
		"# Agent Lessons\n\n- 2026-10-19 · worker · example-tracker · the store's lock was undocumented\n"+
		"- 2026-10-19 · worker · example-tracker · the brief named the wrong branch → fixed: abc123\n"+
		"- 2026-10-20 · worker · example-other · a lesson for another repo\n")
	dir = filepath.Join(t.TempDir(), "example-tracker")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return connect(t, reg), dir
}

// Each prompt answers, from the session's project directory alone, the list
// its tool gives: the queue's open items with their text cut as queue list
// cuts it, and the lessons note's open entries that name the repo.
func TestThePromptsListTheSessionsProject(t *testing.T) {
	s, dir := promptVault(t, "internal")
	long := "Write the store " + strings.Repeat("and its index ", 40)
	for _, args := range []map[string]any{
		{"action": "add", "project": "ex", "kind": "next", "text": "Ship the importer", "priority": "high"},
		{"action": "add", "project": "ex", "kind": "follow-up", "text": long},
		{"action": "add", "project": "ex", "kind": "next", "text": "Already done"},
		{"action": "close", "id": "ex-3", "resolution": "example-tracker@abc1234"},
		{"action": "add", "project": "backlog", "kind": "next", "text": "Backlog work"},
	} {
		if r, isErr := call(t, s, "queue", args); isErr || !r.Bool("ok") {
			t.Fatal(jsonx.Compact(r))
		}
	}
	t.Setenv(projectDirEnv, dir)

	listed, _ := call(t, s, "queue", map[string]any{"action": "list", "cwd": dir})
	items, _ := tk.Get(listed, "items").([]any)
	text := getPrompt(t, s, "queue", nil)
	for _, raw := range items {
		it := raw.(*jsonx.Obj)
		if !strings.Contains(text, it.Str("id")+" ") || !strings.Contains(text, it.Str("text")) {
			t.Fatalf("queue list's %s missing from the prompt:\n%s", it.Str("id"), text)
		}
	}
	if len(items) != 2 || strings.Contains(text, long) || !strings.Contains(text, "…") ||
		strings.Contains(text, "ex-3") || strings.Contains(text, "Backlog work") || !strings.HasSuffix(text, showIt) {
		t.Fatal(text)
	}
	if other := getPrompt(t, s, "queue", map[string]string{"project": "backlog"}); !strings.Contains(other, "Backlog work") || strings.Contains(other, "ex-1") {
		t.Fatal(other)
	}

	lessons := getPrompt(t, s, "lessons", nil)
	if !strings.Contains(lessons, "the store's lock was undocumented") || strings.Contains(lessons, "wrong branch") ||
		strings.Contains(lessons, "another repo") {
		t.Fatal(lessons)
	}
	if other := getPrompt(t, s, "lessons", map[string]string{"repo": "example-other"}); !strings.Contains(other, "another repo") || strings.Contains(other, "lock") {
		t.Fatal(other)
	}
}

// A restricted lessons note keeps its body: the prompt says why it lists
// nothing, as log_entries refuses it.
func TestTheLessonsPromptWithholdsARestrictedNote(t *testing.T) {
	s, dir := promptVault(t, "restricted")
	t.Setenv(projectDirEnv, dir)
	text := getPrompt(t, s, "lessons", nil)
	if strings.Contains(text, "undocumented") || !strings.Contains(text, "restricted") {
		t.Fatal(text)
	}
}

// With no project directory from the client, a prompt names the argument
// that gives one instead of guessing from the server's own directory.
func TestAPromptWithoutAProjectNamesItsArgument(t *testing.T) {
	s, _ := promptVault(t, "internal")
	t.Setenv(projectDirEnv, "")
	for name, arg := range map[string]string{"queue": "project", "lessons": "repo"} {
		if text := getPrompt(t, s, name, nil); !strings.Contains(text, projectDirEnv) || !strings.Contains(text, "the "+arg+" argument") {
			t.Fatalf("%s: %s", name, text)
		}
	}
}

// The queue tool's list by contains, with no queue named, reads the
// session's project the prompts find, and is refused without one.
func TestQueueContainsDefaultsToTheSessionsProject(t *testing.T) {
	s, dir := promptVault(t, "internal")
	for _, args := range []map[string]any{
		{"action": "add", "project": "ex", "kind": "next", "text": "Fix the importer"},
		{"action": "add", "project": "backlog", "kind": "next", "text": "Fix the importer elsewhere"},
	} {
		if r, isErr := call(t, s, "queue", args); isErr || !r.Bool("ok") {
			t.Fatal(jsonx.Compact(r))
		}
	}
	t.Setenv(projectDirEnv, dir)
	r, _ := call(t, s, "queue", map[string]any{"action": "list", "contains": "importer", "fields": []string{"id"}})
	if !r.Bool("ok") || r.Str("project") != "Example Tracker" || jsonx.Compact(tk.Get(r, "items")) != `[{"id":"ex-1"}]` {
		t.Fatal(jsonx.Compact(r))
	}
	t.Setenv(projectDirEnv, "")
	if r, _ := call(t, s, "queue", map[string]any{"action": "list", "contains": "importer"}); r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
}
