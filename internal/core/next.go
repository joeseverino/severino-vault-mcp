package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/queue"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

// A failure, and a find that comes back empty, carries next_steps: the calls
// that recover from it, so an agent's next move is never a guess. Each step
// starts with a call to one of the server's tools.

// Call renders a tool call: tool(name=value, ...), each value as JSON.
func Call(tool string, args ...any) string {
	parts := make([]string, 0, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		parts = append(parts, args[i].(string)+"="+jsonx.Compact(args[i+1]))
	}
	return tool + "(" + strings.Join(parts, ", ") + ")"
}

// Unreadable is the failure for a vault this process cannot read, or nil. An
// index built over an unreadable vault is empty, which would read as "no such
// doc"; every tool that loads the index returns this instead.
func Unreadable(name string, l *vault.Loader) *jsonx.Obj { return unreadable(name, l, l.Err()) }

func unreadable(name string, l *vault.Loader, err error) *jsonx.Obj {
	if err == nil {
		return nil
	}
	msg := "vault " + strconv.Quote(name) + " is unreadable, so no doc can be said to exist or not: " + err.Error()
	if privacyBlocked(err) {
		folder := l.Config.VaultPath
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			folder = pe.Path
		}
		return failNext(msg, "grant "+launchingApp()+" access to "+folder+
			" in System Settings > Privacy & Security (Files and Folders, or Full Disk Access), then reopen that app and retry the same call;"+
			" the answer is not a missing doc")
	}
	return failNext(msg,
		"check that the vault path in the config ("+l.Config.VaultPath+") exists and is a directory",
		"check that this process may read it (on macOS, the app running the server needs access to the folder)",
		"retry the same call once the vault is readable; the answer is not a missing doc")
}

// onMacOS is whether "operation not permitted" on a read is the macOS
// privacy block (TCC), which file modes and ownership cannot cause: those
// fail with "permission denied".
var onMacOS = runtime.GOOS == "darwin"

// privacyBlocked reports whether err is the macOS privacy block, whose one
// fix is a grant to the app the process runs under.
func privacyBlocked(err error) bool { return onMacOS && errors.Is(err, syscall.EPERM) }

// launchingApp names the app macOS holds responsible for this process: the
// bundle id Launch Services sets in the environment of an app it opens,
// which every process that app starts inherits.
func launchingApp() string {
	if id := pystr.Strip(os.Getenv("__CFBundleIdentifier")); id != "" {
		return "the app with bundle id " + id + ", which this server runs under,"
	}
	return "the app this server runs under (the terminal, editor or desktop app that started it)"
}

// Unreadable is the package-level Unreadable for v.
func (v *Vault) Unreadable() *jsonx.Obj { return Unreadable(v.Name, v.Loader) }

// unlisted is Unreadable for a tool that may never need the index: the same
// failure, from the check an index build makes first, without the build.
func (v *Vault) unlisted() *jsonx.Obj { return unreadable(v.Name, v.Loader, v.Loader.Readable()) }

// steer sets o's next_steps.
func steer(o *jsonx.Obj, steps ...string) *jsonx.Obj {
	if len(steps) > 0 {
		o.Set("next_steps", steps)
	}
	return o
}

// contended reports a write refused because another process held the note's
// lock, or kept changing the note, through the rewrite; the same call again
// is the recovery.
func contended(msg string) bool {
	return strings.Contains(msg, fsx.ErrChanged.Error()) || strings.Contains(msg, fsx.ErrLocked.Error())
}

const contendedWhy = "; another process was writing the note"

// failNext is a failure with the calls that recover from it.
func failNext(msg string, steps ...string) *jsonx.Obj { return steer(jsonx.Fail(msg), steps...) }

// guide gives a failure from the write or task layer its next steps; steps
// runs only for a failure, since it may look at the vault on disk.
func guide(o *jsonx.Obj, steps func(msg string) []string) *jsonx.Obj {
	if !o.Failed() || o.Has("next_steps") {
		return o
	}
	return steer(o, steps(o.Str("error"))...)
}

// withoutFields is the step for a refused field mask: the error names the
// valid fields, and leaving fields out gives the default.
func withoutFields(tool string, args ...any) string {
	return Call(tool, args...) + " without fields for the default, or with names the error lists"
}

