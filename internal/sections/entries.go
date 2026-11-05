package sections

import (
	"strings"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
)

// A log note is append-only: each top-level bullet in its body is one entry,
// and an entry is closed once its line carries the resolution mark followed
// by text. The last mark on the line is the one that counts: an entry's own
// text may quote the mark, and a resolution is appended after it.

// ResolutionMark separates an entry from its resolution.
const ResolutionMark = " → "

// SplitResolution cuts text at its last ResolutionMark into the entry and
// the resolution after it, both untrimmed; found is false without a mark.
func SplitResolution(text string) (entry, resolution string, found bool) {
	i := strings.LastIndex(text, ResolutionMark)
	if i < 0 {
		return text, "", false
	}
	return text[:i], text[i+len(ResolutionMark):], true
}

// Resolve is text closed with resolution. The resolution's own marks are
// written as " -> ", so SplitResolution reads back exactly the resolution
// given; a mark at its edges counts, since the line around it supplies the
// space.
func Resolve(text, resolution string) string {
	r := " " + resolution + " "
	for strings.Contains(r, ResolutionMark) {
		r = strings.ReplaceAll(r, ResolutionMark, " -> ")
	}
	return text + ResolutionMark + r[1:len(r)-1]
}

// Entry is one log entry: its index in the body's lines, its 1-based line in
// the file, its text without the bullet, and its resolution when closed.
type Entry struct {
	Index      int
	Line       int
	Text       string
	Resolution string
	Closed     bool
}

// Entries reads a log body whose first line is line first of the file.
func Entries(body string, first int) []Entry {
	var out []Entry
	for i, raw := range Lines(body) {
		rest, ok := strings.CutPrefix(raw, "- ")
		if !ok {
			rest, ok = strings.CutPrefix(raw, "* ")
		}
		if !ok {
			continue
		}
		text := strings.TrimRight(rest, " \t\r")
		e := Entry{Index: i, Line: first + i, Text: text}
		if _, after, found := SplitResolution(text); found && pystr.Strip(after) != "" {
			e.Closed, e.Resolution = true, pystr.Strip(after)
		}
		out = append(out, e)
	}
	return out
}
