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

// An agent holds any number of items; a relaunch that files the same goal
// again gets the item it already holds.
func TestAnAgentHoldsManyItemsAndARelaunchFilesNoSecond(t *testing.T) {
	_, v := queueVault(t)
	agent := func(a *core.QueueArgs) { a.Agent, a.Owner = "a1", new("worker") }
	first := add(t, v, "Example Tracker", "delegated", "Build the store", agent)
	again := mustOK(t, core.Queue(v, core.QueueArgs{Action: "add", Project: "Example Tracker", Kind: "delegated", Text: new("Build the store"), Agent: "a1"}))
	if again.Str("id") != first || !again.Bool("no_op") {
		t.Fatal(jsonx.Compact(again))
	}
	second := add(t, v, "Example Tracker", "delegated", "Build the index", agent)
	queued := add(t, v, "Example Tracker", "next", "Queued")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: queued, Agent: "a1", Kind: "delegated"}))
	found := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Agent: "a1", Full: true}))
	if want := []string{first, second, queued}; !slices.Equal(ids(found), want) {
		t.Fatal(jsonx.Compact(found))
	}
	r := core.Queue(v, core.QueueArgs{Action: "close", Agent: "a1", Resolution: "x"})
	for _, id := range []string{first, second, queued} {
		if r.Bool("ok") || !strings.Contains(r.Str("error"), id) {
			t.Fatal(jsonx.Compact(r))
		}
	}
}

// A claim cannot take an item another agent holds, nor a done one, and a
// claim leaves the item open.
func TestAClaimNeverOrphansAnotherWorker(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "next", "Contested")
	claim := func(agent string) *jsonx.Obj {
		return core.Queue(v, core.QueueArgs{Action: "set", ID: id, Claim: true, Owner: new("worker"), Agent: agent, Kind: "delegated"})
	}
	mustOK(t, claim("a1"))
	r := claim("a2")
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "a1") || r.Str("agent") != "a1" || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
	if got := tk.Get(mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", ID: "", Agent: "a1", Full: true})), "items.0.id"); got != id {
		t.Fatal(got)
	}
	// The holder's own claim of a returned item reopens it.
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Status: "returned"}))
	if r := mustOK(t, claim("a1")); tk.Get(r, "item.status") != "open" {
		t.Fatal(jsonx.Compact(r))
	}
	done := add(t, v, "Example Tracker", "next", "Finished")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: done, Status: "dropped", Resolution: "not needed"}))
	r = core.Queue(v, core.QueueArgs{Action: "set", ID: done, Claim: true, Owner: new("worker"), Agent: "a3"})
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "dropped") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
}

// release hands a held item back to the queue as unowned next work.
func TestAReleasedItemGoesBackToTheQueue(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "next", "Hand back")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Claim: true, Owner: new("worker"), Agent: "a1", Kind: "delegated"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Status: "returned"}))
	if r := core.Queue(v, core.QueueArgs{Action: "set", ID: id, Agent: "a2", Release: true}); r.Bool("ok") || !strings.Contains(r.Str("error"), "a1") {
		t.Fatal("another agent's release", jsonx.Compact(r))
	}
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Agent: "a1", Release: true}))
	if tk.Get(r, "item.kind") != "next" || tk.Get(r, "item.status") != "open" || tk.Has(r, "item.agent") || tk.Get(r, "item.owner") != nil || r.Has("warning") {
		t.Fatal(jsonx.Compact(r))
	}
	if ready := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Project: "Example Tracker", Ready: true})); !slices.Contains(ids(ready), id) {
		t.Fatal(jsonx.Compact(ready))
	}
	if r := core.Queue(v, core.QueueArgs{Action: "set", ID: id, Release: true, Claim: true, Owner: new("x")}); r.Bool("ok") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
}

