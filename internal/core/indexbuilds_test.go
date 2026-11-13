package core_test

import (
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// A write builds the index once, to check the doc against the vault, and
// leaves it to the next read to build one that holds the write.
func TestAWriteBuildsTheIndexOnce(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	mustOK(t, core.WriteDoc(v, rotateArgs()))
	if n := v.Loader.Builds(); n != 1 {
		t.Fatalf("create built the index %d times", n)
	}
	if v.Loader.Index(false).ByDocID["rb-rotate-example-token"] == nil {
		t.Fatal("the next read's index lacks the created doc")
	}
	before := v.Loader.Builds()
	mustOK(t, core.WriteDoc(v, core.WriteDocArgs{Action: "append_section", DocID: "rb-rotate-example-token", Heading: new("Steps"), Body: "2. Check `y`.\n"}))
	if n := v.Loader.Builds() - before; n != 1 {
		t.Fatalf("append_section built the index %d times", n)
	}
}
