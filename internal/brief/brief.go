// Package brief is the doc-side vault state in one payload: recent commits
// and inbox backlog.
package brief

import (
	"path/filepath"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/query"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

// Vault builds the brief.
func Vault(l *vault.Loader, days, recentLimit int) *jsonx.Obj {
	idx := l.Index(false)

	changes := query.RecentChanges(l, days, recentLimit)
	commits, _ := changes.Get("commits")
	if commits == nil {
		commits = []*jsonx.Obj{}
	}
	changesErr, hasErr := changes.Get("error")

	inbox := 0
	if matches, err := filepath.Glob(filepath.Join(l.Config.VaultPath, "00 Inbox", "*.md")); err == nil {
		if fsx.IsDir(filepath.Join(l.Config.VaultPath, "00 Inbox")) {
			inbox = len(matches)
		}
	}

	commitCount := 0
	if c, ok := commits.([]*jsonx.Obj); ok {
		commitCount = len(c)
	}
	recent := jsonx.New("days", days, "count", commitCount, "commits", commits)
	if hasErr && changesErr != nil && changesErr != "" {
		recent.Set("error", changesErr)
	}
	return jsonx.New(
		"ok", true,
		"vault_doc_count", len(idx.Docs),
		"recent_changes", recent,
		"inbox", jsonx.New("count", inbox),
	)
}