// Changing or closing an item a worker holds, without naming that worker,
// goes through and says who holds it.
func TestTouchingAHeldItemWarnsWhoHoldsIt(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "delegated", "Held", func(a *core.QueueArgs) { a.Agent = "a1" })
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Text: new("Held, retitled")}))
	if !strings.Contains(r.Str("warning"), "a1") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Agent: "a1", Text: new("By its holder")})); r.Has("warning") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Agent: "a2"})); !strings.Contains(r.Str("warning"), "a1") {
		t.Fatal("retargeting says who held it", jsonx.Compact(r))
	}
	if r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: id, Resolution: "example-tracker@abc1234"})); !strings.Contains(r.Str("warning"), "a2") {
		t.Fatal(jsonx.Compact(r))
	}
	free := add(t, v, "Example Tracker", "next", "Nobody holds it")
	if r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: free, Resolution: "done"})); r.Has("warning") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestAnItemCarriesItsTranscriptPath(t *testing.T) {
	root, v := queueVault(t)
	path := "/Users/example/.claude/projects/p/agent-a1.jsonl"
	id := add(t, v, "Example Tracker", "delegated", "Build it", func(a *core.QueueArgs) { a.Agent, a.Transcript = "a1", new(path) })
	if note := tk.Read(t, filepath.Join(root, trackerQueue)); !strings.Contains(note, "[transcript:: "+path+"]") {
		t.Fatal(note)
	}
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Agent: "a1", Fields: []string{"id", "transcript"}}))
	if got := jsonx.Compact(tk.Get(r, "items")); got != `[{"id":"`+id+`","transcript":"`+path+`"}]` {
		t.Fatal(got)
	}
	r = mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Transcript: new("")}))
	if tk.Has(r, "item.transcript") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := core.Queue(v, core.QueueArgs{Action: "set", ID: id, Transcript: new("relative.jsonl")}); r.Bool("ok") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
}

// Every new item carries the date it was filed; a worker's item carries the
// branch its work lands on, and list returns them.
func TestAnItemCarriesItsCreatedDateAndBase(t *testing.T) {
	root, v := queueVault(t)
	id := add(t, v, "Example Tracker", "delegated", "Build it", func(a *core.QueueArgs) { a.Agent, a.Base = "a1", new("feat/store") })
	if note := tk.Read(t, filepath.Join(root, trackerQueue)); !strings.Contains(note,
		"[base:: feat/store]  [id:: "+id+"]"+filed+"\n") {
		t.Fatal(note)
	}
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Agent: "a1", Fields: []string{"id", "created", "base"}}))
	if got := jsonx.Compact(tk.Get(r, "items")); got != `[{"id":"`+id+`","base":"feat/store","created":"2026-10-22"}]` {
		t.Fatal(got)
	}
	r = mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Base: new("")}))
	if tk.Has(r, "item.base") || tk.Get(r, "item.created") != "2026-10-22" {
		t.Fatal(jsonx.Compact(r))
	}
	if r := core.Queue(v, core.QueueArgs{Action: "set", ID: id, Base: new("two words")}); r.Bool("ok") || !r.Has("next_steps") {
		t.Error(jsonx.Compact(r))
	}
}

// A claim with kind delegated also takes a decision, when the coordinating session
// (main) owns it or nobody does; any other owner keeps it.
func TestAClaimTakesTheCoordinatingSessionsDecision(t *testing.T) {
	root, v := queueVault(t)
	claim := func(id, agent string) *jsonx.Obj {
		return core.Queue(v, core.QueueArgs{Action: "set", ID: id, Claim: true, Owner: new("worker"), Agent: agent, Kind: "delegated"})
	}
	owned := add(t, v, "Example Tracker", "decision", "Pick the store", func(a *core.QueueArgs) { a.Owner = new("main") })
	r := mustOK(t, claim(owned, "a1"))
	if tk.Get(r, "item.kind") != "delegated" || tk.Get(r, "item.owner") != "worker" || tk.Get(r, "item.agent") != "a1" ||
		tk.Get(r, "item.id") != owned || tk.Get(r, "item.text") != "Pick the store" || tk.Get(r, "item.status") != "open" {
		t.Fatal(jsonx.Compact(r))
	}
	unowned := add(t, v, "Example Tracker", "decision", "Pick the index")
	if r := mustOK(t, claim(unowned, "a2")); tk.Get(r, "item.kind") != "delegated" || tk.Get(r, "item.agent") != "a2" {
		t.Fatal(jsonx.Compact(r))
	}
	alexs := add(t, v, "Example Tracker", "decision", "The owner decides", func(a *core.QueueArgs) { a.Owner = new("alex") })
	path := filepath.Join(root, trackerQueue)
	before := tk.Read(t, path)
	r = claim(alexs, "a3")
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "alex") || r.Str("owner") != "alex" {
		t.Fatal(jsonx.Compact(r))
	}
	if tk.Read(t, path) != before {
		t.Fatal("a refused claim changed the note")
	}
	// Without a claim a decision still does not become delegated.
	if r := core.Queue(v, core.QueueArgs{Action: "set", ID: alexs, Kind: "delegated", Agent: "a3"}); r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", Agent: "a1", Resolution: "example-tracker@abc1234"}))
	if got := tk.Get(mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Project: "Example Tracker", Status: "closed", Full: true})), "items.0.id"); got != owned {
		t.Fatal(got)
	}
}

