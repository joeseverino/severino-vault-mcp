package archtest

import (
	"go/ast"
	"testing"
)

// sections.SplitResolution reads a log entry's resolution and
// sections.Resolve writes one; both keep the rule that the last
// ResolutionMark on a line is the one that counts. Any other use of the mark
// cuts or appends by a rule of its own.
func TestOneResolutionMark(t *testing.T) {
	const pkg = "github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
	for _, s := range sources(t) {
		name := s.importName(pkg)
		if in(s.rel, "internal/sections") || name == "" {
			continue
		}
		ast.Inspect(s.file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ResolutionMark" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == name {
					t.Errorf("%s:%d: reads or writes a resolution by the mark; call sections.SplitResolution or sections.Resolve", s.rel, s.line(n))
				}
			}
			return true
		})
	}
}
