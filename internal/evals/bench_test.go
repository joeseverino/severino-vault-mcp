package evals

import (
	"os"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/query"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

// BenchmarkFind is one relevance find over a built index: the fixture vault,
// or with SVMC_EVAL_VAULT a real one, read-only.
func BenchmarkFind(b *testing.B) {
	_, root := fixture(b)
	cfg, q := FixtureConfig(root), "restore backup volume"
	if real := os.Getenv("SVMC_EVAL_VAULT"); real != "" {
		cfg, q = RealConfig(real), "sandbox profile"
	}
	l := vault.NewLoader(cfg)
	l.Index(false)
	b.ReportAllocs()
	for b.Loop() {
		query.FindSections(l, q, 10, nil)
	}
}