// A done item is not brought back by a status write or a claim.
func TestADoneItemIsNotReopenedByStatusOrClaim(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "next", "Finished")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: id, Resolution: "example-tracker@abc1234"}))
	for _, a := range []core.QueueArgs{
		{Action: "set", ID: id, Status: "open"},
		{Action: "set", ID: id, Claim: true, Owner: new("worker"), Agent: "a1"},
	} {
		r := core.Queue(v, a)
		if r.Bool("ok") || !strings.Contains(r.Str("error"), "closed") || !r.Has("next_steps") {
			t.Fatal(jsonx.Compact(r))
		}
	}
}

// A closed or dropped item's resolution is corrected by set, which accepts
// nothing else a done item refuses, and an open item has no resolution to set.
func TestSetCorrectsADoneItemsResolution(t *testing.T) {
	_, v := queueVault(t)
	closed := add(t, v, "Example Tracker", "next", "Finished")
	dropped := add(t, v, "Example Tracker", "next", "Abandoned")
	open := add(t, v, "Example Tracker", "next", "Still going")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: closed, Resolution: "example-tracker@abc1234"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: dropped, Status: "dropped", Resolution: "not needed"}))
	want := map[string]string{closed: "example-tracker@def5678", dropped: "superseded by another item"}
	for id, res := range want {
		mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Resolution: res}))
	}
	listed := jsonx.Compact(mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Project: "Example Tracker", Status: "all", Full: true})))
	for _, res := range want {
		if !strings.Contains(listed, res) {
			t.Fatal(listed)
		}
	}
	if strings.Contains(listed, "abc1234") || strings.Contains(listed, "not needed") {
		t.Fatal(listed)
	}
	for _, a := range []core.QueueArgs{
		{Action: "set", ID: closed, Resolution: "x", Status: "open"},
		{Action: "set", ID: closed, Resolution: "x", Claim: true, Owner: new("worker")},
		{Action: "set", ID: closed, Resolution: "x", Agent: "a1"},
		{Action: "set", ID: closed, Resolution: "x", Kind: "delegated"},
		{Action: "set", ID: open, Resolution: "x"},
		{Action: "set", ID: closed, Resolution: "two\nlines"},
	} {
		if r := core.Queue(v, a); r.Bool("ok") || !r.Has("next_steps") {
			t.Fatal(jsonx.Compact(r))
		}
	}
}

// sameSet reports whether got, a list of strings, holds exactly want.
func sameSet(got any, want ...string) bool {
	list, _ := got.([]string)
	return len(list) == len(want) && !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(list, w) })
}

// item is one item read whole by id, whatever its status.
func item(t *testing.T, v *core.Vault, id string) *jsonx.Obj {
	t.Helper()
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", ID: id, Full: true}))
	got, _ := tk.Get(r, "items").([]*jsonx.Obj)
	if len(got) != 1 {
		t.Fatalf("%s: %s", id, jsonx.Compact(r))
	}
	return got[0]
}

func ready(t *testing.T, v *core.Vault, project string) []string {
	t.Helper()
	return ids(mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Project: project, Ready: true, Full: true})))
}

