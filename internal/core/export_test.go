package core

import (
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

// UnreadableFor is the unreadable failure for err, which a test cannot make
// the OS raise everywhere (the macOS privacy block is one such error).
func UnreadableFor(name string, l *vault.Loader, err error) *jsonx.Obj {
	return unreadable(name, l, err)
}

// OnMacOS sets whether the process runs on macOS until the returned func runs.
func OnMacOS(on bool) func() {
	was := onMacOS
	onMacOS = on
	return func() { onMacOS = was }
}
