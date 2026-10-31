package queue

import (
	"strings"
	"testing"
)

// benchLines are lines the size and shape of a working queue's: long texts,
// most of the owned fields, closed items with resolutions, and Tasks fields
// Obsidian adds.
func benchLines() []string {
	text := strings.Repeat("Move the store behind one interface for every reader, then retire the old reader (and its shim) ", 4)
	items := []Item{
		{ID: "ex-1", Kind: "next", Status: "open", Text: text, Created: "2026-10-22"},
		{ID: "ex-2", Kind: "delegated", Status: "open", Owner: "worker", Text: text, Agent: "a1b2c3d4e5f6a7b8c",
			Origin: "example-tracker", Base: "next", Owns: []string{"internal/store/store.go", "internal/store/store_test.go"},
			Transcript: "/home/example/.claude/projects/example/subagents/agent-a1b2c3d4e5f6a7b8c.jsonl",
			Links:      map[string]string{"branch": "pass/store"}, Created: "2026-10-22", Priority: "high"},
		{ID: "ex-3", Kind: "follow-up", Status: "closed", Text: text, BlockedBy: []string{"ex-1", "ex-2"},
			Resolution: "landed on next as abc1234 (store: one interface) · see [the plan]", Created: "2026-10-22"},
		{ID: "ex-4", Kind: "decision", Status: "dropped", Owner: "main", Text: text, BodyLink: "Store Design",
			Resolution: "superseded by ex-5", Created: "2026-10-22"},
		{ID: "ex-5", Kind: "next", Status: "closed", Text: text, Created: "2026-10-22",
			Extra: []string{"[completion:: 2026-10-23]", "✅ 2026-10-23"}},
	}
	lines := make([]string, len(items))
	for i, it := range items {
		lines[i] = Format(it)
	}
	return lines
}

func BenchmarkParse(b *testing.B) {
	lines := benchLines()
	for b.Loop() {
		for _, l := range lines {
			if _, ok := Parse(l); !ok {
				b.Fatal(l)
			}
		}
	}
}
