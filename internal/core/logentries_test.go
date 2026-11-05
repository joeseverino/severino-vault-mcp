package core_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

const logRel = "02 Infrastructure/Example Log.md"

const logFront = `---
doc_id: infra-example-log
title: Example Log
doc_type: architecture_note
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2025-01-01
tags: [log]
---
`

func logVault(t *testing.T, body string) (*core.Vault, string) {
	t.Helper()
	root := tk.FakeVault(t)
	tk.Write(t, filepath.Join(root, logRel), logFront+"\n"+body)
	return tk.Vault(root), root
}

const exampleLog = "# Example Log\n\n## Entries\n\n" +
	"- 2026-10-19 · worker · repo-a · lesson one\n" +
	"- 2026-10-19 · worker · repo-b · lesson two → fixed: abc123\n"

func entryTexts(t *testing.T, r *jsonx.Obj) []string {
	t.Helper()
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	raw, _ := r.Get("entries")
	var out []string
	for _, e := range raw.([]*jsonx.Obj) {
		out = append(out, e.Str("text"))
	}
	return out
}

func TestLogEntriesListThenCloseOne(t *testing.T) {
	v, root := logVault(t, exampleLog)
	list := core.LogArgs{Action: "list", OpenOnly: true, Contains: "repo-"}
	r := core.LogEntries(v, "infra-example-log", list)
	if got := entryTexts(t, r); !slices.Equal(got, []string{"2026-10-19 · worker · repo-a · lesson one"}) {
		t.Fatal(got)
	}
	// Lean by default: the line in the file and the text.
	entries, _ := r.Get("entries")
	if e := entries.([]*jsonx.Obj)[0]; !slices.Equal(e.Keys(), []string{"line", "text"}) || tk.Get(e, "line") != 17 {
		t.Fatal(jsonx.Compact(e))
	}

	c := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Match: "lesson one", Resolution: "fixed: def456 (repo-a)"})
	if !c.Bool("ok") || c.Str("text") != "2026-10-19 · worker · repo-a · lesson one → fixed: def456 (repo-a)" {
		t.Fatal(jsonx.Compact(c))
	}
	text := tk.Read(t, filepath.Join(root, logRel))
	if !strings.Contains(text, "\n- 2026-10-19 · worker · repo-a · lesson one → fixed: def456 (repo-a)\n") ||
		!strings.Contains(text, "last_reviewed: "+clock.TodayISO()+"\n") ||
		!strings.Contains(text, "- 2026-10-19 · worker · repo-b · lesson two → fixed: abc123\n") {
		t.Fatal(text)
	}
	if got := entryTexts(t, core.LogEntries(v, "infra-example-log", list)); len(got) != 0 {
		t.Fatal(got)
	}
	// Closed entries are still there to read.
	all := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "list", Fields: []string{"text", "resolution"}})
	entries, _ = all.Get("entries")
	if tk.Get(all, "count") != 2 || entries.([]*jsonx.Obj)[0].Str("resolution") != "fixed: def456 (repo-a)" {
		t.Fatal(jsonx.Compact(all))
	}
}

func TestLogEntriesCloseNeedsExactlyOneOpenMatch(t *testing.T) {
	v, root := logVault(t, exampleLog+"- 2026-10-20 · worker · repo-a · lesson three\n")
	before := tk.Read(t, filepath.Join(root, logRel))
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Match: "repo-a", Resolution: "fixed"})
	candidates, _ := r.Get("candidates")
	if r.Bool("ok") || len(candidates.([]*jsonx.Obj)) != 2 || !strings.Contains(r.Str("error"), "2 open entries") {
		t.Fatal(jsonx.Compact(r))
	}
	r = core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Match: "lesson two", Resolution: "fixed"})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "1 closed entries do") {
		t.Fatal(jsonx.Compact(r))
	}
	if tk.Read(t, filepath.Join(root, logRel)) != before {
		t.Fatal("a refused close wrote")
	}
}