// writable is the step for a path the vault won't take a doc at: the same
// file name in the first indexed folder, naming them all.
func (v *Vault) writable(rel string) string {
	dirs := v.Config.IndexedDirs
	if len(dirs) == 0 {
		return Call("find", "query", strings.TrimSuffix(filepath.Base(rel), ".md")) + " to find where docs like this live"
	}
	return Call("write_doc", "action", "create", "relative_path", path.Join(filepath.ToSlash(dirs[0]), filepath.Base(rel))) +
		" in one of the indexed folders: " + strings.Join(dirs, ", ")
}

// outsideWritable reports whether rel is somewhere a doc can't be written:
// a read-only folder, or not a markdown file under the indexed folders.
func (v *Vault) outsideWritable(rel string) bool {
	clean := filepath.Clean(strings.TrimLeft(rel, "/"))
	return v.Config.ReadOnlyDir(clean) != "" || !vault.IsDocPath(clean, v.Config.IndexedDirs)
}

// exists reports whether rel is a file in the vault.
func (v *Vault) exists(rel string) bool {
	root, err := fsx.OpenVault(v.Config.VaultPath)
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Stat(strings.TrimLeft(rel, "/"))
	return err == nil
}

// emptyFind is the way out of a search with no hits.
func (v *Vault) emptyFind(q string, a FindArgs) []string {
	steps := v.filterSteps(q, a)
	if a.System != "" || a.Project != "" || a.DocType != "" {
		steps = append(steps, Call("find", "query", q)+" without system, project or doc_type")
	}
	if a.By == "relevance" {
		steps = append(steps, Call("find", "query", q, "by", "text")+" to search doc bodies")
	}
	if words := strings.Fields(q); len(words) > 1 {
		steps = append(steps, Call("find", "query", words[0])+" with fewer, broader words")
	} else {
		steps = append(steps, "find(query=...) with a synonym or a broader word")
	}
	if d, _, _ := resolveDoc(v.Loader.Index(false), QuickIndexDocID); d != nil {
		steps = append(steps, Call("read_doc", "doc_id", QuickIndexDocID)+" to browse the vault's quick index")
	}
	return steps
}

// itemLookup leads out's next_steps with reading the queue item q names,
// when q is shaped like an item id and names no doc: an item is a line in a
// queue note, which find leaves out unless doc_type asks for it, and the
// queue tool reads it whole by its id.
func itemLookup(out *jsonx.Obj, q string) {
	id := pystr.Strip(q)
	if _, _, ok := queue.SplitID(id); !ok || out.Has("exact_match") {
		return
	}
	steps, _ := out.Get("next_steps")
	prior, _ := steps.([]string)
	out.Set("next_steps", append([]string{Call("queue", "action", "list", "id", id) + " to read the queue item the query names"}, prior...))
}

// unlockSteps is the way to a withheld restricted body for each unlock result.
func unlockSteps(docID, result string) []string {
	retry := Call("read_doc", "doc_id", docID, "include_restricted", true)
	switch result {
	case "not_requested":
		return []string{retry + " from the main session, only if the user needs this body"}
	case "unconfigured":
		return []string{retry + " after the user sets restricted.unlock_ref"}
	case "service-account-refused":
		return []string{retry + " after the user restarts the server without the service account token"}
	}
	return []string{retry + " after the user unlocks 1Password and approves the Touch ID prompt"}
}

// scopeRefusal is schema.Field.ScopeError's wording; its group is the scope.
var scopeRefusal = regexp.MustCompile(`only applies to docs at '([^']+)'`)

// setSteps recovers a refused set_frontmatter.
func (v *Vault) setSteps(rel, docID string) func(string) []string {
	return func(msg string) []string {
		switch {
		case contended(msg):
			return []string{Call("set_frontmatter", "relative_path", rel) + " again with the same fields" + contendedWhy}
		case v.outsideWritable(rel):
			return []string{v.writable(rel)}
		case !v.exists(rel):
			return []string{Call("write_doc", "action", "create", "relative_path", rel) +
				" with body, doc_id, title, doc_type and system to create the doc"}
		case strings.HasPrefix(msg, "doc_id ") && strings.Contains(msg, "already exists at"):
			return []string{Call("read_doc", "doc_id", docID) + " to see the doc holding that id, then pick another doc_id"}
		case strings.Contains(msg, "already exists at"):
			return []string{Call("set_frontmatter", "relative_path", rel) + " with another value, or remove it from the doc the error names first"}
		case strings.Contains(msg, schema.ProjectsField+" ") && strings.Contains(msg, "names no project folder"):
			return []string{Call("set_frontmatter", "relative_path", rel) + " with " + schema.ProjectsField + " naming a folder the error lists, or `backlog`"}
		case strings.Contains(msg, "immutable"):
			return []string{Call("set_frontmatter", "relative_path", rel) + " without that field"}
		case scopeRefusal.MatchString(msg):
			return []string{Call("set_frontmatter", "relative_path", scopeRefusal.FindStringSubmatch(msg)[1]) + " naming the doc that path pattern matches"}
		}
		return []string{Call("set_frontmatter", "relative_path", rel) + " again with the fields the error names corrected"}
	}
}

