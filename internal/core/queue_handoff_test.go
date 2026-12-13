package core_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// A close or drop whose resolution says the work went to an item still open
// is refused, in any queue, and its step is the merge that carries the work
// there; the item stays open.
func TestAResolutionHandingWorkToAnOpenItemIsRefusedWithTheMerge(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "Wire the axe probe into the browser gate")
	add(t, v, "Example Tracker", "next", "Shrink the browser harness to breakage rules")
	other := add(t, v, "example-site", "next", "Lint static/js")
	for _, c := range []struct {
		status, resolution, into string
	}{
		{"dropped", "folded into ex-2 (axe-core replaces the contrast probe)", "ex-2"},
		{"dropped", "Covered by decision ex-2; the PUT is rebuilt then", "ex-2"},
		{"closed", "duplicate of " + other + " in the site queue", other},
		{"dropped", "absorbed into ex-2", "ex-2"},
		{"dropped", "superseded by ex-2: the harness shrinks to breakage rules plus axe", "ex-2"},
	} {
		r := core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-1", Status: c.status, Resolution: c.resolution})
		want := core.Call("queue", "action", "merge", "id", "ex-1", "into", c.into)
		if r.Bool("ok") || !slices.ContainsFunc(steps(r), func(s string) bool { return strings.HasPrefix(s, want) }) {
			t.Errorf("%q: %s", c.resolution, jsonx.Compact(r))
		}
	}
	if note := tk.Read(t, filepath.Join(root, trackerQueue)); strings.Contains(note, "[-]") || strings.Contains(note, "[x]") {
		t.Fatal(note)
	}
	// Several items closed at once refuse the one that hands its work over.
	r := core.Queue(v, core.QueueArgs{Action: "close", Items: []core.QueueClose{
		{ID: "ex-1", Status: "dropped", Resolution: "folded into ex-2"},
	}})
	res, _ := tk.Get(r, "results").([]*jsonx.Obj)
	if r.Bool("ok") || len(res) != 1 || res[0].Bool("ok") || !slices.ContainsFunc(steps(res[0]), func(s string) bool { return strings.Contains(s, `"merge"`) }) {
		t.Fatal(jsonx.Compact(r))
	}
	// The step it names carries the work and closes the item.
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "merge", ID: "ex-1", Into: "ex-2"}))
	got := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", ID: "ex-2", Fields: []string{"text"}}))
	if text := tk.Get(got, "items.0.text"); text != "Shrink the browser harness to breakage rules (from ex-1) Wire the axe probe into the browser gate" {
		t.Fatal(text)
	}
}

// A resolution that only mentions an item, or hands work to one already done
// or to no item any queue holds, closes as given.
func TestAResolutionMentioningAnItemOrNamingADoneOneCloses(t *testing.T) {
	_, v := queueVault(t)
	for _, text := range []string{"Probe", "Harness", "Engine", "Lint", "Survey", "Gate", "Hook"} {
		add(t, v, "Example Tracker", "next", text)
	}
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-6", Resolution: "example-tracker@abc1234"}))
	for id, resolution := range map[string]string{
		"ex-1": "follow-up ex-2 filed",
		"ex-2": "example-tracker@def5678 (ex-3 keeps the engine)",
		"ex-3": "duplicate of ex-6",
		"ex-4": "folded into ex-99",
		"ex-5": "covered by the browser survey: ex-1 owns the rest",
		"ex-7": "superseded: the same worker's next hand-back did not repeat it",
	} {
		r := core.Queue(v, core.QueueArgs{Action: "close", ID: id, Status: "dropped", Resolution: resolution})
		if !r.Bool("ok") || tk.Get(r, "item.resolution") != resolution {
			t.Errorf("%s %q: %s", id, resolution, jsonx.Compact(r))
		}
	}
}

// Correcting a closed item's resolution to hand its work to an open item is
// refused too; its steps copy the work into that item by set, then record
// the merge's resolution, which set takes.
func TestCorrectingAResolutionToHandWorkToAnOpenItemIsRefused(t *testing.T) {
	_, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "Old work")
	add(t, v, "Example Tracker", "next", "New work")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-1", Status: "dropped", Resolution: "stale"}))
	r := core.Queue(v, core.QueueArgs{Action: "set", ID: "ex-1", Resolution: "folded into ex-2"})
	copyText := core.Call("queue", "action", "set", "id", "ex-2", "text", "New work (from ex-1) Old work")
	if r.Bool("ok") || len(steps(r)) != 1 || !strings.HasPrefix(steps(r)[0], copyText) {
		t.Fatal(jsonx.Compact(r))
	}
	got := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", ID: "ex-1", Fields: []string{"resolution"}}))
	if tk.Get(got, "items.0.resolution") != "stale" {
		t.Fatal(jsonx.Compact(got))
	}
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: "ex-1", Resolution: "merged into ex-2"}))
}

// Closing an item warns with every other item, in any queue, whose
// resolution names it, each with its id and text, so the closer checks the
// work carried each; a merge's resolution is left out, since merge copied
// its text, and a close no other resolution names has no warning.
func TestClosingAnItemWarnsOfEveryItemWhoseResolutionNamesIt(t *testing.T) {
	_, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "The harness shrinks")
	add(t, v, "Example Tracker", "next", "Axe in the browser gate")
	add(t, v, "Example Tracker", "next", "Lint the scripts")
	add(t, v, "Example Tracker", "next", "Merged duplicate")
	site := add(t, v, "example-site", "next", "Site contrast probe")
	add(t, v, "Example Tracker", "next", "Unrelated")
	// Written as these were before close refused them.
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-2", Status: "dropped", Resolution: "stale"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: "ex-2", Resolution: "stale, see ex-1"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: site, Status: "dropped", Resolution: "the gate moves with ex-1"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-3", Status: "dropped", Resolution: "ex-10 has it"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "merge", ID: "ex-4", Into: "ex-1"}))

	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-1", Resolution: "example-tracker@abc1234"}))
	w := r.Str("warning")
	for _, want := range []string{"ex-2", "Axe in the browser gate", site, "Site contrast probe"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
	for _, not := range []string{"ex-3", "ex-4", "Merged duplicate"} {
		if strings.Contains(w, not) {
			t.Errorf("warning names %q: %s", not, w)
		}
	}
	if r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-5", Resolution: "done"})); r.Has("warning") {
		t.Fatal(jsonx.Compact(r))
	}
	// A close over several warns in each item's own result; a no_op repeat does not.
	add(t, v, "Example Tracker", "next", "Seventh")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: "ex-5", Resolution: "done, ex-6 next"}))
	many := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", Resolution: "done", Items: []core.QueueClose{{ID: "ex-6"}, {ID: "ex-1", Resolution: "example-tracker@abc1234"}}}))
	res, _ := tk.Get(many, "results").([]*jsonx.Obj)
	if !strings.Contains(res[0].Str("warning"), "ex-5") || res[1].Has("warning") {
		t.Fatal(jsonx.Compact(many))
	}
}
