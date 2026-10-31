// Package write holds the schema-aware frontmatter mutations. Every writer
// resolves through fsx.IndexedPath, renders through frontmatter.Serialize,
// writes atomically, and reports failures as {"ok": false, "error": ...}.
package write

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

const nextStep = "run any downstream vault metadata sync if your workflow uses one"

func writeFailed(err error) *jsonx.Obj { return jsonx.Fail("write failed: " + err.Error()) }

// readOnly refuses a write into a read-only folder, or returns nil.
func readOnly(l *vault.Loader, relativePath string) *jsonx.Obj {
	dir := l.Config.ReadOnlyDir(strings.TrimLeft(relativePath, "/"))
	if dir == "" {
		return nil
	}
	return jsonx.Fail(fmt.Sprintf("%s is in %q, and %s are read-only: find and read_doc serve them, "+
		"but their notes keep their own frontmatter (inbox captures, site content), so set_frontmatter and write_doc leave them alone",
		relativePath, dir, pystr.Quoted(l.Config.ReadOnlyDirs)))
}

// indexedPath is fsx.IndexedPath behind the read-only refusal, over the
// indexed dirs and the archive: rel is the note's vault-relative path, and
// archive the archive dir when the note is in it, "" otherwise. A write to
// an archived note holds it to schema.Profile.CheckArchived.
func indexedPath(l *vault.Loader, relativePath string) (v *fsx.Vault, full, rel, archive string, refused *jsonx.Obj) {
	if refused := readOnly(l, relativePath); refused != nil {
		return nil, "", "", "", refused
	}
	cfg := l.Config
	if cfg.ArchiveDir != "" {
		cfg.IndexedDirs = append(slices.Clone(cfg.IndexedDirs), cfg.ArchiveDir)
	}
	v, full, refused = fsx.IndexedPath(cfg, relativePath)
	if refused != nil {
		if strings.Contains(refused.Str("error"), "outside the indexed dirs") {
			refused = jsonx.Fail(fmt.Sprintf("path is outside the indexed dirs: %s", pystr.Quoted(l.Config.IndexedDirs)))
		}
		return nil, "", "", "", refused
	}
	rel, _ = filepath.Rel(fsx.Resolve(l.Config.VaultPath), full)
	if l.Config.Archived(rel) {
		archive = l.Config.ArchiveDir
	}
	return v, full, rel, archive, nil
}

// createNeeds are the fields a new block has no default for; a note in the
// archive needs schema.ArchiveRequiredFields instead.
var createNeeds = []string{"doc_id", "title", "doc_type", "system"}

// absentForCreate lists the fields a create needs that c leaves empty;
// archive is the archive dir when the note is in it.
func absentForCreate(c Changes, archive string) []string {
	needs := createNeeds
	if archive != "" {
		needs = schema.ArchiveRequiredFields
	}
	var absent []string
	for _, name := range needs {
		if pystr.Strip(c.Str(name)) == "" {
			absent = append(absent, name)
		}
	}
	return absent
}

// DocIDHint is the doc_id prefix, of p's, that most of idx's live docs of
// docType carry: the prefix, how many carry it, and how many docs of the type
// there are. prefix is "" when no doc of the type carries one.
func DocIDHint(idx *vault.Index, p *schema.Profile, docType string) (prefix string, n, total int) {
	if idx == nil || docType == "" {
		return "", 0, 0
	}
	counts := map[string]int{}
	for _, d := range idx.Docs {
		if d.DocType != docType {
			continue
		}
		total++
		if i := slices.IndexFunc(p.DocIDPrefixes, func(pre string) bool { return strings.HasPrefix(d.DocID, pre) }); i >= 0 {
			counts[p.DocIDPrefixes[i]]++
		}
	}
	for _, pre := range p.DocIDPrefixes {
		if counts[pre] > n {
			prefix, n = pre, counts[pre]
		}
	}
	return prefix, n, total
}

// DocIDNeeded leads the problem with a create that names no doc_id.
const DocIDNeeded = "doc_id is needed"

// docIDNeeded is the problem with a create that names no doc_id: the
// prefixes one starts with, and the one this vault's docs of docType use.
func docIDNeeded(p *schema.Profile, idx *vault.Index, docType string) string {
	msg := DocIDNeeded + ": it starts with one of " + pystr.Quoted(p.DocIDPrefixes)
	if prefix, n, total := DocIDHint(idx, p, docType); prefix != "" {
		msg += fmt.Sprintf(", and %s docs here use %q (%d of %d)", docType, prefix, n, total)
	}
	return msg
}