// createSteps recovers a refused create of c at rel.
func (v *Vault) createSteps(rel string, c write.Changes) func(string) []string {
	a := WriteDocArgs{Action: "create", RelativePath: rel, DocID: c.Str("doc_id"), New: c}
	return func(msg string) []string { return v.createFix(a, msg) }
}

// createFix recovers a refused create of a, which msg names every problem
// with. A file already at the path is read and edited. Otherwise it is the
// one call that fixes them all: the same call with each value msg refuses
// and each field a create needs set to "...", a doc_id made of the prefix
// this vault's docs of the doc_type use and a slug of the title, a path in
// the folder those docs live in, and what a create takes no part of left out.
func (v *Vault) createFix(a WriteDocArgs, msg string) []string {
	c := a.New.Set("doc_id", a.DocID)
	switch {
	case contended(msg):
		return []string{Call("write_doc", "action", "create", "relative_path", a.RelativePath) + " again with the same body and fields" + contendedWhy}
	case a.RelativePath != "" && !v.outsideWritable(a.RelativePath) && v.exists(a.RelativePath):
		ref := a.RelativePath
		if d, _, _ := resolveDoc(v.Loader.Index(false), ref); d != nil {
			ref = d.DocID
		}
		return []string{
			Call("read_doc", "doc_id", ref, "fields", []string{"outline"}) + " to see its sections",
			Call("write_doc", "action", "replace_section", "relative_path", a.RelativePath) + " with heading and body to edit one",
		}
	}
	p, task := v.Profile, c.Str("doc_type") == "task"
	refused := func(name string, value any) bool {
		if len(p.Problems(name, value, task)) > 0 {
			return true
		}
		for _, s := range vault.CoerceList(value) {
			if q := strconv.Quote(s); strings.Contains(msg, name+" "+q) || strings.Contains(msg, name+" entry "+q) {
				return true
			}
		}
		return false
	}
	args := []any{"action", "create", "relative_path", v.createPath(a.RelativePath, c, msg)}
	id := a.DocID
	if id == "" || refused("doc_id", id) {
		if id = v.suggestID(c); id == a.DocID {
			id = "..."
		}
	}
	args = append(args, "doc_id", id)
	needs := []string{"title", "doc_type", "system"}
	seen := map[string]bool{"doc_id": true}
	var dropped []string
	for _, name := range append(slices.Clone(needs), c.Names()...) {
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, declared := p.Field(name); !declared {
			dropped = append(dropped, name)
			continue
		}
		value, given := c.Created(name)
		if !given && !slices.Contains(needs, name) {
			continue
		}
		if !given || refused(name, value) {
			value = "..."
		}
		args = append(args, name, value)
	}
	tail := " with the same body"
	switch {
	case a.NoBody:
		args = append(args, "body", "...")
		tail = ""
	case strings.HasPrefix(pystr.LStrip(a.Body), "---"):
		tail = " with the body's `---` block left out"
	}
	if a.Heading != nil {
		dropped = append(dropped, "heading")
	}
	if a.OldText != "" || a.NewText != nil {
		dropped = append(dropped, "old_text", "new_text")
	}
	if len(dropped) > 0 {
		tail += ", without " + pystr.Quoted(dropped)
	}
	if slices.ContainsFunc(args, func(x any) bool { s, _ := x.(string); return strings.Contains(s, "...") }) {
		tail += `; each "..." set as the error says`
	}
	steps := []string{Call("write_doc", args...) + tail}
	if id := a.DocID; id != "" && strings.Contains(msg, "doc_id "+strconv.Quote(id)+" already exists at") {
		steps = append(steps, Call("read_doc", "doc_id", id)+" to see the doc holding that id")
	}
	return steps
}

