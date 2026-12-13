package archtest

import (
	"go/ast"
	"slices"
	"testing"
)

// itemShared are the queue.Item fields that hold a map or a slice: a line is
// parsed once per call (core.lineParses), so every item read from it shares
// them, and a change builds new ones (as applyLinks and rewriteDeps do).
var itemShared = []string{"Links", "BlockedBy", "Repos", "Extra"}

// inPlace are the calls that change their first argument's map or slice.
var inPlace = map[string][]string{
	"":       {"append", "clear", "copy", "delete"},
	"slices": {"Compact", "CompactFunc", "Delete", "DeleteFunc", "Insert", "Replace", "Reverse", "Sort", "SortFunc", "SortStableFunc"},
	"maps":   {"Copy", "DeleteFunc"},
}

// No code in internal/core changes a queue item's map or slice in place: an
// index assignment into one, or a call that changes its first argument,
// would change every item that line's parse handed out.
func TestParsedItemsAreNeverChangedInPlace(t *testing.T) {
	shared := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		return ok && slices.Contains(itemShared, sel.Sel.Name)
	}
	for _, s := range sources(t) {
		if !in(s.rel, "internal/core") {
			continue
		}
		ast.Inspect(s.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if ix, ok := lhs.(*ast.IndexExpr); ok && shared(ix.X) {
						t.Errorf("%s:%d: writes into a queue item's %s in place; build a new one", s.rel, s.line(n), ix.X.(*ast.SelectorExpr).Sel.Name)
					}
				}
			case *ast.CallExpr:
				if len(n.Args) == 0 || !shared(n.Args[0]) {
					return true
				}
				pkg, name := "", ""
				switch fn := n.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					if id, ok := fn.X.(*ast.Ident); ok {
						pkg, name = id.Name, fn.Sel.Name
					}
				}
				if slices.Contains(inPlace[pkg], name) && (pkg == "" || s.importName(pkg) == pkg) {
					t.Errorf("%s:%d: %s changes a queue item's %s in place; build a new one", s.rel, s.line(n), name, n.Args[0].(*ast.SelectorExpr).Sel.Name)
				}
			}
			return true
		})
	}
}
