package archtest

import (
	"go/ast"
	"go/token"
	"regexp"
	"testing"
)

// enumWording is how a value outside its allowed set is reported.
var enumWording = regexp.MustCompile(`not in (\[|%s|%v)|must be one of`)

// schema.NotIn words the enum failure once, from the allowed values; a
// string literal carrying that wording outside internal/schema is a second
// copy that drifts from it.
func TestEnumWordingHasOneHome(t *testing.T) {
	home := 0
	for _, s := range sources(t) {
		ast.Inspect(s.file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || !enumWording.MatchString(lit.Value) {
				return true
			}
			if in(s.rel, "internal/schema") {
				home++
			} else {
				t.Errorf("%s:%d: enum wording outside internal/schema; call schema.NotIn or Profile.FieldError", s.rel, s.line(lit))
			}
			return true
		})
	}
	if home == 0 {
		t.Error("found no enum wording in internal/schema; the guard's pattern no longer matches its home")
	}
}