// A merge folds the duplicate into the item that stays: the source's text
// is appended, blocked_by and repos are joined, the source's links fill only
// the keys the target lacks, the higher priority wins, and the target keeps
// its owner, kind and the rest. The source closes "merged into", and every
// item in any queue that waited on it now waits on the target, so closing
// the source unblocks nothing early.
func TestAMergeFoldsTheDuplicateIntoTheItemThatStays(t *testing.T) {
	_, v := queueVault(t)
	blocker := add(t, v, "Example Tracker", "next", "Blocker")
	other := add(t, v, "Example Tracker", "next", "Other blocker")
	into := add(t, v, "Example Tracker", "next", "Keep this", func(a *core.QueueArgs) {
		a.Owner, a.Links, a.BlockedBy, a.Repos, a.Priority = new("alice"), map[string]string{"branch": "pass/keep"}, []string{blocker}, []string{"example-tracker"}, new("low")
	})
	// The duplicate waits on the target (ex-3), which does not come to wait
	// on itself.
	from := add(t, v, "Example Tracker", "follow-up", "Duplicate", func(a *core.QueueArgs) {
		a.Owner, a.Links, a.BlockedBy, a.Repos, a.Priority = new("bob"), map[string]string{"branch": "pass/dup", "pr": "12"}, []string{blocker, other, "ex-3"}, []string{"example-tracker-ext"}, new("high")
	})
	here := add(t, v, "Example Tracker", "next", "Waits on both", func(a *core.QueueArgs) { a.BlockedBy = []string{from, into} })
	there := add(t, v, "example-site", "next", "Waits elsewhere", func(a *core.QueueArgs) { a.BlockedBy = []string{from} })

	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "merge", ID: from, Into: into}))
	if r.Str("id") != into || tk.Get(r, "merged.resolution") != "merged into "+into ||
		!sameSet(tk.Get(r, "dependents"), here, there) {
		t.Fatal(jsonx.Compact(r))
	}
	got := item(t, v, into)
	want := jsonx.New("id", into, "project", "Example Tracker", "kind", "next", "status", "open", "owner", "alice",
		"text", "Keep this (from "+from+") Duplicate", "links", jsonx.New("pr", "12", "branch", "pass/keep"),
		"blocked_by", []string{blocker, other},
		"blocked_by_status", []*jsonx.Obj{jsonx.New("id", blocker, "status", "open"), jsonx.New("id", other, "status", "open")}, "repos", []string{"example-tracker", "example-tracker-ext"},
		"created", "2026-10-22", "priority", "high")
	if jsonx.Compact(got) != jsonx.Compact(want) {
		t.Fatalf("merged item:\n got %s\nwant %s", jsonx.Compact(got), jsonx.Compact(want))
	}
	if src := item(t, v, from); src.Str("status") != "closed" || src.Str("resolution") != "merged into "+into || src.Str("owner") != "bob" {
		t.Fatal(jsonx.Compact(src))
	}
	for _, id := range []string{here, there} {
		if jsonx.Compact(tk.Get(item(t, v, id), "blocked_by")) != jsonx.Compact([]string{into}) {
			t.Fatal(id, jsonx.Compact(item(t, v, id)))
		}
	}
	if slices.Contains(ready(t, v, "example-site"), there) {
		t.Fatal("a dependent of the merged duplicate became ready while the target is open")
	}
	// The same merge again changes nothing.
	if again := mustOK(t, core.Queue(v, core.QueueArgs{Action: "merge", ID: from, Into: into})); !again.Bool("no_op") {
		t.Fatal(jsonx.Compact(again))
	}
}

// A merge across queues writes both notes, and a target that waited on the
// duplicate stops waiting on itself.
func TestAMergeAcrossQueuesDropsTheTargetsWaitOnTheDuplicate(t *testing.T) {
	_, v := queueVault(t)
	from := add(t, v, "Example Tracker", "next", "Filed here first", func(a *core.QueueArgs) { a.Priority = new("medium") })
	into := add(t, v, "example-site", "next", "Filed there", func(a *core.QueueArgs) { a.BlockedBy = []string{from} })
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "merge", ID: from, Into: into}))
	if tk.Get(r, "item.blocked_by") != nil || tk.Get(r, "item.priority") != "medium" || tk.Get(r, "merged.project") != "Example Tracker" {
		t.Fatal(jsonx.Compact(r))
	}
	if item(t, v, from).Str("status") != "closed" {
		t.Fatal(jsonx.Compact(item(t, v, from)))
	}
}

