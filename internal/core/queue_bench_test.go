package core_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// benchQueues is a vault the size of a working one: projects whose queues
// hold long lines, a quarter of them linking a body note, and a few hundred
// other docs for the index.
func benchQueues(b *testing.B) string {
	b.Helper()
	root := tk.FakeVault(b)
	front := "doc_type: architecture_note\nsystem: Example\nenvironment: other\nstatus: active\nsensitivity: internal"
	for d := range 300 {
		tk.Doc(b, filepath.Join(root, "03 Runbooks", fmt.Sprintf("Runbook %d.md", d)),
			fmt.Sprintf("doc_id: rb-bench-%d\ntitle: Runbook %d\n%s", d, d, front),
			"# Runbook\n\n"+strings.Repeat("A step of the procedure and why it comes here.\n\n", 40))
	}
	text := strings.Repeat("Move the store behind one interface for every reader, then retire the old reader (and its shim) ", 5)
	for p := range 20 {
		name := fmt.Sprintf("example-project-%d", p)
		dir := filepath.Join(root, "01 Projects", name)
		tk.Doc(b, filepath.Join(dir, "index.md"), fmt.Sprintf("doc_id: project-%s\ntitle: %s\n%s", name, name, front), "# Project\n")
		tk.Doc(b, filepath.Join(dir, "Design.md"), fmt.Sprintf("doc_id: design-%s\ntitle: Design\n%s", name, front), "# Design\n")
		var open, closed strings.Builder
		for n := 1; n <= 70; n++ {
			body := ""
			if n%4 == 0 {
				body = " ([[" + name + "/Design|notes]])"
			}
			fields := fmt.Sprintf(" #queue/delegated #owner/worker  [agent:: a1b2c3d4e5f6a7b8c]  [origin:: example-tracker]  [branch:: pass/store]  [base:: next]  [owns:: internal/store/store.go,internal/store/store_test.go]  [id:: %s-%d]  [created:: 2026-10-22]", name, n)
			if n%2 == 0 {
				fmt.Fprintf(&closed, "- [x] %s%s%s  [resolution:: landed on next as abc1234 (store: one interface)]\n", text, body, fields)
			} else {
				fmt.Fprintf(&open, "- [ ] %s%s%s\n", text, body, fields)
			}
		}
		tk.Doc(b, filepath.Join(dir, "Queue.md"),
			fmt.Sprintf("doc_id: queue-%s\ntitle: %s Queue\ndoc_type: queue\nsystem: %s\nstatus: active\nsensitivity: internal\nlast_reviewed: 2026-10-22\nlast_id: %s-70", name, name, name, name),
			"## Open\n\n"+open.String()+"\n## Closed\n\n"+closed.String())
	}
	return root
}

// BenchmarkQueueListByID is one queue CLI call's work: a fresh vault, as each
// process opens, listing one item by its id.
func BenchmarkQueueListByID(b *testing.B) {
	root := benchQueues(b)
	for b.Loop() {
		r := core.Queue(tk.Vault(root), core.QueueArgs{Action: "list", ID: "example-project-10-35"})
		if r.Int("count") != 1 {
			b.Fatal(r)
		}
	}
}
