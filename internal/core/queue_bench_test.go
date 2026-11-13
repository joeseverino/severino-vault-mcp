package core_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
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
			fields := fmt.Sprintf(" #queue/delegated #owner/worker  [agent:: a1b2c3d4e5f6a7b8c]  [origin:: example-tracker]  [branch:: pass/store]  [base:: next]  [id:: %s-%d]  [created:: 2026-10-22]", name, n)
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

// bigQueue is a vault holding one queue the size of a long-lived one: 2,500
// items of about 800 bytes, 330 of them open and a third linking a body
// note, beside the docs of benchQueues. It returns the vault root and the
// queue's text, which a writing benchmark puts back before each call.
func bigQueue(b *testing.B) (root, text string) {
	b.Helper()
	root = benchQueues(b)
	dir := filepath.Join(root, "01 Projects", "example-hq")
	front := "doc_type: architecture_note\nsystem: Example\nenvironment: other\nstatus: active\nsensitivity: internal"
	tk.Doc(b, filepath.Join(dir, "index.md"), "doc_id: project-example-hq\ntitle: example-hq\nqueue_prefix: hq\n"+front, "# Project\n")
	tk.Doc(b, filepath.Join(dir, "Design.md"), "doc_id: design-example-hq\ntitle: Design\n"+front, "# Design\n")
	say := strings.Repeat("Move the store behind one interface for every reader, then retire the old reader (and its shim) ", 6)
	var open, closed strings.Builder
	for n := 1; n <= 2500; n++ {
		body := ""
		if n%3 == 0 {
			body = " ([[Design|notes]])"
		}
		fields := fmt.Sprintf(" #queue/delegated #owner/worker  [agent:: a1b2c3d4e5f6a7b8c]  [origin:: example-tracker]  [branch:: pass/store]  [base:: next]  [id:: hq-%d]  [created:: 2026-10-22]", n)
		if n > 2500-330 {
			fmt.Fprintf(&open, "- [ ] %s%s%s\n", say, body, fields)
		} else {
			fmt.Fprintf(&closed, "- [x] %s%s%s  [resolution:: landed on next as abc1234 (store: one interface)]\n", say, body, fields)
		}
	}
	text = "---\ndoc_id: queue-example-hq\ntitle: example-hq Queue\ndoc_type: queue\nsystem: example-hq\nstatus: active\nsensitivity: internal\nlast_reviewed: 2026-10-22\nlast_id: hq-2500\n---\n\n" +
		"## Open\n\n" + open.String() + "\n## Closed\n\n" + closed.String()
	tk.Write(b, filepath.Join(dir, "Queue.md"), text)
	return root, text
}

// BenchmarkBigQueueListByAgent is a hand-back's list of one agent's items,
// every field, in a queue no item of which that agent holds.
func BenchmarkBigQueueListByAgent(b *testing.B) {
	root, _ := bigQueue(b)
	for b.Loop() {
		if r := core.Queue(tk.Vault(root), core.QueueArgs{Action: "list", Project: "example-hq", Agent: "a9z9", Full: true}); !r.Bool("ok") {
			b.Fatal(r)
		}
	}
}

// BenchmarkBigQueueClose closes one open item, unlinked and linked.
func BenchmarkBigQueueClose(b *testing.B) {
	for name, id := range map[string]string{"unlinked": "hq-2200", "linked": "hq-2199"} {
		b.Run(name, func(b *testing.B) {
			root, text := bigQueue(b)
			path := filepath.Join(root, "01 Projects", "example-hq", "Queue.md")
			for b.Loop() {
				tk.Write(b, path, text)
				if r := core.Queue(tk.Vault(root), core.QueueArgs{Action: "close", ID: id, Resolution: "done"}); !r.Bool("ok") {
					b.Fatal(r)
				}
			}
		})
	}
}

// BenchmarkBigQueueSet sets one open item's priority.
func BenchmarkBigQueueSet(b *testing.B) {
	root, text := bigQueue(b)
	path := filepath.Join(root, "01 Projects", "example-hq", "Queue.md")
	for b.Loop() {
		tk.Write(b, path, text)
		if r := core.Queue(tk.Vault(root), core.QueueArgs{Action: "set", ID: "hq-2200", Priority: new("high")}); !r.Bool("ok") {
			b.Fatal(r)
		}
	}
}

// BenchmarkWriteDocCreate creates one report, as a hand-back files its log.
func BenchmarkWriteDocCreate(b *testing.B) {
	root, _ := bigQueue(b)
	n := 0
	for b.Loop() {
		n++
		a := core.WriteDocArgs{Action: "create", RelativePath: fmt.Sprintf("01 Projects/example-hq/Reports/Report %d.md", n), Body: "## Notes\n\nA line.\n",
			DocID: fmt.Sprintf("report-bench-%d", n),
			New:   write.With("title", fmt.Sprintf("Report %d", n), "doc_type", "report", "system", "example-hq", "status", "active", "sensitivity", "internal", "kind", "session_log")}
		if r := core.WriteDoc(tk.Vault(root), a); !r.Bool("ok") {
			b.Fatal(r)
		}
	}
}