// createProblems is every problem with a create from c of the block fm at
// rel, in one list, so a refusal names them all at once: the arguments
// (lacking) and fields it needs that c leaves empty (needs leads that
// problem), what a doc_id starts with when it has none, and checkNew's
// problems with the fields c gives. The profile's own report of an absent
// field, and the placement rules a missing doc_type would trip, are left to
// the first problem.
func createProblems(needs string, lacking []string, c Changes, fm *jsonx.Obj, rel, archive string, p *schema.Profile, idx *vault.Index) []string {
	absent := absentForCreate(c, archive)
	var errs, covered []string
	if all := append(slices.Clone(lacking), absent...); len(all) > 0 {
		errs = append(errs, needs+strings.Join(all, ", "))
	}
	for _, name := range absent {
		covered = append(covered, schema.Field{Required: true}.Validate(name, nil)...)
	}
	if slices.Contains(absent, "doc_id") {
		errs = append(errs, docIDNeeded(p, idx, c.Str("doc_type")))
	}
	if slices.Contains(absent, "doc_type") && archive == "" {
		covered = append(covered, p.PlacementProblems("", rel)...)
	}
	for _, e := range checkNew(fm, rel, archive, p, idx) {
		if !slices.Contains(covered, e) && !slices.Contains(errs, e) {
			errs = append(errs, e)
		}
	}
	return errs
}

// newFrontmatter is the block a create writes from c: a task gets the task
// fields, anything else the doc fields, each field p requires of the
// doc_type defaulted when c leaves it out; every other field c gives
// follows. Serialize leaves the empty lists out.
func newFrontmatter(c Changes, p *schema.Profile) *jsonx.Obj {
	def := func(name, fallback string) string {
		if s := c.Str(name); s != "" {
			return s
		}
		return fallback
	}
	list := func(name string) []any { return jsonx.Strings(c.Lists[name].created()) }
	reviewed := def("last_reviewed", clock.TodayISO())
	if slices.Contains(c.Touch, "last_reviewed") {
		reviewed = clock.TodayISO()
	}
	var fm *jsonx.Obj
	task := c.Str("doc_type") == "task"
	if task {
		tags := c.Lists["tags"].created()
		if len(tags) == 0 {
			tags = []string{"backlog"}
		}
		fm = jsonx.New(
			"doc_id", c.Str("doc_id"), "title", c.Str("title"), "doc_type", "task", "status", def("status", "active"),
			"related_projects", list("related_projects"),
			"effort", def("effort", "S"), "priority", def("priority", "med"), "created", def("created", reviewed),
			"tags", jsonx.Strings(tags),
		)
	} else {
		defaulted := func(name, fallback string) any {
			if p.Omits(c.Str("doc_type"), name) {
				return c.Values[name]
			}
			return def(name, fallback)
		}
		fm = jsonx.New("doc_id", c.Str("doc_id"), "title", c.Str("title"), "doc_type", c.Str("doc_type"))
		if s := c.Str("system"); s != "" {
			fm.Set("system", s)
		}
		for _, f := range []struct{ name, fallback string }{{"environment", "other"}, {"status", "active"}, {"sensitivity", "internal"}} {
			if v := defaulted(f.name, f.fallback); v != nil && v != "" {
				fm.Set(f.name, v)
			}
		}
		fm.Set("last_reviewed", reviewed)
		for _, name := range []string{"related_projects", "related_assets", "tags"} {
			fm.Set(name, list(name))
		}
	}
	for _, name := range c.Names() {
		if fm.Has(name) || (task && name == "last_reviewed") {
			continue
		}
		switch {
		case slices.Contains(c.Touch, name):
			fm.Set(name, clock.TodayISO())
		case c.Lists[name].given():
			fm.Set(name, list(name))
		default:
			fm.Set(name, c.Values[name])
		}
	}
	return fm
}

