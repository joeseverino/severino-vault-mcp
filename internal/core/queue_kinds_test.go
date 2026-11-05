package core_test

import (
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
