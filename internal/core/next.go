package core

import (
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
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
	return failNext("vault "+strconv.Quote(name)+" is unreadable, so no doc can be said to exist or not: "+err.Error(),
		"check that the vault path in the config ("+l.Config.VaultPath+") exists and is a directory",
		"check that this process may read it (on macOS, the app running the server needs access to the folder)",
		"retry the same call once the vault is readable; the answer is not a missing doc")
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
	return Call("write_doc", "mode", "create", "relative_path", path.Join(filepath.ToSlash(dirs[0]), filepath.Base(rel))) +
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
			return []string{Call("write_doc", "mode", "create", "relative_path", rel) +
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

// createSteps recovers a refused write_doc create of c at rel.
func (v *Vault) createSteps(rel string, c write.Changes) func(string) []string {
	docID := c.Str("doc_id")
	return func(msg string) []string {
		switch {
		case v.outsideWritable(rel):
			return []string{v.writable(rel)}
		case v.exists(rel):
			ref := rel
			if d, _, _ := resolveDoc(v.Loader.Index(false), rel); d != nil {
				ref = d.DocID
			}
			return []string{
				Call("read_doc", "doc_id", ref, "fields", []string{"outline"}) + " to see its sections",
				Call("write_doc", "mode", "replace_section", "relative_path", rel) + " with heading and body to edit one",
			}
		case strings.Contains(msg, write.DocIDNeeded):
			return []string{v.withDocID(rel, c)}
		case strings.Contains(msg, "already exists at"):
			return []string{Call("read_doc", "doc_id", docID) + " to see the doc holding that id, then pick another doc_id"}
		case strings.Contains(msg, "names no project folder"):
			return []string{Call("write_doc", "mode", "create", "relative_path", rel) + " with " + schema.ProjectsField + " naming a folder the error lists, or `backlog`"}
		}
		return []string{Call("write_doc", "mode", "create", "relative_path", rel) + " again with what the error names fixed"}
	}
}

// withDocID is the step for a create that names no doc_id: the same call
// with one made of the prefix this vault's docs of c's doc_type use and a
// slug of the title.
func (v *Vault) withDocID(rel string, c write.Changes) string {
	rest := " with the same body and fields, and anything else the error names fixed"
	prefix, _, _ := write.DocIDHint(v.Loader.Index(false), v.Profile, c.Str("doc_type"))
	slug := sections.Slugify(c.Str("title"))
	if prefix == "" || slug == "" {
		return Call("write_doc", "mode", "create", "relative_path", rel) + " with a doc_id that starts with a prefix the error lists" + rest
	}
	return Call("write_doc", "mode", "create", "relative_path", rel, "doc_id", prefix+slug) + rest
}

// sectionSteps recovers a refused section edit of d.
func (v *Vault) sectionSteps(d *vault.Doc, mode string) func(string) []string {
	return func(msg string) []string {
		switch {
		case contended(msg) && mode == "replace_text":
			return []string{Call("write_doc", "mode", mode, "doc_id", d.DocID) + " again with the same heading, old_text and new_text" + contendedWhy}
		case contended(msg):
			return []string{Call("write_doc", "mode", mode, "doc_id", d.DocID) + " again with the same heading and body" + contendedWhy}
		case v.outsideWritable(d.RelativePath):
			return []string{Call("read_doc", "doc_id", d.DocID) + " to read it; docs in read-only folders are not edited here"}
		case strings.Contains(msg, "set_frontmatter"):
			return []string{Call("set_frontmatter", "relative_path", d.RelativePath) + " with the fields the error names, then retry"}
		case strings.Contains(msg, "nothing to append"):
			return []string{Call("write_doc", "mode", mode, "doc_id", d.DocID) + " with a non-empty body"}
		}
		return []string{
			Call("read_doc", "doc_id", d.DocID, "fields", []string{"outline"}) + " to see its sections",
			Call("write_doc", "mode", mode, "doc_id", d.DocID) + " with heading set to a heading_path or section slug from it",
		}
	}
}