// held is the problem with a unique field's values: another doc that may
// carry the field already holds one, archived docs included, compared
// case-insensitively. "" when every value is free. self is the doc being
// written.
func held(idx *vault.Index, f schema.Field, values []string, self string) string {
	for _, d := range idx.WithArchived() {
		if d.RelativePath == self || d.Frontmatter == nil || !f.InScope(d.RelativePath) {
			continue
		}
		cur, _ := d.Frontmatter.Get(f.Name)
		if cur == nil {
			continue
		}
		theirs := vault.CoerceList(cur)
		for _, v := range values {
			if !slices.ContainsFunc(theirs, func(t string) bool { return strings.EqualFold(t, v) }) {
				continue
			}
			name := f.Name
			if f.IsList() {
				name += " entry"
			}
			return fmt.Sprintf("%s %q already exists at %s; a value belongs to one doc, so change it there first",
				name, v, d.RelativePath)
		}
	}
	return ""
}

// SetFrontmatter applies c to the doc at relativePath, validated against p:
// a file without frontmatter gets a new block, an existing block is changed
// in place. Every field p declares can be set; an immutable one only while
// unset.
func SetFrontmatter(l *vault.Loader, relativePath string, c Changes, p *schema.Profile) *jsonx.Obj {
	if errs := c.undeclared(p); len(errs) > 0 {
		return jsonx.Fail(strings.Join(errs, "; "))
	}
	v, full, rel, archive, perr := indexedPath(l, relativePath)
	if perr != nil {
		return perr
	}
	defer v.Close()
	var idx *vault.Index
	if slices.ContainsFunc(c.Names(), func(name string) bool {
		f, _ := p.Field(name)
		return f.Unique || f.DocRef || name == schema.ProjectsField
	}) {
		idx = l.Index(true)
	}
	var out *jsonx.Obj
	wrote, err := v.Update(full, func(text string) string {
		next, o := applyChanges(text, rel, archive, c, p, idx, l)
		out = o
		return next
	})
	if err != nil {
		return writeFailed(err)
	}
	if wrote {
		l.Index(true)
	}
	return out
}

// applyChanges is c applied to a note's text: the new text and the result to
// report, or the text unchanged and a failure or no-op result. archive is
// the archive dir when the note is in it. idx is nil when no field c sets
// reads the index; a create reads it from l.
func applyChanges(text, rel, archive string, c Changes, p *schema.Profile, idx *vault.Index, l *vault.Loader) (string, *jsonx.Obj) {
	before, body, _ := frontmatter.Split(text)
	if before == nil {
		if idx == nil {
			idx = l.Index(false)
		}
		return createBlock(text, rel, archive, c, p, idx)
	}
	fm := before.Clone()
	var changed []string
	set := func(name string, value any) {
		if cur, has := fm.Get(name); has && cur != nil && pystr.Str(cur) == pystr.Str(value) {
			if _, isList := cur.([]any); !isList {
				return
			}
		}
		fm.Set(name, value)
		changed = append(changed, name)
	}
	for _, name := range c.Names() {
		f, _ := p.Field(name)
		cur, _ := fm.Get(name)
		switch {
		case slices.Contains(c.Touch, name):
			set(name, clock.TodayISO())
		case c.Lists[name].given():
			current := vault.CoerceList(cur)
			if next := applyListOp(current, c.Lists[name]); !slices.Equal(next, current) {
				fm.Set(name, jsonx.Strings(next))
				changed = append(changed, name)
			}
		default:
			value := c.Values[name]
			if f.Immutable && pystr.Truthy(cur) && pystr.Str(cur) != pystr.Str(value) {
				return text, jsonx.Fail(fmt.Sprintf("%s is immutable (file has %q, got %q)", name, pystr.Str(cur), pystr.Str(value)))
			}
			set(name, value)
		}
	}
	removed, msg := unsetFields(fm, c, p, archive)
	if msg != "" {
		return text, jsonx.Fail(msg)
	}
	docID, _ := fm.Get("doc_id")
	if len(changed) == 0 && len(removed) == 0 {
		return text, jsonx.New("ok", true, "no_op", true, "doc_id", docID, "relative_path", rel,
			"message", "No fields differ, so nothing was written.")
	}
	task := p.IsTask(fm)
	var errs []string
	refs := jsonx.New("doc_id", docID)
	added := jsonx.New() // the related_projects entries this call adds; old ones stay
	for _, name := range changed {
		f, _ := p.Field(name)
		if !f.InScope(rel) {
			errs = append(errs, f.ScopeError(rel))
			continue
		}
		v, _ := fm.Get(name)
		errs = append(errs, p.Problems(name, v, task)...)
		if f.DocRef {
			refs.Set(name, v)
		}
		if name == schema.ProjectsField {
			old, _ := before.Get(name)
			added = added.Set(name, jsonx.Strings(slices.DeleteFunc(vault.CoerceList(v), func(s string) bool { return slices.Contains(vault.CoerceList(old), s) })))
		}
		if f.Unique && idx != nil {
			old, _ := before.Get(name)
			fresh := slices.DeleteFunc(vault.CoerceList(v), func(s string) bool { return slices.Contains(vault.CoerceList(old), s) })
			if e := held(idx, f, fresh, rel); e != "" {
				errs = append(errs, e)
			}
		}
	}
	if idx != nil {
		errs = append(errs, p.RefProblems(refs, idx.Has)...)
		errs = append(errs, p.ProjectProblems(added, idx.Projects)...)
	}
	if archive != "" {
		errs = append(errs, p.ArchiveProblems(fm, archive)...)
	}
	for _, e := range introduced(p, before, fm, rel, archive) {
		if !slices.Contains(errs, e) {
			errs = append(errs, e)
		}
	}
	if len(errs) > 0 {
		return text, jsonx.Fail(strings.Join(errs, "; "))
	}
	changed = append(changed, removed...)
	slices.Sort(changed)
	return frontmatter.Serialize(fm) + body, jsonx.New("ok", true, "doc_id", docID, "relative_path", rel,
		"changed_fields", changed, "next_step", nextStep)
}

