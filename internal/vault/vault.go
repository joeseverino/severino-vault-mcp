// Package vault walks a vault's indexed folders, parses each doc's
// frontmatter, and caches the index. It is the one definition of "which
// files are vault docs" for the index, the doctor, and the HQ manifest.
package vault

import (
	"cmp"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/config"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/gate"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
)

// Path components that are never vault docs: templates, metadata trees, and
// a static mirror's source/.
var skipDirParts = map[string]bool{"00 Templates": true, "Templates": true, ".git": true, ".obsidian": true, "source": true}

// ComparePaths orders paths by component, as Python's sorted(Path) does.
func ComparePaths(a, b string) int {
	for {
		ca, restA, moreA := strings.Cut(a, "/")
		cb, restB, moreB := strings.Cut(b, "/")
		if c := strings.Compare(ca, cb); c != 0 {
			return c
		}
		switch {
		case !moreA && !moreB:
			return 0
		case !moreA:
			return -1
		case !moreB:
			return 1
		}
		a, b = restA, restB
	}
}

func sortPaths(paths []string) {
	slices.SortStableFunc(paths, ComparePaths)
}

// walkMD lists .md files under root, pruning hidden and non-note trees.
// The configured folders define the index; Git ignore files do not.
func walkMD(root string) []string {
	var paths []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || skipDirParts[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".md") {
			paths = append(paths, p)
		}
		return nil
	})
	sortPaths(paths)
	return paths
}

func hasSkipPart(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if skipDirParts[part] {
			return true
		}
	}
	return false
}

func unlisted(name string) bool { return strings.HasPrefix(name, "_") }