// A queue line that still carries the retired owns field lists without it,
// and the item's next write leaves it out.
func TestARetiredOwnsFieldLeavesTheLineOnItsNextWrite(t *testing.T) {
	root, v := queueVault(t)
	id := add(t, v, "Example Tracker", "delegated", "Build it", func(a *core.QueueArgs) { a.Agent = "a1" })
	path := filepath.Join(root, trackerQueue)
	note := tk.Read(t, path)
	marked := strings.Replace(note, "  [id:: "+id+"]", "  [owns:: a,b]  [id:: "+id+"]", 1)
	if marked == note {
		t.Fatal(note)
	}
	tk.Write(t, path, marked)
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Agent: "a1", Fields: []string{"id", "text", "agent"}}))
	if got := jsonx.Compact(tk.Get(r, "items")); got != `[{"id":"`+id+`","text":"Build it","agent":"a1"}]` {
		t.Fatal(got)
	}
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Priority: new("high")}))
	if after := tk.Read(t, path); strings.Contains(after, "owns") || !strings.Contains(after, "[priority:: high]") {
		t.Fatal(after)
	}
}

// A move refiles the item in another project's queue with every field,
// under that queue's next id, closes the old item "moved to <new id>", and
// points every dependent at the new id.
func TestAMoveRefilesTheItemWithEveryFieldUnderTheTargetsNextID(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "example-site", "next", "Already there")
	from := add(t, v, "Example Tracker", "delegated", "Refile me", func(a *core.QueueArgs) {
		a.Owner, a.Agent, a.Origin, a.Links = new("worker"), "a1", "example-tracker", map[string]string{"branch": "pass/x", "pr": "7"}
		a.BlockedBy, a.Repos, a.Base = []string{"example-site-1"}, []string{"example-site"}, new("next")
		a.Transcript, a.Priority = new("/var/agents/a1.jsonl"), new("highest")
	})
	dep := add(t, v, "Example Tracker", "next", "Waits on it", func(a *core.QueueArgs) { a.BlockedBy = []string{from} })
	before := item(t, v, from)

	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "move", ID: from, Project: "example-site"}))
	if r.Str("id") != "example-site-2" || r.Str("project") != "example-site" || tk.Get(r, "moved.resolution") != "moved to example-site-2" ||
		jsonx.Compact(tk.Get(r, "dependents")) != jsonx.Compact([]string{dep}) || !strings.Contains(r.Str("warning"), "a1") {
		t.Fatal(jsonx.Compact(r))
	}
	want := before.Clone().Set("id", "example-site-2").Set("project", "example-site")
	if got := item(t, v, "example-site-2"); jsonx.Compact(got) != jsonx.Compact(want) {
		t.Fatalf("moved item:\n got %s\nwant %s", jsonx.Compact(got), jsonx.Compact(want))
	}
	if old := item(t, v, from); old.Str("status") != "closed" || old.Str("resolution") != "moved to example-site-2" {
		t.Fatal(jsonx.Compact(old))
	}
	if jsonx.Compact(tk.Get(item(t, v, dep), "blocked_by")) != `["example-site-2"]` {
		t.Fatal(jsonx.Compact(item(t, v, dep)))
	}
	note := tk.Read(t, filepath.Join(root, "01 Projects/example-site/Queue.md"))
	if strings.Count(note, "Refile me") != 1 {
		t.Fatal(note)
	}
	if again := mustOK(t, core.Queue(v, core.QueueArgs{Action: "move", ID: from, Project: "example-site"})); !again.Bool("no_op") || again.Str("id") != "example-site-2" {
		t.Fatal(jsonx.Compact(again))
	}
}

// A move into a project with no queue yet creates it, as add does.
func TestAMoveIntoAProjectWithoutAQueueCreatesIt(t *testing.T) {
	_, v := queueVault(t)
	from := add(t, v, "Example Tracker", "next", "Cross-cutting")
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "move", ID: from, Project: "backlog"}))
	if r.Str("id") != "backlog-1" || !r.Bool("created_queue") {
		t.Fatal(jsonx.Compact(r))
	}
}

