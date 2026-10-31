package core_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// One close over several items gives each its own result, closes every item
// it can whatever the others do, and rewrites each queue note once.
func TestOneCloseClosesSeveralItemsEachWithItsOwnResult(t *testing.T) {
	root, v := queueVault(t)
	for _, s := range []string{"First", "Second", "Third"} {
		add(t, v, "Example Tracker", "next", s)
	}
	add(t, v, "example-site", "next", "Elsewhere")
	writes := map[string]int{}
	prev := fsx.BeforeReplace
	t.Cleanup(func() { fsx.BeforeReplace = prev })
	fsx.BeforeReplace = func(rel string) { writes[rel]++ }

	r := core.Queue(v, core.QueueArgs{Action: "close", Resolution: "stale", Items: []core.QueueClose{
		{ID: "ex-1", Resolution: "example-tracker@abc1234"},
		{ID: "ex-2", Status: "dropped"},
		{ID: "ex-99", Resolution: "never filed"},
		{ID: "not an id"},
		{ID: "example-site-1"},
		{ID: "ex-1", Resolution: "again"},
	}})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "3 of 6") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
	for i, want := range []struct {
		ok                 bool
		status, resolution string
	}{
		{true, "closed", "example-tracker@abc1234"},
		{true, "dropped", "stale"},
		{false, "", ""},
		{false, "", ""},
		{true, "closed", "stale"},
		{false, "", ""},
	} {
		got, _ := tk.Get(r, "results").([]*jsonx.Obj)
		res := got[i]
		if res.Bool("ok") != want.ok || res.Str("id") == "" || want.ok && (res.Str("status") != want.status || res.Str("resolution") != want.resolution) ||
			!want.ok && !res.Has("next_steps") {
			t.Errorf("results[%d]: %s", i, jsonx.Compact(res))
		}
	}
	tracker := tk.Read(t, filepath.Join(root, trackerQueue))
	open, closed, _ := strings.Cut(tracker, "## Closed")
	if !strings.Contains(open, "Third") || !strings.Contains(closed, "[x] First") || !strings.Contains(closed, "[-] Second") ||
		!strings.Contains(closed, "[resolution:: example-tracker@abc1234]") {
		t.Fatal(tracker)
	}
	if writes[trackerQueue] != 1 || writes["01 Projects/example-site/Queue.md"] != 1 {
		t.Fatalf("each queue is rewritten once: %v", writes)
	}
}

// A close over several items whose queue changes under it, by a writer that
// skipped the lock, re-runs on what is there and reports what it wrote.
func TestACloseOverSeveralItemsReRunsOnAnOutsideAppend(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "First")
	add(t, v, "Example Tracker", "next", "Second")
	wait := tk.AppendDuringWrite(t, root, trackerQueue, "- [ ] Typed in Obsidian #queue/next  [id:: ex-9]", false)
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", Resolution: "done", Items: []core.QueueClose{{ID: "ex-1"}, {ID: "ex-2"}}}))
	wait()
	note := tk.Read(t, filepath.Join(root, trackerQueue))
	if tk.Get(r, "count") != 2 || !strings.Contains(note, "Typed in Obsidian") || strings.Count(note, "[resolution:: done]") != 2 {
		t.Fatal(jsonx.Compact(r), note)
	}
}

// A close over items already closed as asked changes nothing and writes
// nothing; one item with an id or agent beside items is refused.
func TestACloseOverSeveralItemsAlreadyClosedWritesNothing(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "First")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: "ex-1", Resolution: "done"}))
	before := tk.Read(t, filepath.Join(root, trackerQueue))
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", Items: []core.QueueClose{{ID: "ex-1", Resolution: "done"}}}))
	if tk.Get(r, "results.0.no_op") != true || tk.Read(t, filepath.Join(root, trackerQueue)) != before {
		t.Fatal(jsonx.Compact(r))
	}
	// Another resolution with the same status is a no-op answering the one
	// stored; another status is refused, and fails only its own result.
	add(t, v, "Example Tracker", "next", "Second")
	before = tk.Read(t, filepath.Join(root, trackerQueue))
	r = mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", Items: []core.QueueClose{{ID: "ex-1", Resolution: "example-tracker@abc1234"}}}))
	if tk.Get(r, "results.0.no_op") != true || tk.Get(r, "results.0.resolution") != "done" || tk.Read(t, filepath.Join(root, trackerQueue)) != before {
		t.Fatal(jsonx.Compact(r))
	}
	r = core.Queue(v, core.QueueArgs{Action: "close", Items: []core.QueueClose{
		{ID: "ex-1", Status: "dropped", Resolution: "not needed"},
		{ID: "ex-2", Resolution: "example-tracker@def5678"},
	}})
	if r.Bool("ok") || tk.Get(r, "results.0.ok") != false || !strings.Contains(tk.Get(r, "results.0.error").(string), "already closed") ||
		tk.Get(r, "results.1.ok") != true || tk.Get(r, "results.1.no_op") != nil {
		t.Fatal(jsonx.Compact(r))
	}
	for _, a := range []core.QueueArgs{
		{Action: "close", ID: "ex-1", Items: []core.QueueClose{{ID: "ex-1"}}},
		{Action: "close", Items: []core.QueueClose{}},
	} {
		if r := core.Queue(v, a); r.Bool("ok") || !r.Has("next_steps") {
			t.Fatal(jsonx.Compact(r))
		}
	}
}

