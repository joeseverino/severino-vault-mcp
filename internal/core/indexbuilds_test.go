package core_test

import (
	"path/filepath"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// linkedQueue is a tracker queue where ex-1 links a body note and blocks
// ex-2, and ex-3 links none.
func linkedQueue(t *testing.T) *core.Vault {
	t.Helper()
	root, _ := queueVault(t)
	tk.Doc(t, filepath.Join(root, "01 Projects/Example Tracker/Alpha.md"),
		"doc_id: project-alpha\ntitle: Alpha\ndoc_type: architecture_note\nsystem: Example\nenvironment: other\nstatus: active\nsensitivity: internal", "# Alpha\n")
	tk.Doc(t, filepath.Join(root, trackerQueue), "doc_id: queue-example-tracker\ntitle: Q\ndoc_type: queue\nsystem: Example\nstatus: active\nlast_id: ex-3",
		"## Open\n\n- [ ] One ([[Alpha|notes]]) #queue/next  [id:: ex-1]\n"+
			"- [ ] Two #queue/next  [id:: ex-2]  [dependsOn:: ex-1]\n"+
			"- [ ] Three #queue/delegated #owner/worker  [agent:: a1b2]  [id:: ex-3]\n\n## Closed\n")
	return tk.Vault(root)
}

// A queue call builds the vault index only to resolve a body link it
// returns: a filter, a blocker's status and an item without a link read the
// line alone.
func TestAQueueCallBuildsNoIndexForABodyItDoesNotReturn(t *testing.T) {
	for name, a := range map[string]core.QueueArgs{
		"list filtered by agent, every field": {Action: "list", Project: "Example Tracker", Agent: "a9z9", Full: true},
		"list of linked ids without body":     {Action: "list", ID: "ex-1,ex-2", Fields: []string{"id", "status", "kind"}},
		"ready list over a linked blocker":    {Action: "list", Project: "Example Tracker", Ready: true, Fields: []string{"id", "blocked_by"}},
		"close of an unlinked item":           {Action: "close", ID: "ex-3", Resolution: "done"},
		"set of an unlinked item":             {Action: "set", ID: "ex-2", Priority: new("high")},
	} {
		v := linkedQueue(t)
		mustOK(t, core.Queue(v, a))
		if n := v.Loader.Builds(); n != 0 {
			t.Errorf("%s: built the index %d times", name, n)
		}
	}
	v := linkedQueue(t)
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", ID: "ex-1", Fields: []string{"id", "body"}}))
	if tk.Get(r, "items.0.body") != "project-alpha" || v.Loader.Builds() != 1 {
		t.Fatalf("a listed body resolves through one build: %d builds, %s", v.Loader.Builds(), jsonx.Compact(r))
	}
}

// A write builds the index once, to check the doc against the vault, and
// leaves it to the next read to build one that holds the write.
func TestAWriteBuildsTheIndexOnce(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	mustOK(t, core.WriteDoc(v, rotateArgs()))
	if n := v.Loader.Builds(); n != 1 {
		t.Fatalf("create built the index %d times", n)
	}
	if v.Loader.Index(false).ByDocID["rb-rotate-example-token"] == nil {
		t.Fatal("the next read's index lacks the created doc")
	}
	before := v.Loader.Builds()
	mustOK(t, core.WriteDoc(v, core.WriteDocArgs{Action: "append_section", DocID: "rb-rotate-example-token", Heading: new("Steps"), Body: "2. Check `y`.\n"}))
	if n := v.Loader.Builds() - before; n != 1 {
		t.Fatalf("append_section built the index %d times", n)
	}
}