func TestLogEntriesRefusesRestrictedAndReadOnlyCloses(t *testing.T) {
	v, root := logVault(t, exampleLog)
	r := core.LogEntries(v, "infra-local-pki", core.LogArgs{Action: "list", OpenOnly: true})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "restricted") {
		t.Fatal(jsonx.Compact(r))
	}
	tk.Write(t, filepath.Join(root, "05 Writeups", "Log.md"), strings.Replace(logFront, "infra-example-log", "infra-writeup-log", 1)+"\n"+exampleLog)
	v = tk.Vault(root)
	if got := entryTexts(t, core.LogEntries(v, "infra-writeup-log", core.LogArgs{Action: "list", OpenOnly: true})); len(got) != 1 {
		t.Fatal(got)
	}
	r = core.LogEntries(v, "infra-writeup-log", core.LogArgs{Action: "close", Match: "lesson one", Resolution: "fixed"})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "read-only") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestLogEntriesAnnotateRewritesThenReopens(t *testing.T) {
	v, root := logVault(t, exampleLog)
	path := filepath.Join(root, logRel)
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "annotate", Match: "lesson two", Resolution: "fixed: def456, with a guard"})
	if !r.Bool("ok") || r.Str("text") != "2026-10-19 · worker · repo-b · lesson two → fixed: def456, with a guard" {
		t.Fatal(jsonx.Compact(r))
	}
	if text := tk.Read(t, path); !strings.HasSuffix(text, "\n- 2026-10-19 · worker · repo-b · lesson two → fixed: def456, with a guard\n") ||
		!strings.Contains(text, "\n- 2026-10-19 · worker · repo-a · lesson one\n") || !strings.Contains(text, "last_reviewed: "+clock.TodayISO()+"\n") {
		t.Fatal(text)
	}
	r = core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "annotate", Match: "lesson two", Reopen: true})
	if !r.Bool("ok") || r.Str("text") != "2026-10-19 · worker · repo-b · lesson two" {
		t.Fatal(jsonx.Compact(r))
	}
	if !strings.HasSuffix(tk.Read(t, path), "\n- 2026-10-19 · worker · repo-b · lesson two\n") {
		t.Fatal(tk.Read(t, path))
	}
	open := entryTexts(t, core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "list", OpenOnly: true}))
	if len(open) != 2 {
		t.Fatal(open)
	}
}

func TestLogEntriesAnnotateRefusals(t *testing.T) {
	v, root := logVault(t, exampleLog+"- 2026-10-20 · worker · repo-b · lesson three → fixed: 999\n")
	before := tk.Read(t, filepath.Join(root, logRel))
	for want, a := range map[string]core.LogArgs{
		"2 closed entries contain":                                   {Match: "repo-b", Resolution: "x"},
		"no closed entry contains \"lesson one\"; 1 open entries do": {Match: "lesson one", Resolution: "x"},
		"annotate needs match":                                       {Resolution: "x"},
		"annotate needs resolution":                                  {Match: "lesson two"},
		"not both":                                                   {Match: "lesson two", Resolution: "x", Reopen: true},
		"reopen only applies to annotate":                            {Action: "close", Match: "lesson one", Resolution: "x", Reopen: true},
	} {
		if a.Action == "" {
			a.Action = "annotate"
		}
		r := core.LogEntries(v, "infra-example-log", a)
		if r.Bool("ok") || !strings.Contains(r.Str("error"), want) || !r.Has("next_steps") {
			t.Errorf("%s: %s", want, jsonx.Compact(r))
		}
	}
	if tk.Read(t, filepath.Join(root, logRel)) != before {
		t.Fatal("a refused annotate wrote")
	}
}

func resultsOf(t *testing.T, r *jsonx.Obj) []*jsonx.Obj {
	t.Helper()
	raw, ok := r.Get("results")
	if !ok {
		t.Fatal(jsonx.Compact(r))
	}
	return raw.([]*jsonx.Obj)
}

