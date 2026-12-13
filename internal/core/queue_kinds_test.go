package core_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// set moves an item among next, follow-up and decision in place: its id,
// links, owner and the blocked_by of every item waiting on it stay.
func TestSetChangesKindKeepingIdLinksAndDependents(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "next", "Settle the store", func(a *core.QueueArgs) {
		a.Links = map[string]string{"branch": "pass/store"}
		a.Owner = new("alex")
	})
	waiting := add(t, v, "Example Tracker", "next", "Build on the store", func(a *core.QueueArgs) { a.BlockedBy = []string{id} })
	for _, kind := range []string{"follow-up", "decision", "next", "decision", "follow-up"} {
		r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Kind: kind}))
		if r.Str("id") != id {
			t.Fatal(jsonx.Compact(r))
		}
		got := item(t, v, id)
		if got.Str("kind") != kind || tk.Get(got, "links.branch") != "pass/store" || got.Str("owner") != "alex" || got.Str("status") != "open" {
			t.Fatal(kind, jsonx.Compact(got))
		}
		if !sameSet(tk.Get(item(t, v, waiting), "blocked_by"), id) {
			t.Fatal(jsonx.Compact(item(t, v, waiting)))
		}
	}
}

// A delegated item leaving delegated is handed back from its worker, as
// release does; an owner given in the same call is kept.
func TestSetKindOffDelegatedReleasesTheWorker(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "delegated", "Build the store", func(a *core.QueueArgs) { a.Agent = "a1"; a.Owner = new("worker") })
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Status: "returned"}))
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: id, Kind: "follow-up"}))
	got := item(t, v, id)
	if got.Str("kind") != "follow-up" || got.Has("agent") || tk.Get(got, "owner") != nil || got.Str("status") != "open" {
		t.Fatal(jsonx.Compact(got))
	}
	other := add(t, v, "Example Tracker", "delegated", "Ship it?", func(a *core.QueueArgs) { a.Agent = "a2" })
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "set", ID: other, Kind: "decision", Owner: new("main")}))
	if got := item(t, v, other); got.Str("kind") != "decision" || got.Str("owner") != "main" || got.Has("agent") {
		t.Fatal(jsonx.Compact(got))
	}
}

// A decision still reaches a worker only through a claim, and a done item
// keeps its kind.
func TestSetKindRefusesAnUnclaimedDecisionToDelegatedAndADoneItem(t *testing.T) {
	_, v := queueVault(t)
	decision := add(t, v, "Example Tracker", "decision", "Ship it?")
	refusedWith(t, core.Queue(v, core.QueueArgs{Action: "set", ID: decision, Kind: "delegated", Agent: "a1"}), "only with claim")
	done := add(t, v, "Example Tracker", "next", "Old work")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: done, Resolution: "example-tracker@abc1234"}))
	refusedWith(t, core.Queue(v, core.QueueArgs{Action: "set", ID: done, Kind: "follow-up"}), "not reopened")
	if got := item(t, v, done); got.Str("kind") != "next" || got.Str("status") != "closed" {
		t.Fatal(jsonx.Compact(got))
	}
}

// A list returning blocked_by gives each blocker's status beside it, from
// whichever queue holds the blocker, so a closed blocker reads apart from an
// open one; blocked_by stays the list of ids.
func TestListGivesEachBlockersStatusWithBlockedBy(t *testing.T) {
	_, v := queueVault(t)
	open := add(t, v, "Example Tracker", "next", "Open blocker")
	shut := add(t, v, "Example Tracker", "next", "Closed blocker")
	elsewhere := add(t, v, "example-site", "next", "Blocker in another queue")
	mustOK(t, core.Queue(v, core.QueueArgs{Action: "close", ID: shut, Resolution: "example-tracker@abc1234"}))
	waiting := add(t, v, "Example Tracker", "next", "Waits", func(a *core.QueueArgs) { a.BlockedBy = []string{open, shut, elsewhere, "ex-99"} })
	want := `[{"id":"` + open + `","status":"open"},{"id":"` + shut + `","status":"closed"},{"id":"` + elsewhere + `","status":"open"},{"id":"ex-99","status":"missing"}]`
	for _, a := range []core.QueueArgs{
		{Action: "list", Project: "Example Tracker", Fields: []string{"id", "blocked_by"}},
		{Action: "list", Project: "Example Tracker", Full: true},
		{Action: "list", ID: waiting, Fields: []string{"id", "blocked_by"}},
	} {
		r := mustOK(t, core.Queue(v, a))
		var got *jsonx.Obj
		for _, o := range tk.Get(r, "items").([]*jsonx.Obj) {
			if o.Str("id") == waiting {
				got = o
			}
		}
		if got == nil || !sameSet(tk.Get(got, "blocked_by"), open, shut, elsewhere, "ex-99") || jsonx.Compact(tk.Get(got, "blocked_by_status")) != want {
			t.Fatal(jsonx.Compact(r))
		}
	}
	// The lean default carries neither.
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Project: "Example Tracker"}))
	for _, o := range tk.Get(r, "items").([]*jsonx.Obj) {
		if o.Has("blocked_by") || o.Has("blocked_by_status") {
			t.Fatal(jsonx.Compact(r))
		}
	}
}

// A list by contains that names no queue reads the queue of the caller's own
// directory, and is refused, as before, when the caller has none.
func TestListByContainsDefaultsToTheCallersProject(t *testing.T) {
	_, v := queueVault(t)
	mine := add(t, v, "Example Tracker", "next", "Fix the importer")
	add(t, v, "example-site", "next", "Fix the importer page")
	dir := filepath.Join(t.TempDir(), "example-tracker")
	tk.Write(t, filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
	r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "list", Contains: "importer", Here: dir}))
	if r.Str("project") != "Example Tracker" || !slices.Equal(ids(r), []string{mine}) {
		t.Fatal(jsonx.Compact(r))
	}
	refusedWith(t, core.Queue(v, core.QueueArgs{Action: "list", Contains: "importer"}), "name the queue")
}
