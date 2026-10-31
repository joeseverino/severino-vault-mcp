package core

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/gate"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

// LogActions are log_entries' actions; the first is the default.
var LogActions = []string{"list", "close", "annotate"}

// LogArgs are log_entries' arguments. List reads OpenOnly, Contains and
// Limit; close reads Match, Line and Resolution, or Items; annotate reads
// Match, Line and either Resolution, the closed entry's new resolution, or
// Reopen.
type LogArgs struct {
	Action     string
	OpenOnly   bool
	Contains   string
	Limit      int
	Match      string
	Line       int
	Resolution string
	Reopen     bool
	// Items closes several entries in one write; nil is a close of one by
	// Match and Line.
	Items []LogItem
	View
}

// LogItem is one entry of a close over several: the text it contains, the
// line a list reported it at (0 when not given), and its resolution, the
// call's when empty.
type LogItem struct {
	Match, Resolution string
	Line              int
}

// LogItemKeys are the keys a LogItem is given by, as an object.
var LogItemKeys = []string{"match", "line", "resolution"}

// LogItemsFrom reads items given as JSON objects with LogItemKeys; the error
// names the first item that is not one.
func LogItemsFrom(raw []any) ([]LogItem, error) {
	out := []LogItem{}
	for i, v := range raw {
		o, isObj := v.(*jsonx.Obj)
		if !isObj {
			return nil, fmt.Errorf("items[%d]: input should be an object with %s", i, strings.Join(LogItemKeys, ", "))
		}
		var it LogItem
		for _, k := range o.Keys() {
			val, _ := o.Get(k)
			if val == nil {
				continue
			}
			s, isStr := val.(string)
			switch k {
			case "match", "resolution":
				if !isStr {
					return nil, fmt.Errorf("items[%d].%s: input should be a valid string", i, k)
				}
				if k == "match" {
					it.Match = s
				} else {
					it.Resolution = s
				}
			case "line":
				n, err := wholeNumber(val)
				if err != nil {
					return nil, fmt.Errorf("items[%d].line: input should be a valid integer", i)
				}
				it.Line = n
			default:
				return nil, fmt.Errorf("items[%d]: an item takes only %s", i, strings.Join(LogItemKeys, ", "))
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// wholeNumber is a decoded JSON number that is a whole number.
func wholeNumber(v any) (int, error) {
	switch x := v.(type) {
	case int:
		return x, nil
	case json.Number:
		n, err := x.Int64()
		return int(n), err
	}
	return 0, fmt.Errorf("not a number")
}

// EntryFields are the fields a log entry carries: its line in the file, its
// text without the bullet, and its resolution when closed.
var EntryFields = typed("line", tInt, "text", tStr, "closed", tBool, "resolution", tOptStr)

var leanEntry = mustMask(EntryFields, "line", "text")

// maxCandidates caps the entries an ambiguous close lists.
const maxCandidates = 10

func entryObj(e sections.Entry) *jsonx.Obj {
	var resolution any
	if e.Closed {
		resolution = e.Resolution
	}
	return jsonx.New("line", e.Line, "text", e.Text, "closed", e.Closed, "resolution", resolution)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// entryHas reports whether an entry's text contains match, as written or as
// it reads inside a JSON string: a match copied from a list's JSON text, or
// from a next step, keeps the backslashes that escape its quotes.
func entryHas(text, match string) bool {
	if containsFold(text, match) {
		return true
	}
	quoted := jsonx.Compact(text)
	return containsFold(quoted[1:len(quoted)-1], match)
}

// logEdit is a close or annotate of a.Action on one log note: the entries it
// works (open for close, closed for annotate) and the calls its steps name.
type logEdit struct {
	a           LogArgs
	list        func(args ...any) string
	want, other string
}

func newLogEdit(a LogArgs, docID string) logEdit {
	x := logEdit{a: a, want: "open", other: "closed"}
	if a.Action == "annotate" {
		x.want, x.other = "closed", "open"
	}
	x.list = func(args ...any) string { return Call("log_entries", append([]any{"doc_id", docID}, args...)...) }
	return x
}

// call is the edit of one entry by match, and line when given.
func (x logEdit) call(match string, line int, resolution string) string {
	args := []any{"action", x.a.Action}
	if line > 0 {
		args = append(args, "line", line)
	}
	args = append(args, "match", match)
	if x.a.Reopen {
		return x.list(append(args, "reopen", true)...)
	}
	return x.list(append(args, "resolution", cmp.Or(resolution, "fixed: ..."))...)
}

// listed is the list that shows the entries this edit works.
func (x logEdit) listed() string {
	if x.want == "closed" {
		return x.list("open_only", false)
	}
	return x.list()
}

// check refuses a target before the note is read: match is required, and a
// line names the entry a list reported only together with text from it.
func (x logEdit) check(match string, line int, resolution string) *jsonx.Obj {
	if line < 0 {
		return failNext("line: give the line a list reported the entry at", x.listed()+" to see each entry's line")
	}
	if pystr.Strip(match) == "" {
		if line > 0 {
			return failNext("line needs match too: a piece of the text the list reported at that line, so a note that shifted refuses instead of closing another entry",
				x.listed()+" and copy part of the entry's text into match")
		}
		return failNext(fmt.Sprintf("%s needs match: text that appears in exactly one %s entry, with line to pick one of several", x.a.Action, x.want),
			x.listed()+" to see the "+x.want+" entries")
	}
	if x.a.Action == "close" {
		if r := pystr.Strip(resolution); r == "" || strings.ContainsAny(r, "\r\n") {
			return failNext("close needs resolution: one line saying how the entry was resolved", x.call(match, line, "fixed: ..."))
		}
	}
	return nil
}

// pick finds the entry a target names among es. With a line, it is the entry
// on that line, which must still contain match and be one this edit works;
// without, match must be in exactly one such entry.
func (x logEdit) pick(es []sections.Entry, match string, line int, resolution string) (sections.Entry, *jsonx.Obj) {
	wantClosed := x.want == "closed"
	var hits []sections.Entry
	otherHits := 0
	for _, e := range es {
		if !entryHas(e.Text, match) {
			continue
		}
		if e.Closed != wantClosed {
			otherHits++
			continue
		}
		hits = append(hits, e)
	}
	if line > 0 {
		i := slices.IndexFunc(es, func(e sections.Entry) bool { return e.Line == line })
		if i >= 0 && entryHas(es[i].Text, match) {
			if es[i].Closed == wantClosed {
				return es[i], nil
			}
			return sections.Entry{}, failNext(fmt.Sprintf("the entry at line %d is %s; %s works a %s entry", line, x.other, x.a.Action, x.want),
				x.list("contains", match, "open_only", false)+" to see it")
		}
		msg := fmt.Sprintf("no entry starts at line %d", line)
		if i >= 0 {
			msg = fmt.Sprintf("the entry at line %d does not contain %q", line, match)
		}
		if len(hits) == 1 {
			return sections.Entry{}, failNext(fmt.Sprintf("%s; the %s entry that does is at line %d", msg, x.want, hits[0].Line),
				x.call(match, hits[0].Line, resolution)+" if that is the entry you mean")
		}
		return sections.Entry{}, failNext(msg+"; the note may have changed since it was listed",
			x.list("contains", match, "open_only", false)+" to see the entries as they are now")
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		msg := "no " + x.want + " entry contains " + strconv.Quote(match)
		if otherHits > 0 {
			msg += fmt.Sprintf("; %d %s entries do", otherHits, x.other)
		}
		return sections.Entry{}, failNext(msg, x.list("contains", match, "open_only", false)+" to see the entries that mention it")
	}
	candidates := []*jsonx.Obj{}
	for i, e := range hits {
		if i == maxCandidates {
			break
		}
		candidates = append(candidates, jsonx.New("line", e.Line, "text", e.Text))
	}
	return sections.Entry{}, failNext(fmt.Sprintf("%d %s entries contain %q; give the line of the one you mean", len(hits), x.want, match),
		x.call(match, hits[0].Line, resolution)+" with the line of the candidate you mean").Set("candidates", candidates)
}

// apply rewrites e's line in b: close appends the resolution, annotate
// replaces it or, with Reopen, removes it. It gives the entry's new text.
func (x logEdit) apply(b *sections.Body, e sections.Entry, resolution string) string {
	line := strings.TrimRight(b.Lines[e.Index], " \t\r")
	text := e.Text
	if x.a.Action == "annotate" {
		// The resolution is everything after the first mark, as
		// sections.Entries reads it.
		before, _, _ := strings.Cut(line, sections.ResolutionMark)
		line = strings.TrimRight(before, " \t")
		before, _, _ = strings.Cut(text, sections.ResolutionMark)
		text = strings.TrimRight(before, " \t")
	}
	if !x.a.Reopen {
		line += sections.ResolutionMark + resolution
		text += sections.ResolutionMark + resolution
	}
	b.Lines[e.Index] = line
	return text
}

// LogEntries lists a log note's entries, closes one or several with their
// resolutions, or rewrites or removes a closed one's resolution.
func LogEntries(v *Vault, docID string, a LogArgs) *jsonx.Obj {
	if f := v.Unreadable(); f != nil {
		return f
	}
	x := newLogEdit(a, docID)
	m, err := a.selection(EntryFields, leanEntry)
	if err != nil {
		return failNext(err.Error(), withoutFields("log_entries", "doc_id", docID))
	}
	var targets []LogItem
	var refused []*jsonx.Obj
	switch a.Action {
	case "list":
		if a.Limit < 0 {
			return failNext("limit: give a positive number, or 0 for no limit", x.list("limit", 50))
		}
	case "close", "annotate":
		if f := x.checkCall(); f != nil {
			return f
		}
		if a.Items == nil {
			targets = []LogItem{{Match: a.Match, Line: a.Line, Resolution: a.Resolution}}
			break
		}
		// Each item is checked alone, so one refused leaves the rest to close.
		for i, it := range a.Items {
			it.Resolution = cmp.Or(it.Resolution, a.Resolution)
			targets = append(targets, it)
			f := x.check(it.Match, it.Line, it.Resolution)
			if f != nil {
				f.Set("error", fmt.Sprintf("items[%d]: %s", i, f.Str("error")))
			}
			refused = append(refused, f)
		}
	default:
		return failNext(fmt.Sprintf("unknown action %q; one of %s", a.Action, strings.Join(LogActions, ", ")), x.list())
	}
	d, _, why := resolveDoc(v.Loader.Index(false), docID)
	if d == nil {
		return failNext(why.msg, why.steps(docID, func(id string) string { return Call("log_entries", "doc_id", id, "action", a.Action) })...)
	}
	if d.Sensitivity == gate.Restricted {
		return failNext(d.DocID+" is restricted; log_entries does not read or write restricted notes",
			Call("read_doc", "doc_id", d.DocID, "include_restricted", true)+" from the main session, only if the user needs it")
	}
	head, body, found, ferr := v.splitLog(d)
	if ferr != nil {
		return ferr
	}
	if !found {
		return failNext(d.DocID+" has no frontmatter block", Call("read_doc", "doc_id", d.DocID))
	}
	if a.Action != "list" {
		return editEntries(v, d, newLogEdit(a, d.DocID), head, targets, refused)
	}
	matched := []*jsonx.Obj{}
	for _, e := range sections.Entries(body, head+1) {
		if (a.OpenOnly && e.Closed) || (a.Contains != "" && !containsFold(e.Text, a.Contains)) {
			continue
		}
		matched = append(matched, entryObj(e))
	}
	count := len(matched)
	if a.Limit > 0 && count > a.Limit {
		matched = matched[:a.Limit]
	}
	out := jsonx.New("ok", true, "vault", v.Name, "doc_id", d.DocID, "count", count, "entries", matched)
	if m != nil {
		cutEach(out, "entries", m)
	}
	if count == 0 && a.Contains != "" {
		steer(out, x.list()+" without contains to see every open entry")
	}
	return out
}

// checkCall refuses a close or annotate whose arguments don't fit together,
// before the note is read; items are checked one by one after it.
func (x logEdit) checkCall() *jsonx.Obj {
	a := x.a
	example := []*jsonx.Obj{jsonx.New("line", 17, "match", "lesson one", "resolution", "fixed: abc1234"),
		jsonx.New("line", 18, "match", "lesson two", "resolution", "fixed: def5678")}
	if a.Items != nil {
		switch {
		case a.Action != "close":
			return failNext("items closes several entries; annotate edits one by match and line", x.call(a.Match, a.Line, a.Resolution))
		case a.Match != "" || a.Line != 0 || a.Reopen:
			return failNext("items names each entry itself; give no match, line or reopen with it", x.list("action", "close", "items", example))
		case len(a.Items) == 0:
			return failNext("items: give at least one entry to close", x.list("action", "close", "items", example))
		}
		return nil
	}
	if a.Action == "close" && a.Reopen {
		return failNext("reopen only applies to annotate", x.list("action", "annotate", "match", a.Match, "reopen", true))
	}
	if a.Action == "close" {
		return x.check(a.Match, a.Line, a.Resolution)
	}
	if f := x.check(a.Match, a.Line, ""); f != nil {
		return f
	}
	r := pystr.Strip(a.Resolution)
	switch {
	case a.Reopen && r != "":
		x.a.Reopen = false
		rewrite := x.call(a.Match, a.Line, r)
		x.a.Reopen = true
		return failNext("annotate takes resolution or reopen, not both",
			rewrite+" to rewrite the resolution", x.call(a.Match, a.Line, "")+" to reopen the entry")
	case !a.Reopen && (r == "" || strings.ContainsAny(r, "\r\n")):
		reopen := x
		reopen.a.Reopen = true
		return failNext("annotate needs resolution, one line that replaces the entry's resolution, or reopen=true to remove it",
			x.call(a.Match, a.Line, "fixed: ..."), reopen.call(a.Match, a.Line, ""))
	}
	return nil
}

// splitLog reads d from disk and splits it as the write path does: the
// number of lines before the body, where entries are numbered from, and the
// body. found is false when the file has no frontmatter block.
func (v *Vault) splitLog(d *vault.Doc) (head int, body string, found bool, failure *jsonx.Obj) {
	root, err := fsx.OpenVault(v.Config.VaultPath)
	if err != nil {
		return 0, "", false, jsonx.Fail("read failed: " + err.Error())
	}
	defer root.Close()
	note, err := root.ReadNote(d.RelativePath)
	if err != nil {
		return 0, "", false, jsonx.Fail("read failed: " + err.Error())
	}
	cut := note.Offset
	return strings.Count(note.Text[:cut], "\n"), note.Text[cut:], cut > 0, nil
}

// editEntries edits the entries targets name in one validated atomic write,
// the one section edits use. refused holds each target's refusal from
// before the note was read, nil for one still to find. A close of one
// answers with that entry; a close of items answers with one result per
// item, so a refused one leaves the others closed.
func editEntries(v *Vault, d *vault.Doc, x logEdit, head int, targets []LogItem, refused []*jsonx.Obj) *jsonx.Obj {
	if v.Profile == nil {
		return failNext("vault "+strconv.Quote(v.Name)+" has no schema profile", noProfile)
	}
	results := make([]*jsonx.Obj, len(targets))
	ran, changed := false, false
	// EditBody may run the edit more than once; each run starts over.
	out := write.EditBody(v.Loader, d.RelativePath, v.Profile, func(body, _ string) (string, *jsonx.Obj) {
		ran, changed = false, false
		clear(results)
		copy(results, refused)
		es := sections.Entries(body, head+1)
		b := sections.NewBody(body)
		taken := map[int]int{}
		for i, t := range targets {
			if results[i] != nil {
				continue
			}
			resolution := pystr.Strip(t.Resolution)
			e, f := x.pick(es, t.Match, t.Line, resolution)
			if f == nil {
				if j, dup := taken[e.Index]; dup {
					f = failNext(fmt.Sprintf("items[%d]: items[%d] already closes the entry at line %d", i, j, e.Line), x.listed()+" to see the entries")
				}
			} else if x.a.Items != nil {
				f.Set("error", fmt.Sprintf("items[%d]: %s", i, f.Str("error")))
			}
			if f != nil {
				results[i] = f
				continue
			}
			taken[e.Index] = i
			results[i] = jsonx.New("ok", true, "line", e.Line, "text", x.apply(b, e, resolution))
			changed = true
		}
		ran = true
		if !changed {
			if x.a.Items == nil {
				return "", results[0]
			}
			return "", jsonx.Fail("nothing to write")
		}
		return b.String(), nil
	}, "action", x.a.Action)
	if x.a.Items == nil {
		if !out.Failed() {
			return out.Set("line", results[0].Int("line")).Set("text", results[0].Str("text"))
		}
		return guideEdit(v, d, x, out)
	}
	if out.Failed() && (!ran || changed) {
		return guideEdit(v, d, x, out)
	}
	var names []string
	for i, r := range results {
		if r.Failed() {
			r.Set("match", targets[i].Match)
			if targets[i].Line > 0 {
				r.Set("line", targets[i].Line)
			}
			names = append(names, fmt.Sprintf("items[%d]", i))
		}
	}
	if len(names) == 0 {
		return out.Set("count", len(results)).Set("results", results)
	}
	msg := fmt.Sprintf("%d of %d entries were not closed: %s; the others were", len(names), len(results), pystr.Quoted(names))
	if !changed {
		msg = fmt.Sprintf("none of the %d entries were closed", len(results))
	}
	return failNext(msg, "each refused result's error and next_steps say how to close it; retry those alone").
		Set("count", len(results)).Set("results", results)
}

// guideEdit gives a failed write its next steps.
func guideEdit(v *Vault, d *vault.Doc, x logEdit, out *jsonx.Obj) *jsonx.Obj {
	return guide(out, func(msg string) []string {
		if v.outsideWritable(d.RelativePath) {
			return []string{x.list() + " to read it; notes in read-only folders are not edited here"}
		}
		if strings.Contains(msg, "set_frontmatter") {
			return []string{Call("set_frontmatter", "relative_path", d.RelativePath) + " with the fields the error names, then retry"}
		}
		return []string{x.list() + " to see the entries as they are now, then retry"}
	})
}