func TestLogEntriesCloseByLineTakesTheEntryTheListReported(t *testing.T) {
	v, root := logVault(t, exampleLog+"- 2026-10-20 · worker · repo-a · lesson three\n")
	path := filepath.Join(root, logRel)
	listed := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "list", OpenOnly: true})
	entries, _ := listed.Get("entries")
	third := entries.([]*jsonx.Obj)[1]
	// repo-a is in two open entries; the line says which, so match needs to be in that one only.
	c := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Line: third.Int("line"), Match: "repo-a", Resolution: "fixed: 789"})
	if !c.Bool("ok") || c.Str("text") != third.Str("text")+" → fixed: 789" || tk.Get(c, "line") != third.Int("line") {
		t.Fatal(jsonx.Compact(c))
	}
	if text := tk.Read(t, path); !strings.Contains(text, "\n- 2026-10-19 · worker · repo-a · lesson one\n") ||
		!strings.HasSuffix(text, "\n- 2026-10-20 · worker · repo-a · lesson three → fixed: 789\n") {
		t.Fatal(text)
	}
	// A line alone carries nothing to check against a note that shifted.
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Line: 17, Resolution: "x"})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "line needs match") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestLogEntriesCloseByLineRefusesANoteThatShifted(t *testing.T) {
	v, root := logVault(t, exampleLog+"- 2026-10-20 · worker · repo-c · lesson three\n")
	path := filepath.Join(root, logRel)
	// The list reports lesson one at line 17; then a line lands above it.
	tk.Write(t, path, strings.Replace(tk.Read(t, path), "## Entries\n", "## Entries\n\n- 2026-10-18 · worker · repo-z · lesson zero\n", 1))
	before := tk.Read(t, path)
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Line: 17, Match: "lesson one", Resolution: "fixed"})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "the entry at line 17 does not contain \"lesson one\"; the open entry that does is at line 19") {
		t.Fatal(jsonx.Compact(r))
	}
	steps, _ := r.Get("next_steps")
	if !strings.Contains(steps.([]string)[0], `line=19`) {
		t.Fatal(steps)
	}
	if tk.Read(t, path) != before {
		t.Fatal("a close of a shifted line wrote")
	}
}

func TestLogEntriesMatchCopiedFromJSONFindsItsEntry(t *testing.T) {
	v, root := logVault(t, "# Example Log\n\n- repo-a · quote \"the flag\" in C:\\temp\\x\n- repo-b · other\n")
	listed := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "list", OpenOnly: true})
	// The text as the list's JSON carries it, quotes and backslashes escaped.
	escaped := jsonx.Compact(entryTexts(t, listed)[0])
	match := escaped[1 : len(escaped)-1]
	if !strings.Contains(match, `\"the flag\" in C:\\temp`) {
		t.Fatal(match)
	}
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Match: match, Resolution: "fixed: abc"})
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	if !strings.Contains(tk.Read(t, filepath.Join(root, logRel)), "\n- repo-a · quote \"the flag\" in C:\\temp\\x → fixed: abc\n") {
		t.Fatal(tk.Read(t, filepath.Join(root, logRel)))
	}
}

func TestLogEntriesItemsCloseSeveralInOneWrite(t *testing.T) {
	v, root := logVault(t, exampleLog+"- 2026-10-20 · worker · repo-a · lesson three\n- 2026-10-20 · worker · repo-c · lesson four\n")
	path := filepath.Join(root, logRel)
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Resolution: "fixed: shared", Items: []core.LogItem{
		{Match: "lesson one", Line: 17, Resolution: "fixed: one"},
		{Match: "repo-a"}, // in two open entries: refused
		{Match: "lesson four"},
		{Line: 19},                             // a line without its text: refused
		{Match: "lesson one", Resolution: "x"}, // the same entry as items[0]
	}})
	results := resultsOf(t, r)
	if r.Bool("ok") || tk.Get(r, "count") != 5 || len(results) != 5 || !strings.Contains(r.Str("error"), "3 of 5 entries were not closed") {
		t.Fatal(jsonx.Compact(r))
	}
	for i, want := range []bool{true, false, true, false, false} {
		if results[i].Bool("ok") != want {
			t.Errorf("results[%d]: %s", i, jsonx.Compact(results[i]))
		}
	}
	if results[0].Str("text") != "2026-10-19 · worker · repo-a · lesson one → fixed: one" ||
		results[2].Str("text") != "2026-10-20 · worker · repo-c · lesson four → fixed: shared" {
		t.Fatal(jsonx.Compact(r))
	}
	if !results[1].Has("candidates") || results[1].Str("match") != "repo-a" || !strings.Contains(results[3].Str("error"), "line needs match") ||
		!strings.Contains(results[4].Str("error"), "items[0] already closes") {
		t.Fatal(jsonx.Compact(r))
	}
	text := tk.Read(t, path)
	if !strings.Contains(text, "lesson one → fixed: one\n") || !strings.Contains(text, "lesson four → fixed: shared\n") ||
		!strings.Contains(text, "lesson three\n") || strings.Contains(text, "lesson one → fixed: one → ") {
		t.Fatal(text)
	}

	all := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Items: []core.LogItem{
		{Match: "lesson three", Line: 19, Resolution: "fixed: three"},
	}})
	if !all.Bool("ok") || tk.Get(all, "count") != 1 || resultsOf(t, all)[0].Int("line") != 19 || !all.Has("wrote_bytes") {
		t.Fatal(jsonx.Compact(all))
	}
	before := tk.Read(t, path)
	none := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Items: []core.LogItem{{Match: "nothing like it", Resolution: "x"}}})
	if none.Bool("ok") || !strings.Contains(none.Str("error"), "none of the 1 entries were closed") || tk.Read(t, path) != before {
		t.Fatal(jsonx.Compact(none))
	}
	for want, a := range map[string]core.LogArgs{
		"give no match, line or reopen": {Action: "close", Match: "x", Items: []core.LogItem{{Match: "lesson"}}},
		"at least one entry":            {Action: "close", Items: []core.LogItem{}},
		"annotate edits one":            {Action: "annotate", Items: []core.LogItem{{Match: "lesson"}}},
	} {
		if r := core.LogEntries(v, "infra-example-log", a); r.Bool("ok") || !strings.Contains(r.Str("error"), want) {
			t.Errorf("%s: %s", want, jsonx.Compact(r))
		}
	}
}