// unsetFields removes c.Unset from fm and returns the keys it removed. A field the doc's type (or the archive) requires, or one the same
// call sets, is refused; a key the block lacks is skipped.
func unsetFields(fm *jsonx.Obj, c Changes, p *schema.Profile, archive string) (removed []string, refused string) {
	dt, _ := fm.Get("doc_type")
	required := p.RequiredFor(pystr.Str(dt))
	if archive != "" {
		required = schema.ArchiveRequiredFields
	}
	for _, name := range c.Unset {
		switch {
		case slices.Contains(required, name):
			return nil, fmt.Sprintf("%s is required by this doc; it cannot be unset", name)
		case slices.Contains(c.Names(), name):
			return nil, fmt.Sprintf("%s is both set and unset in one call", name)
		case !fm.Has(name):
			continue
		}
		fm.Delete(name)
		removed = append(removed, name)
	}
	return removed, ""
}

// introduced are the problems the whole block after has that before did
// not, by the rules validate checks it by (CheckArchived in the archive dir
// archive, Check elsewhere): an update may leave an unrelated old problem
// in place, never add one.
func introduced(p *schema.Profile, before, after *jsonx.Obj, rel, archive string) []string {
	check := func(fm *jsonx.Obj) []string {
		if archive != "" {
			return p.CheckArchived(fm, archive)
		}
		return p.Check(fm, rel)
	}
	old := check(before)
	return slices.DeleteFunc(check(after), func(e string) bool { return slices.Contains(old, e) })
}

// createBlock prepends the block c builds to a file that has none; idx is
// the vault's index, which every create checks against.
func createBlock(text, rel, archive string, c Changes, p *schema.Profile, idx *vault.Index) (string, *jsonx.Obj) {
	if strings.HasPrefix(pystr.LStrip(text), "---") {
		return text, jsonx.Fail("file already starts with `---` (existing frontmatter); update it instead of adding a block.")
	}
	fm := newFrontmatter(c, p)
	errs := createProblems("no frontmatter yet; creating one needs ", nil, c, fm, rel, archive, p, idx)
	if slices.ContainsFunc(c.Names(), func(name string) bool { return len(c.Lists[name].Remove) > 0 }) {
		errs = append(errs, "no frontmatter yet; remove_* lists only apply to an update")
	}
	if len(c.Unset) > 0 {
		errs = append(errs, "no frontmatter yet; unset only applies to an update")
	}
	if len(errs) > 0 {
		return text, jsonx.Fail(strings.Join(errs, "; "))
	}
	out := frontmatter.Serialize(fm) + text
	return out, jsonx.New("ok", true, "doc_id", c.Str("doc_id"), "relative_path", rel, "wrote_bytes", len(out), "next_step", nextStep)
}

