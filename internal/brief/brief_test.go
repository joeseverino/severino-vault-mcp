package brief_test

import (
	"path/filepath"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/brief"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

func TestBriefCountsInboxAndNamesNoReviewDates(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Write(t, filepath.Join(root, "00 Inbox", "idea.md"), "---\ndoc_id: inbox-20260620-000000\ncreated: 2026-06-20 00:00:00\n---\n\nthought\n")

	r := brief.Vault(tk.Loader(root), 7, 15)
	if !r.Bool("ok") || tk.Get(r, "inbox.count") != 1 || tk.Get(r, "recent_changes.count") != 0 || r.Has("docs_to_review") {
		t.Fatal(jsonx.Compact(r))
	}
}
