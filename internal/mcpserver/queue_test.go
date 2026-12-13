package mcpserver

import (
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// list takes id as a comma list and reads the named items without a queue
// named, closed ones too, and counts what matched.
// add and set take priority, a refused level names the levels and a next
// step, and ready lists by priority.
func TestQueuePriorityRanksTheReadyList(t *testing.T) {
	reg, _ := labsOnly(t)
	s := connect(t, reg)
	for _, args := range []map[string]any{
		{"action": "add", "project": "backlog", "kind": "next", "text": "Plain"},
		{"action": "add", "project": "backlog", "kind": "next", "text": "Ranked", "priority": "low"},
		{"action": "set", "id": "backlog-2", "priority": "high"},
	} {
		if r, isErr := call(t, s, "queue", args); isErr || r.Bool("ok") != true {
			t.Fatal(jsonx.Compact(r))
		}
	}
	r, isErr := call(t, s, "queue", map[string]any{"action": "list", "project": "backlog", "ready": true})
	if isErr || jsonx.Compact(tk.Get(r, "items")) !=
		`[{"id":"backlog-2","kind":"next","status":"open","owner":null,"text":"Ranked","priority":"high"},{"id":"backlog-1","kind":"next","status":"open","owner":null,"text":"Plain"}]` {
		t.Fatal(jsonx.Compact(r))
	}
	r, _ = call(t, s, "queue", map[string]any{"action": "set", "id": "backlog-1", "priority": "urgent"})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "highest, high, medium, low, lowest") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestQueueListTakesIDs(t *testing.T) {
	reg, _ := labsOnly(t)
	s := connect(t, reg)
	var ids []string
	for _, text := range []string{"First", "Second"} {
		r, isErr := call(t, s, "queue", map[string]any{"action": "add", "project": "backlog", "kind": "next", "text": text})
		if isErr {
			t.Fatal(jsonx.Compact(r))
		}
		ids = append(ids, r.Str("id"))
	}
	if r, isErr := call(t, s, "queue", map[string]any{"action": "close", "id": ids[0], "resolution": "stale"}); isErr {
		t.Fatal(jsonx.Compact(r))
	}
	r, isErr := call(t, s, "queue", map[string]any{"action": "list", "id": ids[1] + "," + ids[0] + ",backlog-99", "fields": []any{"id", "status"}})
	if isErr || jsonx.Compact(tk.Get(r, "items")) != `[{"id":"`+ids[1]+`","status":"open"},{"id":"`+ids[0]+`","status":"closed"}]` ||
		jsonx.Compact(tk.Get(r, "missing")) != `["backlog-99"]` ||
		jsonx.Compact(tk.Get(r, "counts")) != `{"kind":{"next":2},"status":{"open":1,"closed":1}}` {
		t.Fatal(jsonx.Compact(r))
	}
}

// merge and move each take one call: merge names the duplicate by id and the
// item that stays by into, move the queue that takes the item by project.
func TestQueueMergeAndMoveTakeOneCallEach(t *testing.T) {
	reg, root := labsOnly(t)
	tk.Doc(t, root+"/01 Projects/Example Site/index.md", "doc_id: project-example-site\ntitle: Example Site\ndoc_type: architecture_note\n"+
		"system: Example\nenvironment: other\nstatus: active\nsensitivity: internal\nqueue_prefix: site", "# Example Site\n")
	s := connect(t, reg)
	for _, text := range []string{"Keep", "Duplicate", "Belongs elsewhere"} {
		if r, isErr := call(t, s, "queue", map[string]any{"action": "add", "project": "backlog", "kind": "next", "text": text}); isErr {
			t.Fatal(jsonx.Compact(r))
		}
	}
	r, isErr := call(t, s, "queue", map[string]any{"action": "merge", "id": "backlog-2", "into": "backlog-1"})
	if isErr || tk.Get(r, "item.text") != "Keep (from backlog-2) Duplicate" || tk.Get(r, "merged.status") != "closed" {
		t.Fatal(jsonx.Compact(r))
	}
	r, isErr = call(t, s, "queue", map[string]any{"action": "move", "id": "backlog-3", "project": "Example Site"})
	if isErr || r.Str("id") != "site-1" || tk.Get(r, "moved.resolution") != "moved to site-1" {
		t.Fatal(jsonx.Compact(r))
	}
}

// A close whose resolution hands the work to an open item is a tool error
// whose next step is the merge that carries the work there.
func TestQueueCloseHandingWorkToAnOpenItemIsAToolError(t *testing.T) {
	reg, _ := labsOnly(t)
	s := connect(t, reg)
	for _, text := range []string{"Takes the work", "Handed over"} {
		if r, isErr := call(t, s, "queue", map[string]any{"action": "add", "project": "backlog", "kind": "next", "text": text}); isErr {
			t.Fatal(jsonx.Compact(r))
		}
	}
	r, isErr := call(t, s, "queue", map[string]any{"action": "close", "id": "backlog-2", "status": "dropped", "resolution": "folded into backlog-1"})
	steps, _ := tk.Get(r, "next_steps").([]any)
	if !isErr || r.Bool("ok") || len(steps) == 0 || !strings.HasPrefix(steps[0].(string), `queue(action="merge", id="backlog-2", into="backlog-1")`) {
		t.Fatal(jsonx.Compact(r))
	}
}