// checkNew is every problem with a new block at rel: the profile's rules
// (the archive's when archive names the archive dir it is in), each unique
// field's value held by another doc, and each doc reference that names no
// doc.
func checkNew(fm *jsonx.Obj, rel, archive string, p *schema.Profile, idx *vault.Index) []string {
	errs := p.Check(fm, rel)
	if archive != "" {
		errs = p.CheckArchived(fm, archive)
	}
	if idx != nil {
		errs = append(errs, p.RefProblems(fm, idx.Has)...)
		errs = append(errs, p.ProjectProblems(fm, idx.Projects)...)
	}
	for _, f := range p.Settable() {
		v, _ := fm.Get(f.Name)
		if !f.Unique || v == nil || idx == nil {
			continue
		}
		if e := held(idx, f, vault.CoerceList(v), rel); e != "" {
			errs = append(errs, e)
		}
	}
	return errs
}

// TouchReviewed sets last_reviewed to today without rebuilding the index.
func TouchReviewed(l *vault.Loader, relativePath string, p *schema.Profile) *jsonx.Obj {
	v, full, rel, archive, perr := indexedPath(l, relativePath)
	if perr != nil {
		return perr
	}
	defer v.Close()
	var out *jsonx.Obj
	_, err := v.Update(full, func(text string) string {
		fm, body, _ := frontmatter.Split(text)
		if fm == nil {
			out = jsonx.Fail("file has no frontmatter; add a block first.")
			return text
		}
		if errs := p.ArchiveProblems(fm, archive); archive != "" && len(errs) > 0 {
			out = jsonx.Fail(strings.Join(errs, "; "))
			return text
		}
		reviewed := clock.TodayISO()
		docID, _ := fm.Get("doc_id")
		if cur, _ := fm.Get("last_reviewed"); cur == reviewed {
			out = jsonx.New("ok", true, "no_op", true, "doc_id", docID, "relative_path", rel,
				"message", "No fields differ, so nothing was written.")
			return text
		}
		fm.Set("last_reviewed", reviewed)
		out = jsonx.New("ok", true, "doc_id", docID, "relative_path", rel, "changed_fields", []string{"last_reviewed"}, "next_step", nextStep)
		return frontmatter.Serialize(fm) + body
	})
	if err != nil {
		return writeFailed(err)
	}
	return out
}

// BackfillAliases gives every folder note (<folder>/index.md) an Obsidian
// alias equal to its title. Idempotent.
func BackfillAliases(l *vault.Loader) *jsonx.Obj {
	idx := l.Index(true)
	root := fsx.Resolve(l.Config.VaultPath)
	v, err := fsx.OpenVault(l.Config.VaultPath)
	if err != nil {
		return jsonx.Fail("write failed: " + err.Error())
	}
	defer v.Close()
	updated := []string{}
	skipped := 0
	for _, d := range idx.Docs {
		if !strings.HasSuffix(d.RelativePath, "/index.md") || d.ReadOnlyDir != "" {
			continue
		}
		wrote, err := v.Update(filepath.Join(root, d.RelativePath), withTitleAlias)
		if err != nil {
			return jsonx.Fail(fmt.Sprintf("write failed for %s: %s", d.RelativePath, err))
		}
		if !wrote {
			skipped++
			continue
		}
		updated = append(updated, d.RelativePath)
	}
	return jsonx.New("ok", true, "updated", updated, "updated_count", len(updated), "skipped", skipped)
}

// withTitleAlias puts a folder note's title first in its aliases, or returns
// the text unchanged when it has no title or already carries the alias.
func withTitleAlias(text string) string {
	fm, body, _ := frontmatter.Split(text)
	titleV, _ := fm.Get("title")
	if fm == nil || fm.Len() == 0 || !pystr.Truthy(titleV) {
		return text
	}
	title := pystr.Str(titleV)
	existingV, _ := fm.Get("aliases")
	var existing []any
	switch x := existingV.(type) {
	case []any:
		existing = x
	case nil:
	default:
		if pystr.Truthy(x) {
			existing = []any{x}
		}
	}
	if slices.ContainsFunc(existing, func(a any) bool { return a == title }) {
		return text
	}
	aliases := []any{title}
	for _, a := range existing {
		if a != title {
			aliases = append(aliases, a)
		}
	}
	fm.Set("aliases", aliases)
	return frontmatter.Serialize(fm) + body
}
