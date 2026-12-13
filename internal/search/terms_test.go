package search

import (
	"regexp"
	"slices"
	"testing"
)

// The byte scanner finds exactly the runs the regexp [A-Za-z0-9]+ does.
func TestRunsMatchTheTokenRegexp(t *testing.T) {
	re := regexp.MustCompile(`[A-Za-z0-9]+`)
	for _, text := range []string{
		"", "   ", "Deploy Wiki", "rb-add-dns_rewrite v2.3", "trailing word", "x",
		"café naïve über", "## Steps\n\n1. Run `mise run check`.\n", "ÅB9 —é— 10.0.0.1",
	} {
		want := re.FindAllString(text, -1)
		if got := slices.Collect(runs(text)); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}