// A refused merge or move changes no note: a missing id, an item merged
// into itself, a move into the queue it is in, a done item, and a field
// change given with either.
func TestARefusedMergeOrMoveChangesNothing(t *testing.T) {
	root, v := queueVault(t)
	a := add(t, v, "Example Tracker", "next", "First")
	b := add(t, v, "Example Tracker", "next", "Second")
	site := add(t, v, "example-site", "next", "Elsewhere")
	done := add(t, v, "Example Tracker", "next", "Done")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: done, Resolution: "x"}))
	notes := []string{trackerQueue, "01 Projects/example-site/Queue.md"}
	before := map[string]string{}
	for _, rel := range notes {
		before[rel] = tk.Read(t, filepath.Join(root, rel))
	}
	for name, args := range map[string]core.QueueArgs{
		"merge from a missing id":   {Action: "merge", ID: "ex-99", Into: a},
		"merge into a missing id":   {Action: "merge", ID: a, Into: "ex-99"},
		"merge into itself":         {Action: "merge", ID: a, Into: a},
		"merge without into":        {Action: "merge", ID: a},
		"merge a done item":         {Action: "merge", ID: done, Into: a},
		"merge into a done item":    {Action: "merge", ID: a, Into: done},
		"merge with a field change": {Action: "merge", ID: a, Into: b, Owner: new("someone")},
		"merge with a project":      {Action: "merge", ID: a, Into: site, Project: "example-site"},
		"move a missing id":         {Action: "move", ID: "ex-99", Project: "example-site"},
		"move into its own queue":   {Action: "move", ID: a, Project: "Example Tracker"},
		"move without a queue":      {Action: "move", ID: a},
		"move a done item":          {Action: "move", ID: done, Project: "example-site"},
		"move with into":            {Action: "move", ID: a, Into: b, Project: "example-site"},
		"move with a field change":  {Action: "move", ID: a, Project: "example-site", Text: new("New text")},
	} {
		t.Run(name, func(t *testing.T) {
			refusedWith(t, core.Queue(v, args))
			for _, rel := range notes {
				if tk.Read(t, filepath.Join(root, rel)) != before[rel] {
					t.Fatalf("%s changed", rel)
				}
			}
		})
	}
}

// An add whose text is the same work as an open item of its kind answers
// with that item and writes nothing; a number that differs, another kind, a
// done item, a negation or an agent the item lacks files a new one.
func TestAnAddThatNearlyRepeatsAnOpenItemAnswersWithIt(t *testing.T) {
	root, v := queueVault(t)
	first := add(t, v, "Example Tracker", "follow-up", "the store's lock in internal/fsx drops a waiting writer's append")
	before := tk.Read(t, filepath.Join(root, trackerQueue))
	for _, same := range []string{
		"The store's lock in internal/fsx drops a waiting writer's append.",
		"internal/fsx: the store's lock drops a waiting writer's append",
		"the store's lock in internal/fsx drops a waiting writer's append (relayed)",
	} {
		r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "add", Project: "Example Tracker", Kind: "follow-up", Text: new(same)}))
		if r.Str("id") != first || !r.Bool("no_op") || tk.Read(t, filepath.Join(root, trackerQueue)) != before {
			t.Fatal(same, jsonx.Compact(r))
		}
	}
	add(t, v, "Example Tracker", "next", "Review the register item on line 90")
	add(t, v, "Example Tracker", "next", "`mise run check`.")
	done := add(t, v, "Example Tracker", "next", "Retire the old field")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: done, Resolution: "example-tracker@abc1234"}))
	for _, c := range []struct {
		kind, text string
		agent      string
	}{
		{"next", "Review the register item on line 93", ""},
		{"next", "`mise run check` (not run).", ""},
		{"next", "Retire the old field", ""},
		{"decision", "the store's lock in internal/fsx drops a waiting writer's append", ""},
		{"follow-up", "the store's lock in internal/fsx drops a waiting writer's append", "w1"},
	} {
		r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "add", Project: "Example Tracker", Kind: c.kind, Text: new(c.text), Agent: c.agent}))
		if r.Bool("no_op") {
			t.Fatal(c.text, jsonx.Compact(r))
		}
	}
	// The agent's own item answers its near repeat.
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "add", Project: "Example Tracker", Kind: "follow-up", Agent: "w1",
		Text: new("The store's lock in internal/fsx drops a waiting writer's append.")}))
	if !r.Bool("no_op") || r.Str("id") == first {
		t.Fatal(jsonx.Compact(r))
	}
}