const siteQueue = "01 Projects/example-site/Queue.md"

// A merge or a move across queues writes the note that gains the work
// before it closes the old item, so a failure between the two leaves a
// duplicate, never a lost item; the failure names the step, what was
// written, and the same call as the way to finish, which then completes
// without filing or folding the work twice.
func TestAFailureBetweenTheStepsLeavesADuplicateAndARetryFinishes(t *testing.T) {
	for _, action := range []string{"move", "merge"} {
		t.Run(action, func(t *testing.T) {
			root, v := queueVault(t)
			into := add(t, v, "example-site", "next", "Stays")
			from := add(t, v, "Example Tracker", "next", "Goes")
			args := core.QueueArgs{Action: action, ID: from, Project: "example-site"}
			if action == "merge" {
				args = core.QueueArgs{Action: action, ID: from, Into: into}
			}
			var order []string
			prev := fsx.BeforeReplace
			t.Cleanup(func() { fsx.BeforeReplace = prev })
			fsx.BeforeReplace = func(rel string) {
				order = append(order, rel)
				if rel == siteQueue && len(order) == 1 {
					// An outside writer leaves a line the queue cannot read in
					// the old item's note, so its close is refused.
					path := filepath.Join(root, trackerQueue)
					tk.Write(t, path, strings.Replace(tk.Read(t, path), "\n\n## Closed", "\n"+unparsedLine+"\n\n## Closed", 1))
				}
			}
			r := core.Queue(v, args)
			if r.Bool("ok") || r.Str("failed_step") != "close "+from || !tk.Has(r, "written") ||
				!strings.HasPrefix(jsonx.Compact(tk.Get(r, "next_steps.0")), `"queue(action=\"`+action+`\"`) {
				t.Fatal(jsonx.Compact(r))
			}
			if len(order) != 1 || order[0] != siteQueue {
				t.Fatalf("writes in order %v; the target's note comes first", order)
			}
			site := tk.Read(t, filepath.Join(root, siteQueue))
			if !strings.Contains(site, "Goes") {
				t.Fatalf("the target lost the work:\n%s", site)
			}
			if item(t, v, from).Str("status") != "open" {
				t.Fatal("the old item closed though its note took no write")
			}
			path := filepath.Join(root, trackerQueue)
			tk.Write(t, path, strings.Replace(tk.Read(t, path), unparsedLine+"\n", "", 1))
			fsx.BeforeReplace = prev
			again := mustOK(t, core.Queue(v, args))
			if site := tk.Read(t, filepath.Join(root, siteQueue)); strings.Count(site, "Goes") != 1 {
				t.Fatalf("the retry filed the work twice:\n%s", site)
			}
			if old := item(t, v, from); old.Str("status") != "closed" || !strings.HasSuffix(old.Str("resolution"), again.Str("id")) {
				t.Fatal(jsonx.Compact(old), jsonx.Compact(again))
			}
		})
	}
}

// A move whose target note takes an outside append inside its write re-runs
// on what is there: the appended line stays, and the item is filed once,
// under an id past the one appended.
func TestAMoveReRunsOnAnOutsideAppendToTheTarget(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "example-site", "next", "Already there")
	from := add(t, v, "Example Tracker", "next", "Goes")
	wait := tk.AppendDuringWrite(t, root, siteQueue, "- [ ] Typed in Obsidian #queue/next  [id:: example-site-5]", false)
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "move", ID: from, Project: "example-site"}))
	wait()
	site := tk.Read(t, filepath.Join(root, siteQueue))
	if r.Str("id") != "example-site-6" || !strings.Contains(site, "Typed in Obsidian") || strings.Count(site, "Goes") != 1 {
		t.Fatal(jsonx.Compact(r), site)
	}
}