// IsDocPath reports whether rel, a clean vault-relative path, is one of the
// files MarkdownFiles lists: a .md file under an indexed dir ("." meaning
// directly in the root), outside the skipped and hidden trees.
func IsDocPath(rel string, indexedDirs []string) bool {
	rel = filepath.ToSlash(rel)
	if !strings.HasSuffix(rel, ".md") || unlisted(path.Base(rel)) || hasSkipPart(rel) {
		return false
	}
	for part := range strings.SplitSeq(rel, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	for _, sub := range indexedDirs {
		if sub == "." {
			if !strings.Contains(rel, "/") {
				return true
			}
			continue
		}
		if config.Under(rel, filepath.ToSlash(filepath.Clean(sub))) {
			return true
		}
	}
	return false
}

// MarkdownFiles is every vault-doc file under the indexed dirs. "." indexes
// the vault root itself, non-recursively.
func MarkdownFiles(vaultPath string, indexedDirs []string) []string {
	var out []string
	for _, sub := range indexedDirs {
		if sub == "." {
			matches, _ := filepath.Glob(filepath.Join(globEscape(vaultPath), "*.md"))
			sortPaths(matches)
			for _, p := range matches {
				if rel, err := filepath.Rel(vaultPath, p); err == nil && IsDocPath(rel, indexedDirs) && fsx.IsFile(p) {
					out = append(out, p)
				}
			}
			continue
		}
		root := filepath.Join(vaultPath, sub)
		if !fsx.IsDir(root) {
			continue
		}
		for _, p := range walkMD(root) {
			rel, err := filepath.Rel(vaultPath, p)
			if err != nil || !IsDocPath(rel, indexedDirs) {
				continue
			}
			out = append(out, p)
		}
	}
	return out
}

// Notes is every markdown file Obsidian sees in the vault, indexed or not, as
// sorted vault-relative paths: the set its [[links]] resolve against. Hidden
// trees (.obsidian, .trash, the note locks) are skipped.
func Notes(vaultPath string) []string {
	var out []string
	_ = filepath.WalkDir(vaultPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != vaultPath && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".md") {
			if rel, err := filepath.Rel(vaultPath, p); err == nil {
				out = append(out, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	sortPaths(out)
	return out
}

func globEscape(p string) string {
	r := strings.NewReplacer(`*`, `\*`, `?`, `\?`, `[`, `\[`)
	return r.Replace(p)
}

// Doc is one indexed vault doc. Every index built while its file is
// unchanged shares it, so nothing changes a Doc once it is read.
type Doc struct {
	DocID           string
	Title           string
	DocType         string
	System          string
	Environment     string
	Status          string
	Sensitivity     gate.Sensitivity
	LastReviewed    string // "" when absent
	HasLastReviewed bool
	Tags            []string
	RelatedProjects []string
	RelatedAssets   []string
	Path            string // absolute
	RelativePath    string // vault-root relative
	ReadOnlyDir     string // the read-only folder holding it, or ""
	Archived        bool   // in the vault's archive folder
	Body            string
	BodyStartLine   int
	Sections        []sections.Section
	Extra           *jsonx.Obj // frontmatter keys the engine doesn't consume
	Frontmatter     *jsonx.Obj // the whole parsed block
}

// Stem is the file name without its extension.
func (d *Doc) Stem() string {
	base := filepath.Base(d.RelativePath)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// LastReviewedValue is last_reviewed or nil.
func (d *Doc) LastReviewedValue() any {
	if !d.HasLastReviewed {
		return nil
	}
	return d.LastReviewed
}

var coreKeys = map[string]bool{
	"doc_id": true, "title": true, "doc_type": true, "system": true, "environment": true, "status": true,
	"sensitivity": true, "last_reviewed": true, "tags": true, "related_projects": true, "related_assets": true,
}

// CoerceList reads a frontmatter value as a list of strings, the one reader
// for tags, relations and every list field. A missing or empty value is the
// empty list, because the writer stores an emptied list as nothing, and a
// null item is skipped; a scalar is a one-item list.
func CoerceList(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{}
	case []any:
		out := []string{}
		for _, item := range x {
			if item != nil {
				out = append(out, pystr.Str(item))
			}
		}
		return out
	case string:
		if x == "" {
			return []string{}
		}
	}
	return []string{pystr.Str(v)}
}

// NormalizeAlias lowercases and collapses whitespace.
func NormalizeAlias(v string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(pystr.Strip(v)), pystr.IsSpace), " ")
}

// Index is a built vault index. Docs are the live docs every board, brief
// and check works over; Archived are the archive folder's, kept apart so
// only a caller that asks for them sees them. ByDocID holds both, a live doc
// winning an id an archived one shares.
type Index struct {
	Docs            []*Doc
	Archived        []*Doc
	ByDocID         map[string]*Doc
	Aliases         map[string]string
	InvalidAliases  map[string]string
	DuplicateDocIDs map[string][]string
	Projects        []string // names a related_projects entry may hold, sorted; nil when the vault has no projects folder
	// Err is why the vault could not be read: its root, or an indexed folder
	// under it, is missing, not a directory, or denied to this process. An
	// index with Err set is not a statement about what docs exist.
	Err error
}

// Folder layout a related_projects entry names: a live project is a folder
// under ProjectsDir holding an index.md, an archived one a folder under the
// archive's ArchivedProjects, and BacklogProject stands for the
// cross-cutting backlog, whose notes live in BacklogDir.
const (
	ProjectsDir      = "01 Projects"
	ArchivedProjects = "Projects"
	BacklogProject   = "backlog"
	BacklogDir       = "07 Backlog"
)

// ProjectOf is the project folder under ProjectsDir that holds the note at
// the vault-relative relativePath, or "" for a note outside every project.
func ProjectOf(relativePath string) string {
	parts := strings.Split(relativePath, "/")
	if len(parts) >= 2 && parts[0] == ProjectsDir {
		return parts[1]
	}
	return ""
}

// ProjectFolders are the names of the folders under vaultPath's ProjectsDir,
// sorted; nil when it has none. A dot folder is left out, as Obsidian hides
// it.
func ProjectFolders(vaultPath string) []string {
	return subfolders(filepath.Join(vaultPath, ProjectsDir))
}

// subfolders are the names of dir's folders that are not dot folders, sorted.
func subfolders(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && fsx.IsDir(filepath.Join(dir, e.Name())) {
			names = append(names, e.Name())
		}
	}
	return names
}

// projectNames are the names a related_projects entry may hold, sorted; nil
// for a vault with no projects folder, which has no projects to name.
func (l *Loader) projectNames() []string {
	if !fsx.IsDir(filepath.Join(l.Config.VaultPath, ProjectsDir)) {
		return nil
	}
	names := []string{BacklogProject}
	for _, name := range ProjectFolders(l.Config.VaultPath) {
		if fsx.IsFile(filepath.Join(l.Config.VaultPath, ProjectsDir, name, "index.md")) {
			names = append(names, name)
		}
	}
	if l.Config.ArchiveDir != "" {
		names = append(names, subfolders(filepath.Join(l.Config.VaultPath, l.Config.ArchiveDir, ArchivedProjects))...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Has reports whether some indexed doc carries docID, one doc or several.
func (idx *Index) Has(docID string) bool {
	_, one := idx.ByDocID[docID]
	_, several := idx.DuplicateDocIDs[docID]
	return one || several
}

// WithArchived is Docs, then the archived docs.
func (idx *Index) WithArchived() []*Doc { return slices.Concat(idx.Docs, idx.Archived) }

// addArchived lists an archived doc and gives it its doc_id when no doc,
// live or archived, holds it yet.
func (idx *Index) addArchived(doc *Doc) {
	idx.Archived = append(idx.Archived, doc)
	if !idx.Has(doc.DocID) {
		idx.ByDocID[doc.DocID] = doc
	}
}

func newIndex() *Index {
	return &Index{ByDocID: map[string]*Doc{}, Aliases: map[string]string{}, InvalidAliases: map[string]string{}, DuplicateDocIDs: map[string][]string{}}
}

func (idx *Index) add(doc *Doc) {
	if existing, ok := idx.ByDocID[doc.DocID]; ok {
		if _, seen := idx.DuplicateDocIDs[doc.DocID]; !seen {
			idx.DuplicateDocIDs[doc.DocID] = []string{existing.RelativePath}
		}
		idx.DuplicateDocIDs[doc.DocID] = append(idx.DuplicateDocIDs[doc.DocID], doc.RelativePath)
		delete(idx.ByDocID, doc.DocID)
		idx.Docs = slices.DeleteFunc(idx.Docs, func(d *Doc) bool { return d.DocID == doc.DocID })
		return
	}
	if _, dup := idx.DuplicateDocIDs[doc.DocID]; dup {
		idx.DuplicateDocIDs[doc.DocID] = append(idx.DuplicateDocIDs[doc.DocID], doc.RelativePath)
		return
	}
	idx.Docs = append(idx.Docs, doc)
	idx.ByDocID[doc.DocID] = doc
}

// Loader builds and caches one vault's index. It is safe for concurrent use:
// the server runs tool calls in parallel.
type Loader struct {
	Config config.Config
	mu     sync.Mutex // guards the fields below and a rebuild, so callers share one build
	index  *Index
	// seen is the vault's state the index was built from, checkedAt when it
	// last matched the vault.
	seen      scan
	checkedAt time.Time
	// docs is the doc read from each file of seen, nil for a file that is
	// no doc, so a rebuild reads only the files whose stamp changed. A file
	// that failed to read or was racy when read is left out, to be read
	// again.
	docs map[file]*Doc
	// racy is whether the index holds a file that was racy when read, so
	// the next check rebuilds whatever the scan says.
	racy   bool
	builds int // index builds so far, which a test reads to hold a call to the builds it needs
}

// NewLoader returns a loader for cfg.
func NewLoader(cfg config.Config) *Loader { return &Loader{Config: cfg} }

// Index returns the cached index, rebuilt when the vault changed. Within
// cache_seconds of the last check the index is trusted; past it, or on
// force, a stat of every note (a few milliseconds, against tens for reading
// them) decides whether to rebuild, and a rebuild reads only the notes whose
// stamp changed or that were racy when read. The returned index is never
// modified afterwards, so callers read it freely.
func (l *Loader) Index(force bool) *Index {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !force && l.index != nil && now.Sub(l.checkedAt).Seconds() < float64(l.Config.CacheSeconds) {
		return l.index
	}
	// Taken before the build, so a note changed during it differs at the next check.
	s := l.scan()
	if l.index == nil || l.index.Err != nil || l.racy || !s.equal(l.seen) {
		l.index = l.build(s)
		l.seen = s
		l.builds++
	}
	l.checkedAt = now
	return l.index
}

// file is a note as a stat sees it: its path, which listing it came from,
// and its size and modification time. A note whose stamp is unchanged is
// taken as unchanged and not read again, the way gopls's file cache and
// git's index trust a modification time, and as they do, only once it is
// racyWindow old: a file read sooner, racy, may be written again within the
// same tick of a coarse clock, keeping its size and time.
type file struct {
	path     string // absolute
	archived bool   // listed from the archive folder
	size     int64
	mtime    int64 // UnixNano
}

const racyWindow = 2 * time.Second

func (f file) racyAt(now time.Time) bool { return now.Sub(time.Unix(0, f.mtime)) < racyWindow }

// scan is what an index is built from: every note in listing order, the
// aliases file, and the names a related_projects entry may hold.
type scan struct {
	files    []file
	aliases  file
	projects []string
}

func (s scan) equal(o scan) bool {
	return s.aliases == o.aliases && slices.Equal(s.files, o.files) && slices.Equal(s.projects, o.projects)
}

// stat is p's stamp, and false when it cannot be read.
func stat(p string, archived bool) (file, bool) {
	info, err := os.Stat(p)
	if err != nil {
		return file{}, false
	}
	return file{p, archived, info.Size(), info.ModTime().UnixNano()}, true
}

// scan lists and stats every note once: the live folders', then the
// archive's.
func (l *Loader) scan() scan {
	var s scan
	add := func(dirs []string, archived bool) {
		for _, p := range MarkdownFiles(l.Config.VaultPath, dirs) {
			if f, ok := stat(p, archived); ok {
				s.files = append(s.files, f)
			}
		}
	}
	add(l.Config.SearchDirs(), false)
	if l.Config.ArchiveDir != "" {
		add([]string{l.Config.ArchiveDir}, true)
	}
	s.aliases, _ = stat(l.Config.AliasesPath, false)
	s.projects = l.projectNames()
	return s
}

// Invalidate makes the next Index call check the vault whatever
// cache_seconds says, so it holds a write. A process that reads no index
// after its write checks nothing.
func (l *Loader) Invalidate() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.checkedAt = time.Time{}
}

// Builds is how many indexes this loader has built.
func (l *Loader) Builds() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.builds
}

// Readable is the first error reading the vault root or an indexed folder
// under it, or nil. A configured folder that does not exist is a vault
// without it; one that exists and cannot be listed is an error. It is the
// check an index build makes first, and it lists folders without reading a
// note.
func (l *Loader) Readable() error {
	root := l.Config.VaultPath
	if _, err := os.ReadDir(root); err != nil {
		return err
	}
	dirs := l.Config.SearchDirs()
	if l.Config.ArchiveDir != "" {
		dirs = append(dirs, l.Config.ArchiveDir)
	}
	for _, sub := range dirs {
		if sub == "." {
			continue
		}
		top := filepath.Join(root, sub)
		if !fsx.IsDir(top) {
			continue
		}
		if err := filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && p != top && (strings.HasPrefix(d.Name(), ".") || skipDirParts[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// SiteContentPrefixes are the doc_id prefixes of the site's content folders,
// whose `<folder>/<slug>/index.md` notes carry no doc_id of their own. They
// are also the ids the HQ manifest gives the same notes.
var SiteContentPrefixes = map[string]string{"05 Writeups": "writeup", "06 Pages": "page"}

// siteContentID is the doc_id a site content note is known by, or "".
func siteContentID(rel string) string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || parts[2] != "index.md" {
		return ""
	}
	if prefix, ok := SiteContentPrefixes[parts[0]]; ok {
		return prefix + "-" + parts[1]
	}
	return ""
}

// build indexes the files of s, reading each one the last build kept no doc
// for and taking the doc of every other from it. Everything the index holds
// across docs is derived again from the docs, and the aliases file is read
// again.
func (l *Loader) build(s scan) *Index {
	idx := newIndex()
	if err := l.Readable(); err != nil {
		idx.Err = err
		return idx
	}
	now := clock.Now()
	l.racy = s.aliases.path != "" && s.aliases.racyAt(now)
	docs := make(map[file]*Doc, len(s.files))
	for _, f := range s.files {
		d, ok := l.docs[f]
		if !ok {
			var err error
			d, err = l.readDoc(f.path, f.archived)
			racy := err == nil && f.racyAt(now)
			l.racy = l.racy || racy
			ok = err == nil && !racy
		}
		if ok {
			docs[f] = d
		}
		switch {
		case d == nil:
		case f.archived:
			idx.addArchived(d)
		default:
			idx.add(d)
		}
	}
	l.docs = docs
	idx.Aliases, idx.InvalidAliases = l.loadAliases(idx)
	idx.Projects = s.projects
	return idx
}

// readDoc is the doc at p, an absolute path, or nil when it carries no
// doc_id or cannot be read. archived marks a doc read from the archive
// folder.
func (l *Loader) readDoc(p string, archived bool) (*Doc, error) {
	note, err := frontmatter.ReadFile(p)
	if err != nil {
		return nil, err
	}
	fm, body, start := note.FM, note.Body, note.StartLine
	if fm == nil || fm.Len() == 0 {
		return nil, nil
	}
	rel, err := filepath.Rel(l.Config.VaultPath, p)
	if err != nil {
		rel = p
	}
	if id, _ := fm.Get("doc_id"); !pystr.Truthy(id) {
		if sid := siteContentID(rel); sid != "" {
			fm.Set("doc_id", sid)
			if !fm.Has("doc_type") {
				fm.Set("doc_type", "public_article_draft")
			}
			if published, _ := fm.Get("published"); !fm.Has("sensitivity") {
				fm.Set("sensitivity", map[bool]string{true: "public", false: "internal"}[pystr.Truthy(published)])
			}
		}
	}
	if id, _ := fm.Get("doc_id"); !pystr.Truthy(id) {
		return nil, nil
	}
	return l.makeDoc(p, rel, archived, fm, body, start), nil
}

func (l *Loader) loadAliases(idx *Index) (map[string]string, map[string]string) {
	aliases, invalid := map[string]string{}, map[string]string{}
	raw, err := os.ReadFile(l.Config.AliasesPath)
	if err != nil {
		return aliases, invalid
	}
	var data map[string]any
	if _, err := toml.Decode(string(raw), &data); err != nil {
		return aliases, invalid
	}
	table, ok := data["aliases"].(map[string]any)
	if !ok {
		return aliases, invalid
	}
	for rawAlias, rawID := range table {
		alias := NormalizeAlias(rawAlias)
		docID := pystr.Strip(tomlStr(rawID))
		if alias == "" || docID == "" {
			continue
		}
		if _, ok := idx.ByDocID[docID]; ok {
			aliases[alias] = docID
		} else {
			invalid[alias] = docID
		}
	}
	return aliases, invalid
}

func tomlStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return pystr.Str(x)
	case bool:
		return pystr.Str(x)
	}
	return ""
}

// fileTitle names a doc without a title by its file, or its folder for an
// index.md.
func fileTitle(rel string) string {
	base := filepath.Base(rel)
	if base == "index.md" {
		return filepath.Base(filepath.Dir(rel))
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func (l *Loader) makeDoc(p, rel string, archived bool, fm *jsonx.Obj, body string, start int) *Doc {
	extra := jsonx.New()
	for _, k := range fm.Keys() {
		if !coreKeys[k] {
			v, _ := fm.Get(k)
			extra.Set(k, v)
		}
	}
	idv, _ := fm.Get("doc_id")
	docID := pystr.Str(idv)
	sensRaw, _ := fm.Get("sensitivity")
	sens := ""
	if pystr.Truthy(sensRaw) {
		sens = pystr.Str(sensRaw)
	}
	lr, _ := fm.Get("last_reviewed")
	tags, _ := fm.Get("tags")
	rp, _ := fm.Get("related_projects")
	ra, _ := fm.Get("related_assets")
	return &Doc{
		DocID:           docID,
		Title:           cmp.Or(fm.Text("title"), fileTitle(rel)),
		DocType:         cmp.Or(fm.Text("doc_type"), "runbook"),
		System:          cmp.Or(fm.Text("system"), ""),
		Environment:     cmp.Or(fm.Text("environment"), "other"),
		Status:          cmp.Or(fm.Text("status"), "active"),
		Sensitivity:     gate.Parse(sens),
		LastReviewed:    map[bool]string{true: pystr.Str(lr), false: ""}[pystr.Truthy(lr)],
		HasLastReviewed: pystr.Truthy(lr),
		Tags:            CoerceList(tags),
		RelatedProjects: CoerceList(rp),
		RelatedAssets:   CoerceList(ra),
		Path:            p,
		RelativePath:    rel,
		ReadOnlyDir:     l.Config.ReadOnlyDir(rel),
		Archived:        archived,
		Body:            body,
		BodyStartLine:   start,
		Sections:        sections.Parse(body, start),
		Extra:           extra,
		Frontmatter:     fm,
	}
}