// createPath is where a create of c goes: rel, unless msg refuses the place,
// else the file name in the folder most of this vault's docs of c's
// doc_type live in, or the first indexed folder.
func (v *Vault) createPath(rel string, c write.Changes, msg string) string {
	placed := strings.Contains(msg, "doc lives in a") || strings.Contains(msg, "folder holds only")
	if rel != "" && !v.outsideWritable(rel) && !placed {
		return rel
	}
	name := path.Base(filepath.ToSlash(rel))
	if rel == "" || !strings.HasSuffix(name, ".md") {
		name = "..."
		if t := pystr.Strip(c.Str("title")); t != "" {
			name = strings.ReplaceAll(t, "/", "-") + ".md"
		}
	}
	dir := "..."
	if len(v.Config.IndexedDirs) > 0 {
		dir = filepath.ToSlash(v.Config.IndexedDirs[0])
	}
	counts := map[string]int{}
	best := 0
	for _, d := range v.Loader.Index(false).Docs {
		if d.DocType != c.Str("doc_type") || c.Str("doc_type") == "" {
			continue
		}
		folder := path.Dir(filepath.ToSlash(d.RelativePath))
		if counts[folder]++; counts[folder] > best {
			dir, best = folder, counts[folder]
		}
	}
	return path.Join(dir, name)
}

// suggestID is a doc_id for c: the prefix this vault's docs of its doc_type
// use and a slug of its title, or "..." when either is unknown.
func (v *Vault) suggestID(c write.Changes) string {
	prefix, _, _ := write.DocIDHint(v.Loader.Index(false), v.Profile, c.Str("doc_type"))
	slug := sections.Slugify(c.Str("title"))
	if prefix == "" || slug == "" {
		return "..."
	}
	return prefix + slug
}

// sectionSteps recovers a refused section edit of d.
func (v *Vault) sectionSteps(d *vault.Doc, mode string) func(string) []string {
	return func(msg string) []string {
		switch {
		case contended(msg) && mode == "replace_text":
			return []string{Call("write_doc", "action", mode, "doc_id", d.DocID) + " again with the same heading, old_text and new_text" + contendedWhy}
		case contended(msg):
			return []string{Call("write_doc", "action", mode, "doc_id", d.DocID) + " again with the same heading and body" + contendedWhy}
		case v.outsideWritable(d.RelativePath):
			return []string{Call("read_doc", "doc_id", d.DocID) + " to read it; docs in read-only folders are not edited here"}
		case strings.Contains(msg, "set_frontmatter"):
			return []string{Call("set_frontmatter", "relative_path", d.RelativePath) + " with the fields the error names, then retry"}
		case strings.Contains(msg, "nothing to append"):
			return []string{Call("write_doc", "action", mode, "doc_id", d.DocID) + " with a non-empty body"}
		}
		return []string{
			Call("read_doc", "doc_id", d.DocID, "fields", []string{"outline"}) + " to see its sections",
			Call("write_doc", "action", mode, "doc_id", d.DocID) + " with heading set to a heading_path or section slug from it",
		}
	}
}

// logStep is the step a bounded read of a log note leads with: log_entries
// lists its open entries, which the outline cannot show. A log note is one
// whose top-level bullets mostly open with an ISO 8601 date, as an
// appender writes each entry; a queue note's items and a plan's lists are
// bullets too, and the date is what tells them apart. ok is false for any
// other doc.
func logStep(d *vault.Doc) (step string, ok bool) {
	es := sections.Entries(d.Body, 1)
	dated, open := 0, 0
	for _, e := range es {
		if datedEntry(e.Text) {
			dated++
		}
		if !e.Closed {
			open++
		}
	}
	if len(es) == 0 || dated*2 <= len(es) {
		return "", false
	}
	return Call("log_entries", "doc_id", d.DocID) +
		fmt.Sprintf(" for its %d open entries: this note is a dated log of %d entries, one top-level bullet each, which log_entries lists and closes", open, len(es)), true
}

// datedEntry reports whether an entry's text opens with an ISO 8601 date.
func datedEntry(text string) bool {
	if len(text) < 10 || !schema.IsISODate(text[:10]) {
		return false
	}
	return len(text) == 10 || text[10] < '0' || text[10] > '9'
}