func TestLogEntriesAnnotateByLine(t *testing.T) {
	v, root := logVault(t, exampleLog+"- 2026-10-20 · worker · repo-b · lesson three → fixed: 999\n")
	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "annotate", Line: 19, Match: "repo-b", Resolution: "fixed: 1000"})
	if !r.Bool("ok") || r.Str("text") != "2026-10-20 · worker · repo-b · lesson three → fixed: 1000" {
		t.Fatal(jsonx.Compact(r))
	}
	if !strings.Contains(tk.Read(t, filepath.Join(root, logRel)), "lesson two → fixed: abc123\n") {
		t.Fatal(tk.Read(t, filepath.Join(root, logRel)))
	}
	r = core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "annotate", Line: 17, Match: "repo-a", Reopen: true})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "the entry at line 17 is open") {
		t.Fatal(jsonx.Compact(r))
	}
}

// quotedMarkOpen is a lesson quoting the resolution mark as severino-claude's
// lessonlog files it, with the mark written as " -> "; quotedMarkClosed is
// the same lesson quoting the mark itself, closed. lessonlog's tests hold
// the same two lines to the same reading.
const (
	quotedMarkOpen   = "2026-10-21 · worker · repo-c · split at the last ` -> ` of a line"
	quotedMarkClosed = "2026-10-21 · worker · repo-c · split at the last ` → ` of a line → fixed: abc"
)

// The last mark on a line separates an entry from its resolution, and a
// resolution written through close or annotate carries no mark of its own,
// so the entry reads back with exactly the resolution it was given.
func TestLogEntriesResolutionIsAfterTheLastMark(t *testing.T) {
	v, root := logVault(t, "# Example Log\n\n- "+quotedMarkOpen+"\n- "+quotedMarkClosed+"\n")
	path := filepath.Join(root, logRel)
	read := func() []string {
		t.Helper()
		r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "list", Fields: []string{"text", "closed", "resolution"}})
		raw, _ := r.Get("entries")
		var out []string
		for _, e := range raw.([]*jsonx.Obj) {
			out = append(out, jsonx.Compact(e))
		}
		return out
	}
	entry := func(text string, resolution any) string {
		return jsonx.Compact(jsonx.New("text", text, "closed", resolution != nil, "resolution", resolution))
	}
	if got, want := read(), []string{entry(quotedMarkOpen, nil), entry(quotedMarkClosed, "fixed: abc")}; !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}

	r := core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "annotate", Match: "` → `", Resolution: "fixed: def → with a guard"})
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	r = core.LogEntries(v, "infra-example-log", core.LogArgs{Action: "close", Match: "` -> `", Resolution: "→ moved → later"})
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	closedText := "2026-10-21 · worker · repo-c · split at the last ` → ` of a line → fixed: def -> with a guard"
	openText := quotedMarkOpen + " → -> moved -> later"
	if got, want := read(), []string{entry(openText, "-> moved -> later"), entry(closedText, "fixed: def -> with a guard")}; !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if text := tk.Read(t, path); !strings.Contains(text, "\n- "+openText+"\n- "+closedText+"\n") {
		t.Fatal(text)
	}
}
