package mcpserver

import (
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// list takes id as a comma list and reads the named items without a queue
// named, closed ones too, and counts what matched.
func TestQueueListTakesIDs(t *testing.T) {
	reg, _ := labsOnly(t)
	s := connect(t, reg)
	var ids []string
	for _, text := range []string{"First", "Second"} {
		r, isErr := call(t, s, "queue", map[string]any{"action": "add", "project": "backlog", "kind": "next", "text": text})
		if isErr {
			t.Fatal(jsonx.Compact(r))
		}
		ids = append(ids, r.Str("id"))
	}
	if r, isErr := call(t, s, "queue", map[string]any{"action": "close", "id": ids[0], "resolution": "stale"}); isErr {
		t.Fatal(jsonx.Compact(r))
	}
	r, isErr := call(t, s, "queue", map[string]any{"action": "list", "id": ids[1] + "," + ids[0] + ",backlog-99", "fields": []any{"id", "status"}})
	if isErr || jsonx.Compact(tk.Get(r, "items")) != `[{"id":"`+ids[1]+`","status":"open"},{"id":"`+ids[0]+`","status":"closed"}]` ||
		jsonx.Compact(tk.Get(r, "missing")) != `["backlog-99"]` ||
		jsonx.Compact(tk.Get(r, "counts")) != `{"kind":{"next":2},"status":{"open":1,"closed":1}}` {
		t.Fatal(jsonx.Compact(r))
	}
}
