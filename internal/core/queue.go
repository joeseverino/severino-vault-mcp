package core

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/fsx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/gate"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/queue"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/search"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

// A project's work queue is one note, <project folder>/Queue.md, with an
// ## Open and a ## Closed section of item lines (internal/queue holds the
// grammar). Every change rewrites the note through write.EditNoteUnindexed,
// so it runs under the note's lock and re-reads the note before replacing
// it; ids are allocated and claims checked inside that locked edit, which
// refuses a note holding an item line it cannot parse (queueBody.writable).

// QueueActions are the queue tool's actions; the first is the default.
var QueueActions = []string{"list", "add", "set", "close", "merge", "move"}

// Queue note layout.
const (
	queueFile      = "Queue.md"
	queueLevel     = 2 // Open and Closed are ## sections
	queueOpen      = "Open"
	queueClosed    = "Closed"
	backlogProject = vault.BacklogProject
	queueLimit     = 50
)

// decisionClaimer is the owner of a decision the coordinating session holds, which a
// claim may hand to a worker.
const decisionClaimer = "main"

// defaultStatuses are what list shows when no status is given: the items
// still waiting on someone.
var defaultStatuses = []string{"open", "returned"}

// QueueArgs are the queue tool's arguments. Nil pointers and a nil Links are
// "not given"; a link, body or priority given as "" is removed by set, and a
// priority "" on list matches the items without one.
type QueueArgs struct {
	Action             string
	Project, Repo, Cwd string
	All                bool
	ID, Agent          string
	Body               *string
	Origin             string
	IncludeOrigin      bool
	Kind               string
	Text, Owner        *string
	Links              map[string]string
	BlockedBy          []string
	HasBlockedBy       bool
	Repos              []string // entries may themselves be comma lists
	HasRepos           bool
	Base               *string
	Transcript         *string
	Priority           *string
	Partial            bool
	Status             string
	Ready              bool
	Contains           string
	// Here is the caller's own directory: the session's project root on
	// MCP, the working directory on the CLI, "" when there is none. A list
	// by contains that names no queue reads the one Here resolves to.
	Here           string
	Limit          int
	Claim, Release bool
	Resolution     string
	// Into is the item a merge folds ID into.
	Into string
	// Items closes several items at once; nil is a close of one by ID or Agent.
	Items []QueueClose
	View
}

// QueueItemFields are the fields a queue item carries. owner is null when
// nobody holds the item; links holds the typed links given; blocked_by,
// body, agent, origin, repos, base, transcript, created, priority
// and resolution appear only when set. A list returning blocked_by puts
// blocked_by_status beside it: each blocker's id and status, in order.
var QueueItemFields = append(typed("id", tStr, "project", tStr, "kind", tStr, "status", tStr, "owner", tOptStr, "text", tStr),
	Field{Name: "links", Type: "object", Inner: typed("pr", tStr, "branch", tStr, "commit", tStr, "slug", tStr)},
	Field{Name: "blocked_by", Type: tList}, list("blocked_by_status", typed("id", tStr, "status", tStr)), Field{Name: "body", Type: tStr},
	Field{Name: "agent", Type: tStr}, Field{Name: "origin", Type: tStr}, Field{Name: "repos", Type: tList},
	Field{Name: "base", Type: tStr}, Field{Name: "transcript", Type: tStr}, Field{Name: "created", Type: tStr}, Field{Name: "priority", Type: tStr}, Field{Name: "resolution", Type: tStr})

var (
	leanQueueItem = mustMask(QueueItemFields, "id", "kind", "status", "owner", "text", "priority")
	// leanDelegated is the default for include_origin, whose items come from
	// other projects' queues.
	leanDelegated = mustMask(QueueItemFields, "id", "project", "kind", "status", "owner", "text", "priority", "origin")
)

func qcall(args ...any) string { return Call("queue", args...) }

// Queue runs one queue action against v.
func Queue(v *Vault, a QueueArgs) *jsonx.Obj {
	if f := v.Unreadable(); f != nil {
		return f
	}
	if v.Profile == nil {
		return failNext("vault "+strconv.Quote(v.Name)+" has no schema profile", noProfile)
	}
	s, err := openQueues(v)
	if err != nil {
		return jsonx.Fail("read failed: " + err.Error())
	}
	defer s.root.Close()
	switch a.Action {
	case "list":
		return s.list(a)
	case "add":
		return s.add(a)
	case "set":
		return s.set(a)
	case "close":
		return s.close(a)
	case "merge":
		return s.merge(a)
	case "move":
		return s.move(a)
	}
	return failNext(fmt.Sprintf("unknown action %q; one of %s", a.Action, strings.Join(QueueActions, ", ")),
		qcall("action", "list", "all", true))
}

// ----- projects ------------------------------------------------------------

// queueProject is a folder that holds a queue: a project under 01 Projects,
// or the cross-cutting backlog.
type queueProject struct {
	name, dir, prefix string
	repos             []string
	problem           string // why this project's index.md cannot name its queue
	id                string // the queue note's own doc_id, "" before it exists
}

func (p queueProject) rel() string { return path.Join(p.dir, queueFile) }

// docID is the queue note's doc_id: its own once it exists, since a doc_id
// never changes and a renamed project keeps the one its queue was created
// with.
func (p queueProject) docID() string {
	if p.id != "" {
		return p.id
	}
	return schema.QueueDocIDPrefix + sections.Slugify(p.name)
}

type queueStore struct {
	v        *Vault
	root     *fsx.Vault
	projects []queueProject      // by folder name, the backlog last
	docs     map[string]queueDoc // reads, by project name, for this call
	links    *noteLinks
	parses   lineParses
}

func openQueues(v *Vault) (*queueStore, error) {
	root, err := fsx.OpenVault(v.Config.VaultPath)
	if err != nil {
		return nil, err
	}
	s := &queueStore{v: v, root: root, docs: map[string]queueDoc{}, parses: lineParses{},
		links: newNoteLinks(func() *vault.Index { return v.Loader.Index(false) })}
	for _, name := range vault.ProjectFolders(v.Config.VaultPath) {
		// The root check keeps a folder whose symlink leaves the vault out.
		if dir := path.Join(vault.ProjectsDir, name); root.IsDir(dir) {
			s.projects = append(s.projects, s.readProject(name, dir))
		}
	}
	s.projects = append(s.projects, s.readProject(backlogProject, vault.BacklogDir))
	return s, nil
}

// readProject reads the queue_prefix and repos keys of dir/index.md.
func (s *queueStore) readProject(name, dir string) queueProject {
	p := queueProject{name: name, dir: dir, prefix: sections.Slugify(name)}
	if q, err := s.root.ReadNote(p.rel()); err == nil && q.FM != nil {
		p.id = q.FM.Text("doc_id")
	}
	note, err := s.root.ReadNote(path.Join(dir, "index.md"))
	if err != nil {
		return p
	}
	fm := note.FM
	if fm == nil {
		return p
	}
	if v, ok := fm.Get("queue_prefix"); ok && v != nil {
		var errs []string
		if s.v.Profile != nil {
			errs = s.v.Profile.Problems("queue_prefix", v, false)
		}
		if pre, isStr := v.(string); len(errs) == 0 && isStr && queue.ValidPrefix(pre) {
			p.prefix = pre
		} else if len(errs) > 0 {
			p.problem = dir + "/index.md: " + strings.Join(errs, "; ")
		} else {
			p.problem = fmt.Sprintf("%s/index.md sets queue_prefix %s, which cannot start an item id", dir, jsonx.Compact(v))
		}
	}
	r, _ := fm.Get("repos")
	p.repos = slices.DeleteFunc(vault.CoerceList(r), func(s string) bool { return s == "" })
	return p
}

// projectNames are the folder names of ps, in order.
func projectNames(ps []queueProject) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.name)
	}
	return out
}

// ambiguous refuses a call that two or more projects in hits answer: each
// is what they all hold, and fix the one-line repair.
func ambiguous(hits []queueProject, each, fix string) *jsonx.Obj {
	return jsonx.Fail(fmt.Sprintf("projects %s each %s; %s", pystr.Quoted(projectNames(hits)), each, fix))
}

func (s *queueStore) backlog() queueProject { return s.projects[len(s.projects)-1] }

// cached reads p's queue once per call; a change re-reads it under the lock.
func (s *queueStore) cached(p queueProject) queueDoc {
	if d, ok := s.docs[p.name]; ok {
		return d
	}
	return s.cache(s.read(p))
}

// cache keeps a queue as read for the rest of the call: one that fails to
// read is one with no items.
func (s *queueStore) cache(d queueDoc, err error) queueDoc {
	if err != nil {
		d.exists = false
	}
	s.docs[d.p.name] = d
	return d
}

// readable reports whether d's items can be read here.
func (d queueDoc) readable() bool { return d.exists && !d.restricted }

// locate is the queue that holds item id, and the item as its line reads:
// its body link is resolved only by a caller that reads the body
// (s.resolved), since that builds the vault index. An id never changes once
// issued, and a project's queue_prefix can change after it issued some, so
// the item is found where it is: the queues whose prefix matches are read
// first, then the rest.
func (s *queueStore) locate(id string) (queueProject, queue.Item, *jsonx.Obj) {
	prefix, _, _ := queue.SplitID(id)
	ordered, hits, item := s.holders(id)
	switch len(hits) {
	case 1:
		return hits[0], item, nil
	case 0:
		// A queue this tool can't read or write (restricted, or a bad
		// queue_prefix) is still named, so the change explains why it fails.
		for _, p := range ordered {
			if p.prefix == prefix && (p.problem != "" || s.cached(p).restricted) {
				return p, item, nil
			}
		}
		if f := s.unknownPrefix(prefix, id); f != nil {
			return queueProject{}, item, f
		}
		return queueProject{}, item, failNext(fmt.Sprintf("no queue holds an item %q", id),
			qcall("action", "list", "all", true, "status", "all", "fields", []string{"id", "project", "text"})+" to find the item's id")
	}
	return queueProject{}, item, ambiguous(hits, "hold an item "+strconv.Quote(id),
		"give one a distinct queue_prefix in its index.md and renumber the other by hand")
}

// holders are the readable queues that hold item id, and the item as the
// first holds it, its body link unresolved. ordered is every queue, those
// whose prefix matches id's first.
func (s *queueStore) holders(id string) (ordered, hits []queueProject, item queue.Item) {
	prefix, _, _ := queue.SplitID(id)
	ordered = slices.Clone(s.projects)
	slices.SortStableFunc(ordered, func(a, b queueProject) int {
		return cmpBool(a.prefix != prefix, b.prefix != prefix)
	})
	for _, p := range ordered {
		d, ok := s.naming(p, id)
		if !ok {
			continue
		}
		if i := d.body.find(id); i >= 0 {
			if len(hits) == 0 {
				item = d.body.items[i].parsed
			}
			hits = append(hits, p)
		}
	}
	return ordered, hits, item
}

// naming is p's queue when it is readable and may hold text naming id. A body
// without the id's text is left unparsed, and uncached for a later read to
// parse.
func (s *queueStore) naming(p queueProject, id string) (queueDoc, bool) {
	d, ok := s.docs[p.name]
	if !ok {
		note, err := s.root.ReadNote(p.rel())
		if err == nil && !strings.Contains(note.Text[note.Offset:], id) {
			return queueDoc{}, false
		}
		d = s.cache(s.doc(p, note, err))
	}
	return d, d.readable()
}

// unknownPrefix is the failure for an id whose prefix no queue uses: it lists
// the prefixes, and names the project's own when the id starts with a project
// name. nil when some queue uses the prefix.
func (s *queueStore) unknownPrefix(prefix, id string) *jsonx.Obj {
	var prefixes []string
	hint := ""
	for _, p := range s.projects {
		if p.prefix == prefix {
			return nil
		}
		if p.prefix == "" {
			continue
		}
		prefixes = append(prefixes, p.prefix)
		if hint == "" && sameProject(p.name, prefix) {
			hint = fmt.Sprintf("; %q is the project name, its prefix is %q", prefix, p.prefix)
		}
	}
	slices.Sort(prefixes)
	prefixes = slices.Compact(prefixes)
	return failNext(fmt.Sprintf("no queue uses the id prefix %q (id %q); the prefixes are %s%s", prefix, id, strings.Join(prefixes, ", "), hint),
		qcall("action", "list", "all", true, "status", "all", "fields", []string{"id", "project", "text"})+" to find the item's id")
}

// cmpBool orders false before true.
func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// allocator is the one way an item filed in p's queue gets its id, for add
// and move alike. It reads every other queue note now, and the func it
// returns takes p's own body as read under p's lock; the id is one past the
// largest n among the ids prefix-n any of them writes or records in its
// last_id. Ids are read from the text, so a line that does not parse, or a
// restricted note, still counts: a new id never repeats one another queue
// issued under the same prefix before a queue_prefix changed. last_id keeps
// the count when a line is deleted by hand.
func (s *queueStore) allocator(p queueProject) func(b *queueBody) string {
	floor := 0
	for _, q := range s.projects {
		if q.name == p.name {
			continue
		}
		if d := s.cached(q); d.exists {
			floor = max(floor, queue.Top(d.body.String(), p.prefix), issuedUnder(d.lastID, p.prefix))
		}
	}
	return func(b *queueBody) string {
		return queueID(p.prefix, max(floor, b.issued, queue.Top(b.String(), p.prefix))+1)
	}
}

func queueID(prefix string, n int) string { return fmt.Sprintf("%s-%d", prefix, n) }

// issuedUnder is the n of a last_id value prefix-n, 0 when it records
// another prefix or none.
func issuedUnder(lastID, prefix string) int {
	if pre, n, ok := queue.SplitID(lastID); ok && pre == prefix {
		return n
	}
	return 0
}

// resolve is the queue a caller names by project, repo or cwd. fallback is
// set when a repo or cwd maps to no project and the backlog stands in; only
// list takes that, since a write filed there would be lost to the repo's
// sessions.
func (s *queueStore) resolve(a QueueArgs) (p queueProject, fallback string, failure *jsonx.Obj) {
	given := 0
	for _, v := range []string{a.Project, a.Repo, a.Cwd} {
		if v != "" {
			given++
		}
	}
	switch {
	case given > 1:
		return p, "", failNext("give one of project, repo or cwd", qcall("action", a.Action, "project", "..."))
	case a.Project != "":
		p, f := s.byProject(a)
		return p, "", f
	case a.Repo != "":
		return s.byRepo(a, []string{a.Repo}, a.Repo, "repo "+strconv.Quote(a.Repo))
	case a.Cwd != "":
		names, _ := repoCandidates(a.Cwd)
		return s.byRepo(a, names, RepoName(a.Cwd), "cwd "+strconv.Quote(a.Cwd))
	}
	return p, "", failNext("name the queue: give project, repo or cwd", qcall("action", a.Action, "cwd", "<the session's working directory>"))
}

// byProject is the project a.Project names: by folder name, then as its slug,
// then by queue prefix (the start of its ids, as "hq" for hq-12), then by a
// repo its index.md lists, each tried across every project before the next.
// A value none matches is refused with the call that names the project it
// most likely meant.
func (s *queueStore) byProject(a QueueArgs) (queueProject, *jsonx.Obj) {
	given := a.Project
	for _, stage := range []struct {
		match func(queueProject) bool
		each  string
	}{
		{func(q queueProject) bool { return q.name == given }, ""},
		{func(q queueProject) bool { return sameProject(q.name, given) }, "are named " + strconv.Quote(given)},
		{func(q queueProject) bool { return strings.EqualFold(q.prefix, given) }, "use queue_prefix " + strconv.Quote(given)},
		{func(q queueProject) bool {
			return slices.ContainsFunc(q.repos, func(r string) bool { return strings.EqualFold(r, given) })
		}, "list repo " + strconv.Quote(given)},
	} {
		var hits []queueProject
		for _, q := range s.projects {
			if stage.match(q) {
				hits = append(hits, q)
			}
		}
		switch {
		case len(hits) == 1 || len(hits) > 1 && stage.each == "":
			return hits[0], nil
		case len(hits) > 1:
			return queueProject{}, ambiguous(hits, stage.each, "give the folder name as project")
		}
	}
	// Each name, prefix and repo stands for its project; the closest wins.
	owner := map[string]string{}
	var names []string
	for _, q := range s.projects {
		for _, n := range append([]string{q.name, q.prefix}, q.repos...) {
			if _, seen := owner[n]; n != "" && !seen {
				owner[n] = q.name
				names = append(names, n)
			}
		}
	}
	meant := owner[closest(given, names, 1)[0]]
	args := callArgs(a)
	return queueProject{}, failNext(fmt.Sprintf("no project, queue prefix or repo is %q; the closest is project %q, and the projects are %s",
		given, meant, pystr.Quoted(projectNames(s.projects))),
		qcall(append(args, "project", meant)...),
		qcall("action", "list", "all", true, "fields", []string{"id", "project"})+" to see the projects that have queues")
}

// callArgs are the arguments of a's call that say which item and what work,
// the start of a step that repeats it.
func callArgs(a QueueArgs) []any {
	args := []any{"action", a.Action}
	if a.ID != "" {
		args = append(args, "id", a.ID)
	}
	if a.Kind != "" {
		args = append(args, "kind", a.Kind)
	}
	if a.Text != nil {
		args = append(args, "text", pystr.Strip(*a.Text))
	}
	return args
}

// byRepo is the project whose repos list holds the first candidate any
// project declares. When none does, list reads the backlog and says so;
// every other action is refused with the call that maps repo.
func (s *queueStore) byRepo(a QueueArgs, candidates []string, repo, what string) (queueProject, string, *jsonx.Obj) {
	for _, repo := range candidates {
		var hits []queueProject
		for _, p := range s.projects {
			if slices.ContainsFunc(p.repos, func(r string) bool { return strings.EqualFold(r, repo) }) {
				hits = append(hits, p)
			}
		}
		switch len(hits) {
		case 0:
			continue
		case 1:
			return hits[0], "", nil
		}
		return queueProject{}, "", ambiguous(hits, "list repo "+strconv.Quote(repo), "keep it in one index.md's repos")
	}
	unmapped := fmt.Sprintf("no project's index.md lists %s under repos", what)
	mapIt := Call("set_frontmatter", "relative_path", path.Join(vault.ProjectsDir, "<project>", "index.md"), "add_repos", []string{repo}) +
		" on the project that owns " + strconv.Quote(repo)
	if a.Action == "list" {
		return s.backlog(), unmapped + "; these are the backlog's items, not this repo's. Map it: " + mapIt, nil
	}
	return queueProject{}, "", failNext(unmapped+"; map it before filing work", mapIt+", then retry",
		qcall("action", a.Action, "project", backlogProject)+" only for work no project owns")
}

// RepoName is the repository cwd belongs to: the nearest folder holding
// .git (its main checkout's folder for a git worktree), or cwd's own folder
// when none is found above it.
func RepoName(cwd string) string {
	names, root := repoCandidates(cwd)
	return names[max(root, 0)]
}

// worktreeMain is the main checkout's folder name a worktree's .git file
// points into (gitdir: <repo>/.git/worktrees/<name>).
func worktreeMain(gitFile []byte) (string, bool) {
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(gitFile)), "gitdir: ")
	if !ok {
		return "", false
	}
	main, _, found := strings.Cut(filepath.ToSlash(gitdir), "/.git/worktrees/")
	return path.Base(main), found
}

// repoCandidates are the repository names cwd may belong to, nearest first:
// each folder from cwd up, and for a git worktree (whose .git is a file
// naming <repo>/.git/worktrees/<name>) its main checkout's folder, so a
// worker's worktree maps to the repository it was cut from. root is the
// index of the nearest checkout's name, -1 when no folder holds .git.
func repoCandidates(cwd string) (names []string, root int) {
	root = -1
	dir := filepath.Clean(cwd)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		git := filepath.Join(dir, ".git")
		raw, err := os.ReadFile(git) //nolint:gosec // a caller's working tree, read only
		if root < 0 && (err == nil || fsx.IsDir(git)) {
			root = len(names)
		}
		if main, ok := worktreeMain(raw); err == nil && ok {
			names = append(names, main)
		}
		names = append(names, filepath.Base(dir))
		parent := filepath.Dir(dir)
		if parent == dir {
			return names, root
		}
		dir = parent
	}
}

// ----- the note ------------------------------------------------------------

// queueBody is a queue note's body, with the item lines parsed.
type queueBody struct {
	*sections.Body
	items    []bodyItem
	unparsed []int // line indexes that start "- [" and do not parse
	links    *noteLinks
	parses   lineParses
	// issued is the n the note's last_id records under its project's
	// prefix, set by change.
	issued int
}

type bodyItem struct {
	at int // line index
	// parsed is the item as its line reads, its body or body link not yet
	// resolved, which needs the vault index. A field other than those two
	// may be read here; the item itself is read through queueBody.item.
	parsed   queue.Item
	resolved bool
}

// lineParses are the lines that start "- [" a call has parsed, by their
// text: a queue is read several times in a call and re-scanned after each
// edit, and each scan parses only the lines it has not seen.
type lineParses map[string]lineParse

type lineParse struct {
	it queue.Item
	ok bool
}

// parse is queue.Parse(line), parsed once per call. Its item's maps and
// slices are shared by every read of the line, so a change builds new ones
// (applyLinks, rewriteDeps).
func (m lineParses) parse(line string) (queue.Item, bool) {
	p, seen := m[line]
	if !seen {
		p.it, p.ok = queue.Parse(line)
		m[line] = p
	}
	return p.it, p.ok
}

func (s *queueStore) parseBody(body string) *queueBody {
	b := &queueBody{Body: sections.NewBody(body), links: s.links, parses: s.parses}
	b.scan()
	return b
}

// item is the i-th item, its body resolved from its link or its link from
// its body on first read, so a call that reads one item builds no index for
// the rest.
func (b *queueBody) item(i int) queue.Item {
	if x := &b.items[i]; !x.resolved {
		b.links.resolve(&x.parsed)
		x.resolved = true
	}
	return b.items[i].parsed
}

func (b *queueBody) scan() {
	b.items, b.unparsed = nil, nil
	for i, l := range b.Lines {
		if !strings.HasPrefix(l, "- [") {
			continue
		}
		if it, ok := b.parses.parse(l); ok {
			b.items = append(b.items, bodyItem{at: i, parsed: it})
		} else {
			b.unparsed = append(b.unparsed, i)
		}
	}
}

// noteLinks maps a body's doc_id to the note name its link writes, and back,
// from the vault index, which it reads only once an item has a body.
type noteLinks struct {
	load         func() *vault.Index
	names, byKey map[string]string
}

func newNoteLinks(load func() *vault.Index) *noteLinks { return &noteLinks{load: load} }

// build names each indexed doc by its file name without .md, as Obsidian
// resolves a link, or by its vault path without .md where another doc
// shares that file name.
func (l *noteLinks) build() {
	if l.names != nil {
		return
	}
	l.names, l.byKey = map[string]string{}, map[string]string{}
	docs := l.load().Docs
	count := map[string]int{}
	for _, d := range docs {
		count[path.Base(noteKey(d.RelativePath))]++
	}
	for _, d := range docs {
		key := noteKey(d.RelativePath)
		name := path.Base(key)
		if count[name] > 1 {
			name = key
		} else {
			l.byKey[name] = d.DocID
		}
		l.byKey[key] = d.DocID
		if queue.ValidBodyLink(name) {
			l.names[d.DocID] = name
		}
	}
}

func noteKey(rel string) string { return strings.TrimSuffix(filepath.ToSlash(rel), ".md") }

// name is the note name a link to docID writes, or "" when it has none.
func (l *noteLinks) name(docID string) string {
	if docID == "" {
		return ""
	}
	l.build()
	return l.names[docID]
}

// resolved is it with its body resolved from its link, or its link from its
// body.
func (s *queueStore) resolved(it queue.Item) queue.Item {
	s.links.resolve(&it)
	return it
}

// resolve fills it's body from its link, or its link from its body, so a
// line with either reads back the doc_id and writes the link. A link to no
// indexed doc stays as written and carries no body.
func (l *noteLinks) resolve(it *queue.Item) {
	switch {
	case it.BodyLink != "":
		l.build()
		it.Body = l.byKey[it.BodyLink]
	case it.Body != "":
		it.BodyLink = l.name(it.Body)
	}
}

func (b *queueBody) find(id string) int {
	return slices.IndexFunc(b.items, func(x bodyItem) bool { return x.parsed.ID == id })
}

// appendTo adds line at the end of the ## section, creating the section at
// the end of the body when it is missing.
func (b *queueBody) appendTo(section, line string) {
	b.AppendTo(queueLevel, section, line)
	b.scan()
}

// remove deletes the line at, and a blank line it leaves doubled.
func (b *queueBody) remove(at int) {
	b.Remove(at)
	b.scan()
}

// put writes it back over its line, moving it to the section its status
// belongs in when it sits elsewhere (a box ticked in Obsidian stays under
// ## Open until the queue next writes it).
func (b *queueBody) put(i int, it queue.Item) {
	at := b.items[i].at
	line := queue.Format(it)
	section := queueOpen
	if queue.Done(it.Status) {
		section = queueClosed
	}
	if b.sectionOf(at) == section {
		b.Lines[at] = line
		b.scan()
		return
	}
	b.remove(at)
	b.appendTo(section, line)
}

// writable refuses a write to a note holding an item-shaped line under
// ## Open or ## Closed that does not parse: writing past it would count ids
// from items it cannot see.
func (b *queueBody) writable(rel string) *jsonx.Obj {
	for _, at := range b.unparsed {
		if s := b.queueSection(at); !queue.ItemShaped(b.Lines[at]) || s != queueOpen && s != queueClosed {
			continue
		}
		return failNext(fmt.Sprintf("%s: the item line %q does not parse; nothing was written", rel, b.Lines[at]),
			"fix or remove the line in the note, then retry")
	}
	return nil
}

// duplicateID is the first id written as an id field on more than one item
// line, or "".
func (b *queueBody) duplicateID() string {
	seen := map[string]bool{}
	for _, l := range b.Lines {
		if !queue.ItemShaped(l) {
			continue
		}
		for _, id := range queue.IDsIn(l) {
			if seen[id] {
				return id
			}
			seen[id] = true
		}
	}
	return ""
}

// queueSection is the text of the ## heading whose section holds line at,
// through any deeper headings, or "".
func (b *queueBody) queueSection(at int) string {
	out := ""
	for _, h := range b.Headings() {
		if h.Line >= at {
			break
		}
		switch {
		case h.Level == queueLevel:
			out = h.Text
		case h.Level < queueLevel:
			out = ""
		}
	}
	return out
}

// sectionOf is the text of the ## heading line at sits directly under, or "".
func (b *queueBody) sectionOf(at int) string {
	if h, ok := b.Under(at); ok && h.Level == queueLevel {
		return h.Text
	}
	return ""
}

// queueDoc is one queue as read from disk.
type queueDoc struct {
	p          queueProject
	exists     bool
	restricted bool
	body       *queueBody
	lastID     string // the note's last_id as written
}

func (s *queueStore) read(p queueProject) (queueDoc, error) {
	note, err := s.root.ReadNote(p.rel())
	return s.doc(p, note, err)
}

// doc is p's queue from its note as read, or the read's error.
func (s *queueStore) doc(p queueProject, note frontmatter.Note, err error) (queueDoc, error) {
	d := queueDoc{p: p, body: s.parseBody("")}
	if os.IsNotExist(err) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	d.exists = true
	d.lastID = note.FM.Text(schema.QueueLastIDField)
	if note.FM != nil {
		sens, _ := note.FM.Get("sensitivity")
		d.restricted = !gate.Releasable(gate.Parse(pystr.Str(sens)))
	}
	d.body = s.parseBody(note.Text[note.Offset:])
	return d, nil
}

// readWritable reads p's queue for a change: a failure when it can't be read
// or is restricted.
func (s *queueStore) readWritable(p queueProject) (queueDoc, *jsonx.Obj) {
	if p.problem != "" {
		return queueDoc{}, jsonx.Fail(p.problem)
	}
	d, err := s.read(p)
	if err != nil {
		return d, jsonx.Fail("read failed: " + err.Error())
	}
	if d.restricted {
		return d, failNext(p.docID()+" is restricted; the queue tool does not read or write restricted notes",
			Call("read_doc", "doc_id", p.docID(), "include_restricted", true)+" from the main session, only if the user needs it")
	}
	return d, nil
}

// change rewrites p's queue under its lock. edit gets the body as it is on
// disk at that moment, with the note's last_id read into it, and may run
// more than once; it returns a failure, or nil once it has changed the body.
// A note this binary does not fully read is refused before edit runs, a
// body that would carry an id twice is refused after. A changed body whose
// largest id under p's prefix passes last_id raises last_id to it in the
// same write.
func (s *queueStore) change(p queueProject, edit func(b *queueBody) *jsonx.Obj) *jsonx.Obj {
	out := write.EditNoteUnindexed(s.v.Loader, p.rel(), s.v.Profile, func(fm *jsonx.Obj, body, _ string) (string, []write.HeadField, *jsonx.Obj) {
		b := s.parseBody(body)
		b.issued = issuedUnder(fm.Text(schema.QueueLastIDField), p.prefix)
		if f := b.writable(p.rel()); f != nil {
			return "", nil, f
		}
		if f := edit(b); f != nil {
			return "", nil, f
		}
		if id := b.duplicateID(); id != "" {
			return "", nil, duplicateFailure(p.rel(), id)
		}
		text := b.String()
		var head []write.HeadField
		if top := queue.Top(text, p.prefix); text != body && top > b.issued {
			head = append(head, write.HeadField{Key: schema.QueueLastIDField, Value: queueID(p.prefix, top)})
		}
		return text, head, nil
	})
	if !out.Failed() {
		return nil
	}
	return guide(out, func(msg string) []string {
		switch {
		case contended(msg):
			return []string{"the same queue call again" + contendedWhy}
		case s.v.outsideWritable(p.rel()):
			return []string{qcall("action", "list", "project", p.name) + " to read it; notes in read-only folders are not edited here"}
		case strings.HasPrefix(msg, "frontmatter does not validate"):
			return []string{p.repairCall(msg) + " to repair the queue note, then retry"}
		case strings.Contains(msg, "set_frontmatter"):
			return []string{Call("set_frontmatter", "relative_path", p.rel()) + " with the fields the error names, then retry"}
		}
		return []string{qcall("action", "list", "project", p.name, "status", "all") + " to see the queue as it is now, then retry"}
	})
}

// duplicateFailure refuses a write to rel whose body carries id on more
// than one item line.
func duplicateFailure(rel, id string) *jsonx.Obj {
	return failNext(fmt.Sprintf("%s would carry id %q on more than one item line; an id never repeats, so nothing was written", rel, id),
		"give one of those lines a new id by hand in the note, then retry; "+
			qcall("action", "list", "all", true, "status", "all", "fields", []string{"id", "project", "text"})+" shows the ids in use")
}

// repairCall is the set_frontmatter call that gives p's queue note the
// fields a queue note carries: its doc_type and system always, and each
// required field msg reports missing.
func (p queueProject) repairCall(msg string) string {
	args := []any{"relative_path", p.rel(), "doc_type", schema.QueueDocType, "system", p.name}
	for _, f := range []struct{ name, value string }{
		{"doc_id", p.docID()}, {"title", queueTitle(p.name)}, {"status", "active"},
	} {
		if strings.Contains(msg, "missing required field: "+f.name) {
			args = append(args, f.name, f.value)
		}
	}
	return Call("set_frontmatter", args...)
}

// queueTitle is the title a project's queue note (or the backlog's) is
// created with, and the one a folder rename carries over.
func queueTitle(name string) string {
	if name == backlogProject {
		return "Backlog Queue"
	}
	return name + " Queue"
}

// create makes p's queue note through the doc create path, with only the
// fields the profile requires of a queue note and no H1.
func (s *queueStore) create(p queueProject) *jsonx.Obj {
	c := write.With("doc_id", p.docID(), "title", queueTitle(p.name), "doc_type", schema.QueueDocType, "system", p.name)
	r := write.CreateNote(s.v.Loader, p.rel(), "## "+queueOpen+"\n\n## "+queueClosed+"\n", c, s.v.Profile)
	return guide(r, s.v.createSteps(p.rel(), c))
}

// ----- items ---------------------------------------------------------------

func itemObj(it queue.Item, project string) *jsonx.Obj { return listedItemObj(it, project, nil) }

// listedItemObj is itemObj with blocked_by_status after blocked_by when
// blockerStatus is given.
func listedItemObj(it queue.Item, project string, blockerStatus func(string) string) *jsonx.Obj {
	var owner any
	if it.Owner != "" {
		owner = it.Owner
	}
	links := jsonx.New()
	for _, k := range queue.LinkKeys {
		if v := it.Links[k]; v != "" {
			links.Set(k, v)
		}
	}
	o := jsonx.New("id", it.ID, "project", project, "kind", it.Kind, "status", it.Status, "owner", owner, "text", it.Text, "links", links)
	if len(it.BlockedBy) > 0 {
		o.Set("blocked_by", slices.Clone(it.BlockedBy))
		if blockerStatus != nil {
			st := make([]*jsonx.Obj, 0, len(it.BlockedBy))
			for _, b := range it.BlockedBy {
				st = append(st, jsonx.New("id", b, "status", blockerStatus(b)))
			}
			o.Set("blocked_by_status", st)
		}
	}
	for _, f := range [][2]string{{"body", it.Body}, {"agent", it.Agent}, {"origin", it.Origin}} {
		if f[1] != "" {
			o.Set(f[0], f[1])
		}
	}
	if len(it.Repos) > 0 {
		o.Set("repos", slices.Clone(it.Repos))
	}
	if it.Base != "" {
		o.Set("base", it.Base)
	}
	if it.Transcript != "" {
		o.Set("transcript", it.Transcript)
	}
	if it.Created != "" {
		o.Set("created", it.Created)
	}
	if it.Priority != "" {
		o.Set("priority", it.Priority)
	}
	if it.Resolution != "" {
		o.Set("resolution", it.Resolution)
	}
	return o
}

// originRepo is the repository an origin argument names: a value with a path
// separator, or "." or "..", is a working directory, resolved as cwd is.
func originRepo(s string) string {
	s = pystr.Strip(s)
	if strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
		return RepoName(s)
	}
	return s
}

// owner normalizes an owner argument: "" and "-" are nobody.
func owner(s string) string {
	s = pystr.Strip(s)
	if s == queue.Unowned {
		return ""
	}
	return s
}

// checkInput refuses arguments that could never make a valid line, before
// anything is read.
func checkInput(a QueueArgs) error {
	if a.Owner != nil {
		if o := owner(*a.Owner); o != "" && !queue.ValidOwner(o) {
			return fmt.Errorf("owner %q must be %s", o, queue.OwnerRule)
		}
	}
	for k, v := range a.Links {
		if !slices.Contains(queue.LinkKeys, k) {
			return fmt.Errorf("links: %q is not one of %s", k, strings.Join(queue.LinkKeys, ", "))
		}
		if v != "" && !queue.ValidToken(v) {
			return fmt.Errorf("links.%s %q must be %s", k, v, queue.TokenRule)
		}
	}
	for _, ref := range a.BlockedBy {
		if _, _, ok := queue.SplitID(ref); !ok {
			return fmt.Errorf("blocked_by %q is not an item id such as example-3", ref)
		}
	}
	for _, r := range commaList(a.Repos) {
		if !queue.ValidRepo(r) {
			return fmt.Errorf("repos %q must each be a repository name, %s, without @", r, queue.TokenRule)
		}
	}
	if a.Base != nil && a.Action != "list" {
		if b := pystr.Strip(*a.Base); b != "" && !queue.ValidToken(b) {
			return fmt.Errorf("base %q must be a branch name, %s", b, queue.TokenRule)
		}
	}
	if a.Transcript != nil && a.Action != "list" {
		if t := pystr.Strip(*a.Transcript); t != "" && (!queue.ValidPath(t) || !strings.HasPrefix(t, "/")) {
			return fmt.Errorf("transcript %q must be an absolute path, %s", t, queue.PathRule)
		}
	}
	if o := originRepo(a.Origin); o != "" && !queue.ValidToken(o) {
		return fmt.Errorf("origin %q must be a repository name, %s, or a working directory", o, queue.TokenRule)
	}
	if a.Text != nil && a.Action != "list" {
		if err := queue.OneLine("text", pystr.Strip(*a.Text)); err != nil {
			return err
		}
	}
	return checkPriority(a.Priority)
}

// checkPriority refuses a given priority that is neither a level nor "".
func checkPriority(given *string) error {
	if given == nil {
		return nil
	}
	if err := queue.CheckPriority(pystr.Strip(*given)); err != nil {
		return fmt.Errorf("%w, or \"\" for none", err)
	}
	return nil
}

// applyLinks sets or, for "", removes each given link, into a new map so the
// parsed line's map is never changed.
func applyLinks(it *queue.Item, links map[string]string) {
	if links == nil {
		return
	}
	next := map[string]string{}
	maps.Copy(next, it.Links)
	for k, v := range links {
		if v == "" {
			delete(next, k)
		} else {
			next[k] = v
		}
	}
	it.Links = nil
	if len(next) > 0 {
		it.Links = next
	}
}

// commaList flattens the repos argument, whose entries may be comma lists.
func commaList(given []string) []string {
	var out []string
	for _, g := range given {
		for _, r := range queue.SplitList(g) {
			if r != "" && !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out
}

// checkBody refuses a body that names no doc, in p's queue, with retry the
// call to make once it is fixed. A body that cannot be a doc_id (more than
// one word) is the detail itself, so the step writes it into a doc of its
// own first.
func (s *queueStore) checkBody(a QueueArgs, p queueProject, retry ...any) *jsonx.Obj {
	if a.Body == nil {
		return nil
	}
	body := pystr.Strip(*a.Body)
	if body == "" {
		return nil
	}
	if !queue.ValidToken(body) {
		name := "<title>"
		if a.Text != nil {
			if words := strings.Fields(pystr.Strip(*a.Text)); len(words) > 0 {
				name = sections.Slugify(strings.Join(words[:min(len(words), 6)], " "))
			}
		}
		return failNext("body takes the doc_id of a doc holding the item's detail, not the detail itself; a doc_id is "+queue.TokenRule,
			Call("write_doc", "action", "create", "relative_path", path.Join(p.dir, name+".md"), "body", body)+
				" to hold the detail, then "+qcall(append(retry, "body", "<its doc_id>")...))
	}
	if errs := s.v.Profile.DocRefProblems("body", body, s.v.Loader.Index(false).Has); len(errs) > 0 {
		return failNext(strings.Join(errs, "; "), qcall(retry...)+" with what the error names fixed")
	}
	return nil
}

// setBody applies a given body to it, written as a link to its note; ""
// removes it.
func (s *queueStore) setBody(it *queue.Item, a QueueArgs) {
	if a.Body != nil {
		it.Body = pystr.Strip(*a.Body)
		it.BodyLink = s.links.name(it.Body)
	}
}

// ----- actions -------------------------------------------------------------

func (s *queueStore) add(a QueueArgs) *jsonx.Obj {
	retry := func(why string) string { return qcall("action", "add", "kind", "next", "text", "...") + " " + why }
	if !slices.Contains(queue.Kinds, a.Kind) {
		return failNext(fmt.Sprintf("add needs kind: one of %s", strings.Join(queue.Kinds, ", ")), retry("with kind set"))
	}
	if a.Text == nil {
		return failNext("add needs text: one line saying what the work is", retry("with text set"))
	}
	if a.Agent != "" && !queue.ValidToken(a.Agent) {
		return failNext("agent "+strconv.Quote(a.Agent)+" must be "+queue.TokenRule, retry("with the agent id as one word"))
	}
	if err := checkInput(a); err != nil {
		return failNext(err.Error(), retry("with what the error names fixed"))
	}
	p, _, f := s.resolve(a)
	if f != nil {
		return f
	}
	d, f := s.readWritable(p)
	if f != nil {
		return f
	}
	if f := s.checkBody(a, p, append(callArgs(a), "project", p.name)...); f != nil {
		return f
	}
	created := false
	if !d.exists {
		if r := s.create(p); r.Failed() {
			// A concurrent first add may have created it; anything else stands.
			if again, err := s.read(p); err != nil || !again.exists {
				return r
			}
		} else {
			created = true
		}
	}
	var item queue.Item
	existing := false
	nextID := s.allocator(p)
	if f := s.change(p, func(b *queueBody) *jsonx.Obj {
		existing = false
		if i := filed(b, a); i >= 0 {
			item, existing = b.item(i), true
			return nil
		}
		item = queue.Item{ID: nextID(b), Kind: a.Kind, Status: "open",
			Text: pystr.Strip(*a.Text), BlockedBy: a.BlockedBy, Agent: a.Agent, Origin: originRepo(a.Origin),
			Repos: commaList(a.Repos), Created: clock.TodayISO()}
		if a.Base != nil {
			item.Base = pystr.Strip(*a.Base)
		}
		if a.Transcript != nil {
			item.Transcript = pystr.Strip(*a.Transcript)
		}
		if a.Priority != nil {
			item.Priority = pystr.Strip(*a.Priority)
		}
		if a.Owner != nil {
			item.Owner = owner(*a.Owner)
		}
		applyLinks(&item, a.Links)
		s.setBody(&item, a)
		if err := item.Validate(); err != nil {
			return failNext(err.Error(), retry("with what the error names fixed"))
		}
		b.appendTo(queueOpen, queue.Format(item))
		return nil
	}); f != nil {
		return f
	}
	out := jsonx.New("ok", true, "id", item.ID, "project", p.name, "doc_id", p.docID(), "relative_path", p.rel(), "item", itemObj(item, p.name))
	if created {
		out.Set("created_queue", true)
	}
	if existing {
		out.Set("no_op", true)
	}
	return out
}

// filed is the index in b of the open item an add repeats, -1 when there is
// none. A relaunched worker files its goal again, and the item its agent
// holds with that text answers. Any other add is answered by an open item of
// its kind whose text is the same work (sameWork), when it is the add's
// agent's or the add names none: an item with no agent, or another's, is
// not one a worker can take as its own.
func filed(b *queueBody, a QueueArgs) int {
	text := pystr.Strip(*a.Text)
	for i, x := range b.items {
		it := x.parsed
		if queue.Done(it.Status) {
			continue
		}
		mine := a.Agent != "" && it.Agent == a.Agent
		if mine && it.Text == text || it.Kind == a.Kind && (mine || a.Agent == "") && sameWork(it.Text, text) {
			return i
		}
	}
	return -1
}

// sameWork says two item texts name the same work: their words, lowercased,
// differ in at most one in five of all the words either uses, and in none
// holding a digit, since a number (a line, a count, an id) is what tells two
// otherwise alike items apart. Case, punctuation and word order count for
// nothing. The bound is strict on purpose: answering a new add with an item
// that is other work loses the work, while a missed duplicate costs a merge.
func sameWork(a, b string) bool {
	x, y := search.Tokenize(a), search.Tokenize(b)
	shared := search.Intersect(x, y)
	all := len(x) + len(y) - shared
	if all == 0 || (all-shared)*5 > all {
		return false
	}
	for _, pair := range [][2]search.Set{{x, y}, {y, x}} {
		for w := range pair[0] {
			if _, both := pair[1][w]; !both && strings.ContainsAny(w, "0123456789") {
				return false
			}
		}
	}
	return true
}

// target is the item a set or close names, by id or by agent.
func (s *queueStore) target(a QueueArgs) (queueProject, string, *jsonx.Obj) {
	findIt := qcall("action", "list", "all", true, "fields", []string{"id", "project", "text", "agent"}) + " to find the item's id"
	// set with both names the item by id and writes the agent onto it.
	if (a.ID == "") == (a.Agent == "") && (a.Action != "set" || a.ID == "") {
		return queueProject{}, "", failNext(a.Action+" names one item: give id, or agent for a worker's item", findIt)
	}
	if a.ID != "" {
		if _, _, ok := queue.SplitID(a.ID); !ok {
			msg := fmt.Sprintf("id %q is not <prefix>-<number>, such as example-3", a.ID)
			if strings.ContainsAny(a.ID, " \t\n") {
				msg += "; pass one id per call, not several joined"
				if a.Action == "close" {
					msg += ", or close several as items"
				}
			}
			return queueProject{}, "", failNext(msg, findIt)
		}
		p, _, f := s.locate(a.ID)
		return p, a.ID, f
	}
	type hit struct {
		p  queueProject
		id string
	}
	var open []hit
	closedID := ""
	for _, p := range s.projects {
		d := s.cached(p)
		if !d.readable() {
			continue
		}
		for _, x := range d.body.items {
			x := x.parsed
			if x.Agent != a.Agent {
				continue
			}
			if queue.Done(x.Status) {
				closedID = x.ID
				continue
			}
			open = append(open, hit{p, x.ID})
		}
	}
	switch len(open) {
	case 1:
		return open[0].p, open[0].id, nil
	case 0:
		msg := "no open item carries agent " + strconv.Quote(a.Agent)
		if closedID != "" {
			msg += "; " + closedID + " does, and it is done"
		}
		return queueProject{}, "", failNext(msg, qcall("action", "add", "kind", "delegated", "agent", a.Agent, "text", "...")+" to track the worker first")
	}
	var ids []string
	for _, h := range open {
		ids = append(ids, h.id)
	}
	return queueProject{}, "", failNext(fmt.Sprintf("agent %q carries %s; give id instead", a.Agent, pystr.Quoted(ids)),
		qcall("action", a.Action, "id", ids[0]))
}

// edit runs fn on the item id in p's queue under the lock; fn changes the
// item it is given and returns a failure, or nil. The result carries the
// item as written, or no_op when fn left it as it was.
func (s *queueStore) edit(p queueProject, id string, a QueueArgs, fn func(it *queue.Item) *jsonx.Obj) *jsonx.Obj {
	if _, f := s.readWritable(p); f != nil {
		return f
	}
	var item queue.Item
	noOp := false
	if f := s.change(p, func(b *queueBody) *jsonx.Obj {
		noOp = false
		i := b.find(id)
		if i < 0 {
			return failNext(fmt.Sprintf("no item %q in %s", id, p.rel()),
				qcall("action", "list", "project", p.name, "status", "all", "fields", []string{"id", "status", "text"})+" to see its ids")
		}
		it := b.item(i)
		if a.ID == "" && a.Agent != "" && it.Agent != a.Agent {
			return failNext(fmt.Sprintf("%s no longer carries agent %q", id, a.Agent), qcall("action", a.Action, "id", id))
		}
		before := queue.Format(it)
		if f := fn(&it); f != nil {
			return f
		}
		if err := it.Validate(); err != nil {
			return failNext(err.Error(), qcall("action", a.Action, "id", id)+" with what the error names fixed")
		}
		item = it
		if queue.Format(it) == before {
			noOp = true
			return nil
		}
		b.put(i, it)
		return nil
	}); f != nil {
		return f
	}
	out := jsonx.New("ok", true, "id", item.ID, "project", p.name, "item", itemObj(item, p.name))
	if noOp {
		out.Set("no_op", true)
	}
	return out
}

func (s *queueStore) set(a QueueArgs) *jsonx.Obj {
	if err := checkInput(a); err != nil {
		return failNext(err.Error(), qcall("action", "set", "id", a.ID)+" with what the error names fixed")
	}
	if a.Status != "" && !slices.Contains(queue.Statuses, a.Status) {
		return failNext(fmt.Sprintf("status %q is not one of %s", a.Status, strings.Join(queue.Statuses, ", ")),
			qcall("action", "set", "id", a.ID, "status", "open"))
	}
	if queue.Done(a.Status) {
		return failNext("an item closes with its resolution", qcall("action", "close", "id", a.ID, "status", a.Status, "resolution", "..."))
	}
	if a.Release && (a.Claim || a.Owner != nil || a.Status != "" || a.Kind != "") {
		return failNext("release hands the item back on its own; give no claim, owner, status or kind with it",
			qcall("action", "set", "id", a.ID, "release", true))
	}
	if a.Claim && (a.Owner == nil || owner(*a.Owner) == "") {
		return failNext("claim needs owner: who takes the item", qcall("action", "set", "id", a.ID, "claim", true, "owner", "..."))
	}
	if a.ID != "" && a.Agent != "" && !queue.ValidToken(a.Agent) {
		return failNext("agent "+strconv.Quote(a.Agent)+" must be "+queue.TokenRule, qcall("action", "set", "id", a.ID, "agent", "...")+" with the agent id as one word")
	}
	if a.Kind != "" && !slices.Contains(queue.Kinds, a.Kind) {
		return failNext(fmt.Sprintf("kind %q is not one of %s", a.Kind, strings.Join(queue.Kinds, ", ")), qcall("action", "set", "id", a.ID, "kind", "delegated"))
	}
	p, id, f := s.target(a)
	if f != nil {
		return f
	}
	if f := s.checkBody(a, p, "action", "set", "id", id); f != nil {
		return f
	}
	held := ""
	return warnHeld(s.edit(p, id, a, func(it *queue.Item) *jsonx.Obj {
		held = holder(*it, a.Agent)
		if a.Resolution != "" {
			if !queue.Done(it.Status) {
				return failNext(fmt.Sprintf("%s is %s; a resolution is recorded by close, and corrected by set only on a closed or dropped item", id, it.Status),
					qcall("action", "close", "id", id, "resolution", "..."))
			}
			if a.Claim || a.Release || a.Status != "" || a.Agent != "" || a.Kind != "" {
				return failNext(fmt.Sprintf("%s is %s; set corrects its resolution and takes no status, claim, release, agent or kind with it", id, it.Status),
					qcall("action", "set", "id", id, "resolution", a.Resolution))
			}
			resolution := pystr.Strip(a.Resolution)
			if err := queue.OneLine("resolution", resolution); err != nil {
				return failNext(err.Error(), qcall("action", "set", "id", id, "resolution", "example-repo@abc1234"))
			}
			if f := s.handOff(*it, resolution); f != nil {
				return f
			}
			it.Resolution = resolution
		}
		if queue.Done(it.Status) && (a.Claim || a.Status != "" || a.Kind != "" && a.Kind != it.Kind) {
			return failNext(fmt.Sprintf("%s is %s; a done item is not reopened or claimed", id, it.Status),
				qcall("action", "add", "kind", "next", "text", "...")+" to file the work as a new item")
		}
		if a.Claim {
			pick := qcall("action", "list", "project", p.name, "ready", true, "owner", queue.Unowned) + " to pick unowned work"
			switch {
			case it.Agent != "" && it.Agent != a.Agent:
				return failNext(fmt.Sprintf("%s is held by agent %s", id, it.Agent), pick).Set("agent", it.Agent)
			case it.Kind == "decision" && a.Kind == "delegated" && it.Owner != "" && it.Owner != decisionClaimer:
				return failNext(fmt.Sprintf("%s is owned by %s; only a decision the coordinating session (%s) owns or nobody owns is claimed", id, it.Owner, decisionClaimer), pick).Set("owner", it.Owner)
			case it.Kind == "decision" && a.Kind == "delegated":
				// The coordinating session's own decision passes to the worker that takes it.
			case it.Owner != "" && it.Owner != owner(*a.Owner):
				return failNext(fmt.Sprintf("%s is owned by %s", id, it.Owner), pick).Set("owner", it.Owner)
			}
			it.Status = "open"
		}
		if a.Release {
			switch {
			case queue.Done(it.Status):
				return failNext(fmt.Sprintf("%s is %s; only a held item is released", id, it.Status),
					qcall("action", "list", "project", p.name, "status", "all", "fields", []string{"id", "status", "agent"}))
			case a.ID != "" && a.Agent != "" && it.Agent != a.Agent:
				by := "nobody"
				if it.Agent != "" {
					by = "agent " + it.Agent
				}
				return failNext(fmt.Sprintf("%s is held by %s, not agent %q", id, by, a.Agent),
					qcall("action", "set", "id", id, "release", true)+" to release it from whoever holds it").Set("agent", it.Agent)
			}
			it.Agent, it.Owner, it.Status = "", "", "open"
			if it.Kind == "delegated" {
				it.Kind = "next"
			}
		}
		if a.Kind != "" && a.Kind != it.Kind {
			// A decision reaches a worker only through a claim, which checks
			// who owns it; next, follow-up and decision move among themselves
			// keeping owner, agent and status.
			if a.Kind == "delegated" && it.Kind == "decision" && !a.Claim {
				return failNext(fmt.Sprintf("%s is a decision; it becomes delegated only with claim, which checks who owns it", id),
					qcall("action", "set", "id", id, "claim", true, "owner", "...", "kind", "delegated"))
			}
			// Leaving delegated hands the item back from its worker, as release does.
			if it.Kind == "delegated" {
				it.Agent, it.Owner, it.Status = "", "", "open"
			}
			it.Kind = a.Kind
		}
		if a.ID != "" && a.Agent != "" && !a.Release {
			it.Agent = a.Agent
		}
		if a.Owner != nil {
			it.Owner = owner(*a.Owner)
		}
		if a.Text != nil {
			it.Text = pystr.Strip(*a.Text)
		}
		applyLinks(it, a.Links)
		s.setBody(it, a)
		if a.HasBlockedBy {
			it.BlockedBy = a.BlockedBy
		}
		if a.HasRepos {
			it.Repos = commaList(a.Repos)
		}
		if a.Base != nil {
			it.Base = pystr.Strip(*a.Base)
		}
		if a.Transcript != nil {
			it.Transcript = pystr.Strip(*a.Transcript)
		}
		if a.Priority != nil {
			it.Priority = pystr.Strip(*a.Priority)
		}
		if a.Status != "" {
			if a.Status == "returned" && it.Kind != "delegated" {
				return failNext(fmt.Sprintf("only a delegated item is returned; %s is %s", id, it.Kind),
					qcall("action", "set", "id", id, "status", "open"))
			}
			it.Status = a.Status
		}
		return nil
	}), &held)
}

// QueueClose is one item of a close over several: its id, and its own
// resolution and status, each the call's when left empty.
type QueueClose struct{ ID, Resolution, Status string }

// closeArgs checks a close's status and resolution before anything is read,
// and gives the status it closes with (closed by default).
func closeArgs(id, status, resolution string, partial bool) (string, *jsonx.Obj) {
	if err := queue.OneLine("resolution", resolution); err != nil {
		return "", failNext("close needs resolution: one line such as repo@sha, a PR, a doc id, or why it was dropped; on the CLI: queue close "+
			cmp.Or(id, "<id>")+" --resolution 'example-repo@abc1234'",
			qcall("action", "close", "id", id, "resolution", "example-repo@abc1234"))
	}
	given := status
	status = cmp.Or(status, "closed")
	if !queue.Done(status) {
		return "", failNext(fmt.Sprintf("close takes status closed or dropped, not %q", given),
			qcall("action", "close", "id", id, "status", "dropped", "resolution", "..."))
	}
	if partial {
		if status != "closed" {
			return "", failNext("partial records landings; drop the item with status=dropped and no partial",
				qcall("action", "close", "id", id, "status", "dropped", "resolution", "..."))
		}
		if _, ok := queue.Landings(resolution); !ok {
			return "", failNext("partial takes the landed repos as repo@sha, comma-separated",
				qcall("action", "close", "id", id, "partial", true, "resolution", "example-repo@abc1234"))
		}
	}
	return status, nil
}

func (s *queueStore) close(a QueueArgs) *jsonx.Obj {
	if a.Items != nil {
		return s.closeMany(a)
	}
	resolution := pystr.Strip(a.Resolution)
	status, f := closeArgs(a.ID, a.Status, resolution, a.Partial)
	if f != nil {
		return f
	}
	if err := checkInput(a); err != nil {
		return failNext(err.Error(), qcall("action", "close", "id", a.ID)+" with what the error names fixed")
	}
	p, id, f := s.target(a)
	if f != nil {
		return f
	}
	held := ""
	return s.warnNamed(warnHeld(s.edit(p, id, a, func(it *queue.Item) *jsonx.Obj {
		held = holder(*it, a.Agent)
		return s.closeItem(it, status, resolution, a.Partial, a.Links)
	}), &held))
}

// closeItem closes it with status and resolution, or refuses why it can't:
// an item with repos lands them. A done item asked for the status it has is
// left as it is, its resolution standing, since a second close of finished
// work (two sessions landing it, a retried batch) is not a conflict; a
// partial close of one still needs its landing recorded, and a done item
// with no resolution (a box ticked in Obsidian) takes the first it is given.
// A resolution that hands the work to an open item is refused (handOff).
func (s *queueStore) closeItem(it *queue.Item, status, resolution string, partial bool, links map[string]string) *jsonx.Obj {
	id := it.ID
	if !queue.Done(it.Status) || it.Resolution == "" {
		if f := s.handOff(*it, resolution); f != nil {
			return f
		}
	}
	if len(it.Repos) > 0 && !queue.Done(it.Status) {
		applyLinks(it, links)
		return land(it, status, resolution, partial)
	}
	if partial && len(it.Repos) == 0 {
		return failNext(id+" lists no repos; partial is for one worker's item spanning several",
			qcall("action", "close", "id", id, "resolution", resolution))
	}
	if queue.Done(it.Status) && it.Resolution != "" {
		if it.Status == status && (!partial || recorded(it.Resolution, resolution)) {
			return nil
		}
		return failNext(fmt.Sprintf("%s is already %s → %s", id, it.Status, it.Resolution),
			qcall("action", "add", "kind", "next", "text", "...")+" to file the work as a new item")
	}
	applyLinks(it, links)
	it.Status, it.Resolution = status, resolution
	return nil
}

// closeMany closes each of a.Items with its own resolution and status, every
// change to one queue in one locked rewrite. Each item gets its own result,
// so one refused item leaves the others closed.
func (s *queueStore) closeMany(a QueueArgs) *jsonx.Obj {
	example := []*jsonx.Obj{jsonx.New("id", "example-3", "resolution", "example-repo@abc1234"),
		jsonx.New("id", "example-4", "status", "dropped", "resolution", "not needed: the plan changed")}
	if a.ID != "" || a.Agent != "" || a.Partial || a.Links != nil {
		return failNext("items closes each item by its id; give no id, agent, partial or links with it",
			qcall("action", "close", "items", example))
	}
	if len(a.Items) == 0 {
		return failNext("items: give at least one item to close", qcall("action", "close", "items", example))
	}
	type job struct {
		at                     int
		id, status, resolution string
	}
	results := make([]*jsonx.Obj, len(a.Items))
	var order []queueProject
	jobs := map[string][]job{}
	for i, c := range a.Items {
		id := pystr.Strip(c.ID)
		resolution := pystr.Strip(cmp.Or(c.Resolution, a.Resolution))
		status, f := closeArgs(id, cmp.Or(c.Status, a.Status), resolution, false)
		if f == nil {
			if _, _, ok := queue.SplitID(id); !ok {
				f = failNext(fmt.Sprintf("id %q is not <prefix>-<number>, such as example-3", id),
					qcall("action", "list", "all", true, "contains", id, "fields", []string{"id", "project", "text"})+" to find the item's id")
			} else if slices.ContainsFunc(a.Items[:i], func(o QueueClose) bool { return pystr.Strip(o.ID) == id }) {
				f = failNext(fmt.Sprintf("%s is given more than once; the first stands", id), qcall("action", "close", "items", example))
			}
		}
		var p queueProject
		if f == nil {
			p, _, f = s.locate(id)
		}
		if f != nil {
			results[i] = f.Set("id", id)
			continue
		}
		if _, seen := jobs[p.name]; !seen {
			order = append(order, p)
		}
		jobs[p.name] = append(jobs[p.name], job{i, id, status, resolution})
	}
	for _, p := range order {
		js := jobs[p.name]
		if _, f := s.readWritable(p); f != nil {
			for _, j := range js {
				results[j.at] = jsonx.Failure().Merge(f).Set("id", j.id)
			}
			continue
		}
		// edit may run more than once; each run starts the results over, and
		// a run that changes no item writes nothing.
		ran, changed := false, false
		f := s.change(p, func(b *queueBody) *jsonx.Obj {
			ran, changed = false, false
			for _, j := range js {
				i := b.find(j.id)
				if i < 0 {
					results[j.at] = failNext(fmt.Sprintf("no item %q in %s", j.id, p.rel()),
						qcall("action", "list", "project", p.name, "status", "all", "fields", []string{"id", "status", "text"})+" to see its ids").Set("id", j.id)
					continue
				}
				it := b.item(i)
				held := holder(it, "")
				before := queue.Format(it)
				f := s.closeItem(&it, j.status, j.resolution, false, nil)
				if f == nil {
					if err := it.Validate(); err != nil {
						f = failNext(err.Error(), qcall("action", "close", "id", j.id)+" with what the error names fixed")
					}
				}
				if f != nil {
					results[j.at] = f.Set("id", j.id)
					continue
				}
				out := jsonx.New("ok", true, "id", j.id, "project", p.name, "status", it.Status, "resolution", it.Resolution)
				if queue.Format(it) == before {
					out.Set("no_op", true)
				} else {
					b.put(i, it)
					changed = true
				}
				results[j.at] = warnHeld(out, &held)
			}
			ran = true
			if !changed {
				return jsonx.Fail("nothing to write")
			}
			return nil
		})
		if f != nil && (!ran || changed) {
			for _, j := range js {
				results[j.at] = jsonx.Failure().Merge(f).Set("id", j.id)
			}
		}
	}
	var refused []string
	for i, r := range results {
		s.warnNamed(r)
		if r.Failed() {
			refused = append(refused, pystr.Strip(a.Items[i].ID))
		}
	}
	if len(refused) == 0 {
		return jsonx.New("ok", true, "count", len(results), "results", results)
	}
	return failNext(fmt.Sprintf("%d of %d items were not closed: %s; the others were", len(refused), len(results), pystr.Quoted(refused)),
		"each refused result's error and next_steps say how to close it; retry those alone").
		Set("count", len(results)).Set("results", results)
}

// ----- hand-offs -----------------------------------------------------------

// handOffPhrases are the resolution wordings that say a closed item's work
// went to another item. Only merge copies the work's text there, so a
// resolution handing work to an item still open this way is refused.
var handOffPhrases = []string{"folded into", "covered by", "absorbed into", "rolled into", "subsumed by",
	"superseded by", "duplicate of", "same question as", "same as"}

// handedTo are the ids resolution names as where the work went: each
// id-shaped word after a hand-off phrase, up to the end of its clause.
func handedTo(resolution string) []string {
	text := strings.ToLower(resolution)
	var ids []string
	for _, phrase := range handOffPhrases {
		for i := 0; ; {
			j := strings.Index(text[i:], phrase)
			if j < 0 {
				break
			}
			start, end := i+j, i+j+len(phrase)
			i = end
			if start > 0 && idByte(text[start-1]) || end < len(text) && idByte(text[end]) {
				continue
			}
			clause, _, _ := strings.Cut(text[end:], ";")
			if k := strings.IndexAny(clause, ":,("); k >= 0 {
				clause = clause[:k]
			}
			for _, w := range strings.FieldsFunc(clause, func(r rune) bool { return !idByte(r) }) {
				if _, _, ok := queue.SplitID(w); ok && !slices.Contains(ids, w) {
					ids = append(ids, w)
				}
			}
		}
	}
	return ids
}

// handOff refuses closing it with a resolution that hands its work to an
// item still open, which would not carry it. An open item goes there by
// merge; a done one's text is added to that item by set, and its resolution
// then reads as a merge's.
func (s *queueStore) handOff(it queue.Item, resolution string) *jsonx.Obj {
	var open []queue.Item
	for _, to := range handedTo(resolution) {
		if _, hits, dst := s.holders(to); to != it.ID && len(hits) > 0 && !queue.Done(dst.Status) {
			open = append(open, dst)
		}
	}
	if len(open) == 0 {
		return nil
	}
	var ids, steps []string
	for _, dst := range open {
		ids = append(ids, dst.ID)
		if !queue.Done(it.Status) {
			steps = append(steps, qcall("action", "merge", "id", it.ID, "into", dst.ID)+" to copy "+it.ID+"'s work into "+dst.ID+" and close it")
			continue
		}
		folded := dst
		fold(&folded, it)
		steps = append(steps, qcall("action", "set", "id", dst.ID, "text", folded.Text)+" to copy "+it.ID+"'s work into "+dst.ID+", then "+
			qcall("action", "set", "id", it.ID, "resolution", "merged into "+dst.ID))
	}
	return failNext(fmt.Sprintf("the resolution hands %s's work to %s, still open, which does not carry it; merge copies the work into the item that takes it over",
		it.ID, pystr.Quoted(ids)), steps...)
}

// warnNamed adds to a close's result a warning naming every other item whose
// resolution names the closed one, each with its text, so the closer checks
// it delivered each. A merge or a move copied its text, so a resolution
// either writes is left out.
func (s *queueStore) warnNamed(out *jsonx.Obj) *jsonx.Obj {
	id := out.Str("id")
	status := out.Str("status")
	if item, ok := out.Get("item"); ok {
		if o, ok := item.(*jsonx.Obj); ok {
			status = o.Str("status")
		}
	}
	if !out.Bool("ok") || out.Bool("no_op") || !queue.Done(status) {
		return out
	}
	var named []string
	for _, p := range s.projects {
		d, ok := s.naming(p, id)
		if !ok {
			continue
		}
		for _, x := range d.body.items {
			x := x.parsed
			if x.ID == id || x.Resolution == "merged into "+id || x.Resolution == "moved to "+id || !namesID(strings.ToLower(x.Resolution), id) {
				continue
			}
			named = append(named, fmt.Sprintf("%s (%s): %s", x.ID, x.Resolution, Gist(x.Text)))
		}
	}
	if len(named) == 0 {
		return out
	}
	msg := fmt.Sprintf("these items name %s in their resolution; check the work it closed with carries each: %s", id, strings.Join(named, "; "))
	if w := out.Str("warning"); w != "" {
		msg = w + "; " + msg
	}
	return out.Set("warning", msg)
}

// ----- merge and move ------------------------------------------------------

// A merge folds a duplicate into the item that stays, and a move refiles an
// item in another project's queue under that queue's next id. Each is a
// sequence of single-note edits, every one through change under its note's
// lock, ordered so a failure part way leaves a duplicate and never a lost
// item: the note that gains the work first, then every other note whose
// items depend on the old id, then the old item's note, which closes it. A
// retry of the same call finishes what a failed one left: a merge does not
// fold the same text twice, and a move finds the copy it already filed.

// refileStep is one note's edit in a merge or a move: edit changes the body
// and reports whether it did, and done says what it wrote, for a failure in
// a later step.
type refileStep struct {
	p    queueProject
	name string
	edit func(b *queueBody) (bool, *jsonx.Obj)
	done func() string
}

// runSteps runs steps in order and stops at the first that fails. A failure
// in the first step wrote nothing and stands as it is; a later one names the
// step that failed and what the earlier ones wrote, with the same call again
// as the way to finish.
func (s *queueStore) runSteps(steps []refileStep, again string) *jsonx.Obj {
	var written []string
	for _, st := range steps {
		ran, changed := false, false
		f := s.change(st.p, func(b *queueBody) *jsonx.Obj {
			ran = false
			var f *jsonx.Obj
			if changed, f = st.edit(b); f != nil {
				return f
			}
			ran = true
			if !changed {
				return jsonx.Fail("nothing to write")
			}
			return nil
		})
		if f != nil && ran && !changed {
			continue
		}
		if f == nil {
			written = append(written, st.done())
			continue
		}
		if len(written) == 0 {
			return f
		}
		out := jsonx.Failure().Merge(f)
		given, _ := f.Get("next_steps")
		prior, _ := given.([]string)
		return steer(out.Set("error", fmt.Sprintf("%s failed: %s; already written: %s", st.name, f.Str("error"), strings.Join(written, "; "))).
			Set("failed_step", st.name).Set("written", written),
			append([]string{again + " to finish what is left, once what the error names is fixed"}, prior...)...)
	}
	return nil
}

// refileArgs refuses a field change given with a merge or a move, which
// take none: each would be lost, so it goes to set in a call of its own.
func refileArgs(a QueueArgs, stray bool, strayNames string) *jsonx.Obj {
	changes := a.Text != nil || a.Owner != nil || a.Body != nil || a.Links != nil || a.HasBlockedBy || a.HasRepos ||
		a.Base != nil || a.Transcript != nil || a.Priority != nil || a.Kind != "" || a.Status != "" ||
		a.Resolution != "" || a.Claim || a.Release || a.Partial || a.Items != nil || a.Agent != ""
	switch {
	case changes:
		return failNext(a.Action+" changes no field by hand; give the item's changes to set in a call of its own",
			qcall("action", "set", "id", cmp.Or(a.Into, a.ID), "text", "..."))
	case stray:
		return failNext(a.Action+" takes no "+strayNames, refileExample(a.Action))
	}
	return nil
}

func refileExample(action string) string {
	if action == "merge" {
		return qcall("action", "merge", "id", "example-4", "into", "example-3")
	}
	return qcall("action", "move", "id", "example-4", "project", "<the project that takes it>")
}

// refilable refuses an item a merge or a move cannot take: one in a queue
// this tool does not write (it is not there), or a done one.
func (s *queueStore) refilable(p queueProject, it queue.Item, id string) *jsonx.Obj {
	if it.ID == "" {
		if _, f := s.readWritable(p); f != nil {
			return f
		}
		return failNext(fmt.Sprintf("no item %q in %s", id, p.rel()), qcall("action", "list", "all", true, "contains", id))
	}
	if queue.Done(it.Status) {
		return failNext(fmt.Sprintf("%s is %s → %s; only open or returned work is merged or moved", id, it.Status, it.Resolution),
			qcall("action", "list", "id", id))
	}
	return nil
}

// preflight refuses before anything is written when a note a merge or a
// move would change cannot take the write.
func (s *queueStore) preflight(ps ...queueProject) *jsonx.Obj {
	for _, p := range ps {
		d, f := s.readWritable(p)
		if f != nil {
			return f
		}
		if !d.exists {
			continue
		}
		if f := d.body.writable(p.rel()); f != nil {
			return f
		}
		if id := d.body.duplicateID(); id != "" {
			return duplicateFailure(p.rel(), id)
		}
	}
	return nil
}

// dependents are the queues, other than skip, holding an item whose
// blocked_by names id, and the doc_ids of the restricted queues this tool
// cannot read for them.
func (s *queueStore) dependents(id string, skip ...queueProject) (ps []queueProject, restricted []string) {
	for _, p := range s.projects {
		if slices.ContainsFunc(skip, func(q queueProject) bool { return q.name == p.name }) {
			continue
		}
		d := s.cached(p)
		if d.restricted {
			restricted = append(restricted, p.docID())
		}
		if d.readable() && slices.ContainsFunc(d.body.items, func(x bodyItem) bool { return slices.Contains(x.parsed.BlockedBy, id) }) {
			ps = append(ps, p)
		}
	}
	return ps, restricted
}

// rewriteDeps points every blocked_by in b that names from at to, dropping
// a repeat and an item's own id, and gives the ids of the items it changed.
func rewriteDeps(b *queueBody, from, to string) []string {
	var changed []string
	for _, x := range b.items {
		if slices.Contains(x.parsed.BlockedBy, from) {
			changed = append(changed, x.parsed.ID)
		}
	}
	for _, id := range changed {
		i := b.find(id)
		it := b.item(i)
		var next []string
		for _, ref := range it.BlockedBy {
			if ref == from {
				ref = to
			}
			if ref != it.ID && !slices.Contains(next, ref) {
				next = append(next, ref)
			}
		}
		it.BlockedBy = next
		b.put(i, it)
	}
	return changed
}

// closeRefiled closes from in b with resolution; an item already closed
// with it is left as it is.
func closeRefiled(b *queueBody, from, resolution string, rel string) (bool, *jsonx.Obj) {
	i := b.find(from)
	if i < 0 {
		return false, failNext(fmt.Sprintf("no item %q in %s", from, rel), qcall("action", "list", "all", true, "contains", from))
	}
	it := b.item(i)
	if queue.Done(it.Status) {
		if it.Resolution == resolution {
			return false, nil
		}
		return false, failNext(fmt.Sprintf("%s is already %s → %s", from, it.Status, it.Resolution), qcall("action", "list", "id", from))
	}
	it.Status, it.Resolution = "closed", resolution
	b.put(i, it)
	return true, nil
}

// fold gives into what a merge takes from from: its text appended as
// "(from <id>) <text>", the union of both blocked_by (but the two items
// themselves) and repos, from's
// links where into has none of that key, and the higher priority. into
// keeps its own owner, agent, kind, body and every other field.
func fold(into *queue.Item, from queue.Item) {
	if gained := "(from " + from.ID + ") " + from.Text; !strings.Contains(into.Text, gained) {
		into.Text += " " + gained
	}
	union := func(a, b []string, drop ...string) []string {
		var out []string
		for _, v := range slices.Concat(a, b) {
			if !slices.Contains(drop, v) && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
		return out
	}
	into.BlockedBy = union(into.BlockedBy, from.BlockedBy, into.ID, from.ID)
	into.Repos = union(into.Repos, from.Repos)
	for _, k := range queue.LinkKeys {
		if v := from.Links[k]; v != "" && into.Links[k] == "" {
			links := maps.Clone(into.Links)
			if links == nil {
				links = map[string]string{}
			}
			links[k] = v
			into.Links = links
		}
	}
	if queue.Rank(from.Priority) < queue.Rank(into.Priority) {
		into.Priority = from.Priority
	}
}

// heldWarning names the items among its another agent holds, or "".
func heldWarning(its ...queue.Item) string {
	var held []string
	for _, it := range its {
		if h := holder(it, ""); h != "" {
			held = append(held, fmt.Sprintf("%s was held by agent %s", it.ID, h))
		}
	}
	return strings.Join(held, "; ")
}

// refiled is the result of a merge or a move: the item that carries the
// work, the old item as it closed, and the items whose blocked_by now name
// the first.
func refiled(p queueProject, it queue.Item, closedKey, from string, fromP queueProject, resolution string, deps, restricted []string, warning string) *jsonx.Obj {
	out := jsonx.New("ok", true, "id", it.ID, "project", p.name, "doc_id", p.docID(), "relative_path", p.rel(), "item", itemObj(it, p.name),
		closedKey, jsonx.New("id", from, "project", fromP.name, "status", "closed", "resolution", resolution),
		"dependents", slices.DeleteFunc(slices.Clone(deps), func(id string) bool { return id == it.ID }))
	if len(restricted) > 0 {
		out.Set("skipped_restricted", restricted)
	}
	if warning != "" {
		out.Set("warning", warning)
	}
	return out
}

// merge folds the item a.ID, a duplicate, into the item a.Into, and closes
// it "merged into <into>".
func (s *queueStore) merge(a QueueArgs) *jsonx.Obj {
	from, into := pystr.Strip(a.ID), pystr.Strip(a.Into)
	if from == "" || into == "" {
		return failNext("merge needs id, the duplicate that closes, and into, the item that stays", refileExample("merge"))
	}
	if f := refileArgs(a, a.Project != "" || a.Repo != "" || a.Cwd != "" || a.All, "project, repo, cwd or all: id and into name the items wherever they are filed"); f != nil {
		return f
	}
	for _, id := range []string{from, into} {
		if _, _, ok := queue.SplitID(id); !ok {
			return failNext(fmt.Sprintf("id %q is not <prefix>-<number>, such as example-3", id), refileExample("merge"))
		}
	}
	if from == into {
		return failNext(from+" is not merged into itself; into names the item that stays", refileExample("merge"))
	}
	sp, src, f := s.locate(from)
	if f != nil {
		return f
	}
	tp, dst, f := s.locate(into)
	if f != nil {
		return f
	}
	src, dst = s.resolved(src), s.resolved(dst)
	resolution := "merged into " + into
	if queue.Done(src.Status) && src.Resolution == resolution && dst.ID != "" {
		return refiled(tp, dst, "merged", from, sp, resolution, nil, nil, "").Set("no_op", true)
	}
	if f := cmp.Or(s.refilable(sp, src, from), s.refilable(tp, dst, into)); f != nil {
		return f
	}
	others, restricted := s.dependents(from, sp, tp)
	if f := s.preflight(slices.Concat([]queueProject{tp, sp}, others)...); f != nil {
		return f
	}
	var merged queue.Item
	var deps []string
	// target folds the source into into and points p's dependents at it;
	// in the source's own note it closes the source in the same edit.
	target := func(p queueProject, closeToo bool) refileStep {
		var mine []string
		return refileStep{p: p, name: "fold " + from + " into " + into, done: func() string {
			deps = append(deps, mine...)
			return into + " took " + from + "'s text and fields"
		}, edit: func(b *queueBody) (bool, *jsonx.Obj) {
			i := b.find(into)
			if i < 0 {
				return false, failNext(fmt.Sprintf("no item %q in %s", into, p.rel()), qcall("action", "list", "all", true, "contains", into))
			}
			it, source := b.item(i), src
			if closeToo {
				if j := b.find(from); j >= 0 {
					source = b.item(j)
				}
			}
			if queue.Done(it.Status) {
				return false, failNext(fmt.Sprintf("%s is %s; only open or returned work takes a merge", into, it.Status), qcall("action", "list", "id", into))
			}
			before := queue.Format(it)
			fold(&it, source)
			if err := it.Validate(); err != nil {
				return false, failNext(err.Error(), qcall("action", "set", "id", into)+" with what the error names fixed")
			}
			merged = it
			changed := queue.Format(it) != before
			if changed {
				b.put(i, it)
			}
			mine = rewriteDeps(b, from, into)
			changed = changed || len(mine) > 0
			if closeToo {
				closed, f := closeRefiled(b, from, resolution, p.rel())
				if f != nil {
					return false, f
				}
				changed = changed || closed
			}
			merged = b.item(b.find(into))
			return changed, nil
		}}
	}
	var steps []refileStep
	if sp.name != tp.name {
		steps = append(steps, target(tp, false))
	}
	steps = append(steps, s.dependentSteps(others, from, func() string { return into }, &deps)...)
	if sp.name == tp.name {
		steps = append(steps, target(tp, true))
	} else {
		steps = append(steps, s.sourceStep(sp, from, func() string { return into }, func() string { return resolution }, &deps))
	}
	if f := s.runSteps(steps, Call("queue", "action", "merge", "id", from, "into", into)); f != nil {
		return f
	}
	return refiled(tp, merged, "merged", from, sp, resolution, deps, restricted, heldWarning(src, dst))
}

// dependentSteps point the items in each of ps that depend on from at the
// id to gives once the first step has run.
func (s *queueStore) dependentSteps(ps []queueProject, from string, to func() string, deps *[]string) []refileStep {
	var out []refileStep
	for _, p := range ps {
		var mine []string
		out = append(out, refileStep{p: p, name: "rewrite the dependents of " + from + " in " + p.rel(), done: func() string {
			*deps = append(*deps, mine...)
			return p.rel() + "'s dependents now name " + to()
		}, edit: func(b *queueBody) (bool, *jsonx.Obj) {
			mine = rewriteDeps(b, from, to())
			return len(mine) > 0, nil
		}})
	}
	return out
}

// sourceStep points the source's own note's dependents at to and closes the
// source with resolution.
func (s *queueStore) sourceStep(p queueProject, from string, to, resolution func() string, deps *[]string) refileStep {
	var mine []string
	return refileStep{p: p, name: "close " + from, done: func() string {
		*deps = append(*deps, mine...)
		return from + " closed"
	}, edit: func(b *queueBody) (bool, *jsonx.Obj) {
		mine = rewriteDeps(b, from, to())
		closed, f := closeRefiled(b, from, resolution(), p.rel())
		return closed || len(mine) > 0, f
	}}
}

// move refiles the item a.ID in the queue a names by project, repo or cwd,
// with every field, under that queue's next id, and closes the old item
// "moved to <new id>".
func (s *queueStore) move(a QueueArgs) *jsonx.Obj {
	from := pystr.Strip(a.ID)
	if from == "" {
		return failNext("move needs id, the item that moves, and the project (or repo or cwd) whose queue takes it", refileExample("move"))
	}
	if f := refileArgs(a, a.Into != "" || a.All, "into or all: project, repo or cwd names the queue that takes the item"); f != nil {
		return f
	}
	if _, _, ok := queue.SplitID(from); !ok {
		return failNext(fmt.Sprintf("id %q is not <prefix>-<number>, such as example-3", from), refileExample("move"))
	}
	sp, src, f := s.locate(from)
	if f != nil {
		return f
	}
	src = s.resolved(src)
	tp, _, f := s.resolve(a)
	if f != nil {
		return f
	}
	if tp.name == sp.name {
		return failNext(fmt.Sprintf("%s is already filed in %s; move takes another project's queue", from, sp.rel()), refileExample("move"))
	}
	const movedTo = "moved to "
	if was, ok := strings.CutPrefix(src.Resolution, movedTo); ok && queue.Done(src.Status) {
		if p, it, f := s.locate(was); f == nil && it.ID != "" && p.name == tp.name {
			return refiled(tp, s.resolved(it), "moved", from, sp, src.Resolution, nil, nil, "").Set("no_op", true)
		}
	}
	if f := s.refilable(sp, src, from); f != nil {
		return f
	}
	others, restricted := s.dependents(from, sp, tp)
	if f := s.preflight(slices.Concat([]queueProject{tp, sp}, others)...); f != nil {
		return f
	}
	created := false
	if !s.cached(tp).exists {
		if r := s.create(tp); r.Failed() {
			if again, err := s.read(tp); err != nil || !again.exists {
				return r
			}
		} else {
			created = true
		}
	}
	nextID := s.allocator(tp)
	var moved queue.Item
	var deps, mine []string
	newID := func() string { return moved.ID }
	file := refileStep{p: tp, name: "file " + from + " in " + tp.rel(), done: func() string {
		deps = append(deps, mine...)
		return from + " filed as " + moved.ID + " in " + tp.rel()
	}, edit: func(b *queueBody) (bool, *jsonx.Obj) {
		changed := false
		moved = src
		moved.ID = ""
		// A retry finds the copy a failed move already filed.
		for i := range b.items {
			x := b.item(i)
			c := src
			c.ID = x.ID
			if queue.Format(c) == queue.Format(x) {
				moved = x
				break
			}
		}
		if moved.ID == "" {
			moved.ID = nextID(b)
			if err := moved.Validate(); err != nil {
				return false, failNext(err.Error(), qcall("action", "set", "id", from)+" with what the error names fixed")
			}
			b.appendTo(queueOpen, queue.Format(moved))
			changed = true
		}
		mine = rewriteDeps(b, from, moved.ID)
		return changed || len(mine) > 0, nil
	}}
	steps := append([]refileStep{file}, s.dependentSteps(others, from, newID, &deps)...)
	steps = append(steps, s.sourceStep(sp, from, newID, func() string { return movedTo + moved.ID }, &deps))
	if f := s.runSteps(steps, Call("queue", "action", "move", "id", from, "project", tp.name)); f != nil {
		return f
	}
	out := refiled(tp, moved, "moved", from, sp, movedTo+moved.ID, deps, restricted, heldWarning(src))
	if created {
		out.Set("created_queue", true)
	}
	return out
}

// holder is the agent holding it (open or returned, with an agent) when
// caller is not that agent, or "".
func holder(it queue.Item, caller string) string {
	if it.Agent == "" || it.Agent == caller || it.Status != "open" && it.Status != "returned" {
		return ""
	}
	return it.Agent
}

// warnHeld adds a warning to a change made to an item another agent held:
// the change stands, and the caller learns whose work it touched.
func warnHeld(out *jsonx.Obj, held *string) *jsonx.Obj {
	if *held != "" && out.Bool("ok") && !out.Bool("no_op") {
		out.Set("warning", fmt.Sprintf("%s was held by agent %s", out.Str("id"), *held))
	}
	return out
}

// land adds resolution's entries to a multi-repo item's resolution. The item
// closes once every repo in its repos has a repo@sha entry; a partial close
// short of that records the landings and leaves it open, and a whole close
// short of it is refused. Dropping keeps the landings and adds the reason.
func land(it *queue.Item, status, resolution string, partial bool) *jsonx.Obj {
	entries := []string{}
	if it.Resolution != "" {
		entries = queue.SplitList(it.Resolution)
	}
	for _, e := range queue.SplitList(resolution) {
		if !slices.Contains(entries, e) {
			entries = append(entries, e)
		}
	}
	merged := strings.Join(entries, ",")
	if status == "dropped" {
		it.Status, it.Resolution = status, merged
		return nil
	}
	retry := qcall("action", "close", "id", it.ID, "partial", true, "resolution", "<repo>@<sha>")
	landings, ok := queue.Landings(merged)
	if !ok {
		return failNext(fmt.Sprintf("%s spans repos %s; its resolution is repo@sha for each, comma-separated", it.ID, strings.Join(it.Repos, ", ")),
			retry, qcall("action", "close", "id", it.ID, "status", "dropped", "resolution", "...")+" for work not done")
	}
	var missing []string
	for _, r := range it.Repos {
		if !slices.ContainsFunc(landings, func(l queue.Landing) bool { return strings.EqualFold(l.Repo, r) }) {
			missing = append(missing, r)
		}
	}
	for _, l := range landings {
		if !slices.ContainsFunc(it.Repos, func(r string) bool { return strings.EqualFold(l.Repo, r) }) {
			return failNext(fmt.Sprintf("%q is not one of %s's repos %s", l.Repo, it.ID, strings.Join(it.Repos, ", ")),
				qcall("action", "set", "id", it.ID, "repos", append(slices.Clone(it.Repos), l.Repo))+" if the work spans it too")
		}
	}
	if len(missing) > 0 && !partial {
		return failNext(fmt.Sprintf("%s has not landed in %s", it.ID, strings.Join(missing, ", ")), retry+" to record these landings first")
	}
	it.Resolution = merged
	if len(missing) == 0 {
		it.Status = status
	}
	return nil
}

// recorded reports whether every entry of given already stands in resolution.
func recorded(resolution, given string) bool {
	have := queue.SplitList(resolution)
	return !slices.ContainsFunc(queue.SplitList(given), func(e string) bool { return !slices.Contains(have, e) })
}

// gistChars is about how much of an item's text the default list shows.
const gistChars = 300

// Gist is the text the default list shows: the whole text when it fits in
// gistChars, else its first clause (up to the first "; ") when that clause
// fills at least a third of gistChars, else its words up to gistChars. A cut text
// ends in "…"; fields with text gives it whole.
func Gist(s string) string {
	if utf8.RuneCountInString(s) <= gistChars {
		return s
	}
	if clause, _, ok := strings.Cut(s, "; "); ok {
		if n := utf8.RuneCountInString(clause); n >= gistChars/3 && n <= gistChars {
			return clause + "…"
		}
	}
	head := pystr.Prefix(s, gistChars)
	if i := strings.LastIndexByte(head, ' '); i > len(head)/2 {
		head = head[:i]
	}
	return strings.TrimRight(head, " ,;:") + "…"
}

// mentions reports whether an item answers a list's contains: a value with
// the queue's id shape names that id exactly, as the item's id or a whole
// token of its text, so hq-1 never finds hq-10; any other value is a
// substring of the id or text. Both ignore case.
func mentions(it queue.Item, contains string) bool {
	want := strings.ToLower(contains)
	if _, _, ok := queue.SplitID(want); !ok {
		return containsFold(it.Text, contains) || containsFold(it.ID, contains)
	}
	return strings.EqualFold(it.ID, want) || namesID(strings.ToLower(it.Text), want)
}

// namesID reports whether lowercase text holds the id want as a whole token, so hq-1
// is not found in hq-10.
func namesID(text, want string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], want)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(want)
		if (start == 0 || !idByte(text[start-1])) && (end == len(text) || !idByte(text[end])) {
			return true
		}
		i = start + 1
	}
}

// idByte reports whether b can stand in an id, so an id-shaped match it
// touches on either side is part of a longer id.
func idByte[T byte | rune](b T) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' }

// linksMatch reports whether an item carries each wanted link exactly; a
// wanted "" matches an item without that link.
func linksMatch(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// sameProject matches a project's folder name the way a caller may type it.
func sameProject(name, given string) bool {
	return strings.EqualFold(name, given) || sections.Slugify(name) == sections.Slugify(given)
}

func (s *queueStore) list(a QueueArgs) *jsonx.Obj {
	lean := leanQueueItem
	if a.IncludeOrigin {
		lean = leanDelegated
	}
	m, err := a.selection(QueueItemFields, lean)
	if err != nil {
		return failNext(err.Error(), withoutFields("queue", "action", "list", "all", true))
	}
	if a.Limit < 0 {
		return failNext("limit: give a positive number, or 0 for no limit", qcall("action", "list", "all", true, "limit", queueLimit))
	}
	if a.Kind != "" && !slices.Contains(queue.Kinds, a.Kind) {
		return failNext(fmt.Sprintf("kind %q is not one of %s", a.Kind, strings.Join(queue.Kinds, ", ")), qcall("action", "list", "all", true))
	}
	if err := checkPriority(a.Priority); err != nil {
		return failNext(err.Error(), qcall("action", "list", "all", true, "ready", true, "priority", "high"))
	}
	// Items named by id are wanted whatever their status.
	statuses := defaultStatuses
	if a.ID != "" {
		statuses = queue.Statuses
	}
	switch {
	case a.Status == "all":
		statuses = queue.Statuses
	case a.Status != "":
		statuses = strings.Split(a.Status, ",")
		for _, st := range statuses {
			if !slices.Contains(queue.Statuses, st) {
				return failNext(fmt.Sprintf("status %q is not one of %s, or all", st, strings.Join(queue.Statuses, ", ")),
					qcall("action", "list", "all", true, "status", "open,returned"))
			}
		}
	}
	// ready and blocked_by_status need each blocker's status, which may sit
	// in another queue, or carry the prefix its project used before its
	// queue_prefix changed; an id no readable queue holds is missing.
	blockerStatus := func(id string) string {
		_, it, f := s.locate(id)
		if f != nil || it.ID == "" {
			return "missing"
		}
		return it.Status
	}
	closedIDs := func(id string) bool { return queue.Done(blockerStatus(id)) }
	// blocked_by_status comes with blocked_by, or when asked for by name.
	var withBlockers func(string) string
	_, byIDs := m["blocked_by"]
	if _, byName := m["blocked_by_status"]; m == nil || byIDs || byName {
		withBlockers = blockerStatus
		if byIDs {
			m = m.with("blocked_by_status")
		}
	}
	origin := originRepo(a.Origin)
	keep := func(it queue.Item) bool {
		switch {
		case origin != "" && !strings.EqualFold(it.Origin, origin),
			!slices.Contains(statuses, it.Status),
			a.Kind != "" && it.Kind != a.Kind,
			a.Agent != "" && it.Agent != a.Agent,
			!linksMatch(it.Links, a.Links),
			a.Owner != nil && it.Owner != owner(*a.Owner),
			a.Priority != nil && it.Priority != pystr.Strip(*a.Priority),
			a.Contains != "" && !mentions(it, a.Contains):
			return false
		}
		return !a.Ready || it.Status == "open" && (it.Kind == "next" || it.Kind == "follow-up") &&
			!slices.ContainsFunc(it.BlockedBy, func(b string) bool { return !closedIDs(b) })
	}
	if a.ID != "" {
		return s.listIDs(a, m, keep, withBlockers)
	}
	scoped := a.Project != "" || a.Repo != "" || a.Cwd != ""
	if !scoped && !a.All && a.Contains != "" && a.Here != "" && a.Agent == "" && a.Origin == "" && len(a.Links) == 0 {
		a.Cwd, scoped = a.Here, true
	}
	var targets []queueProject
	fallback := ""
	switch {
	case a.IncludeOrigin && !scoped:
		return failNext("include_origin adds to one queue: give project, repo or cwd",
			qcall("action", "list", "cwd", "<the session's working directory>", "include_origin", true))
	case a.All && scoped:
		return failNext("give all, or one of project, repo or cwd", qcall("action", "list", "all", true))
	case a.All || (!scoped && (a.Agent != "" || a.Origin != "" || len(a.Links) > 0)):
		targets = s.projects
	case !scoped:
		return failNext("name the queue: give project, repo or cwd, or all=true, or the items' id",
			qcall("action", "list", "cwd", "<the session's working directory>"), qcall("action", "list", "all", true))
	default:
		p, fb, f := s.resolve(a)
		if f != nil {
			return f
		}
		targets, fallback = []queueProject{p}, fb
	}
	skipped := []string{}
	unparsed := 0
	// include_origin also reads every other queue for the delegated items
	// this repo (or, by project, any of its repos) sent there.
	scan, origins := targets, []string{}
	if a.IncludeOrigin {
		scan = s.projects
		switch {
		case a.Repo != "":
			origins = []string{a.Repo}
		case a.Cwd != "":
			origins = []string{RepoName(a.Cwd)}
		default:
			origins = targets[0].repos
		}
	}
	wantsBody := m.keeps("body")
	var matched queueMatches
	for _, p := range scan {
		home := slices.ContainsFunc(targets, func(q queueProject) bool { return q.name == p.name })
		d := s.cached(p)
		if d.restricted {
			skipped = append(skipped, p.docID())
		}
		if !d.readable() {
			continue
		}
		if home {
			unparsed += len(d.body.unparsed)
		}
		for i := range d.body.items {
			// The filters read only fields on the line. Only body reads the
			// resolved link, which builds the vault index, so it is resolved
			// for a kept item alone.
			it := d.body.items[i].parsed
			if !home && (it.Kind != "delegated" || !slices.ContainsFunc(origins, func(o string) bool { return strings.EqualFold(o, it.Origin) })) || !keep(it) {
				continue
			}
			if wantsBody {
				it = d.body.item(i)
			}
			o := listedItemObj(it, p.name, withBlockers)
			if m != nil && a.Fields == nil {
				o.Set("text", Gist(it.Text))
			}
			matched.add(it, o)
		}
	}
	if a.Ready {
		matched.byPriority()
	}
	out := jsonx.New("ok", true)
	if len(targets) == 1 {
		p := targets[0]
		out.Set("project", p.name).Set("doc_id", p.docID()).Set("relative_path", p.rel()).Set("exists", s.cached(p).exists)
	}
	matched.into(out, a.Limit, m)
	if fallback != "" {
		out.Set("fallback", targets[0].rel()).Set("warning", fallback)
	}
	if len(skipped) > 0 {
		out.Set("skipped_restricted", skipped)
	}
	if unparsed > 0 {
		out.Set("unparsed_lines", unparsed)
	}
	return out
}

// listIDs lists the items a.ID names, a comma list, in the order given and
// wherever they are filed, with their text whole. An id no queue holds is
// reported in missing; one two queues hold is refused, as every action
// refuses it.
func (s *queueStore) listIDs(a QueueArgs, m mask, keep func(queue.Item) bool, withBlockers func(string) string) *jsonx.Obj {
	var given []string
	for _, id := range queue.SplitList(a.ID) {
		if id != "" && !slices.Contains(given, id) {
			given = append(given, id)
		}
	}
	var matched queueMatches
	missing, skipped := []string{}, []string{}
	for _, id := range given {
		p, it, f := s.locate(id)
		if f != nil {
			if _, hits, _ := s.holders(id); len(hits) > 1 {
				return f
			}
		}
		if f != nil || it.ID == "" {
			// locate names a queue it cannot read (restricted, or a bad
			// queue_prefix) without an item.
			if f == nil && s.cached(p).restricted && !slices.Contains(skipped, p.docID()) {
				skipped = append(skipped, p.docID())
			}
			missing = append(missing, id)
			continue
		}
		if !keep(it) {
			continue
		}
		if m.keeps("body") {
			it = s.resolved(it)
		}
		matched.add(it, listedItemObj(it, p.name, withBlockers))
	}
	out := jsonx.New("ok", true)
	matched.into(out, a.Limit, m)
	if len(missing) > 0 {
		out.Set("missing", missing)
	}
	if len(skipped) > 0 {
		out.Set("skipped_restricted", skipped)
	}
	return out
}

// queueMatches are the items a list matched, before limit cuts them.
type queueMatches struct {
	items []queue.Item
	objs  []*jsonx.Obj
}

func (q *queueMatches) add(it queue.Item, o *jsonx.Obj) {
	q.items = append(q.items, it)
	q.objs = append(q.objs, o)
}

// byPriority orders the matches by priority, keeping their order within
// one priority, so a ready list leads with what comes next.
func (q *queueMatches) byPriority() {
	order := make([]int, len(q.items))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return queue.Rank(q.items[i].Priority) - queue.Rank(q.items[j].Priority) })
	items, objs := make([]queue.Item, len(order)), make([]*jsonx.Obj, len(order))
	for k, i := range order {
		items[k], objs[k] = q.items[i], q.objs[i]
	}
	q.items, q.objs = items, objs
}

// into sets count, counts and items on out: count and counts are over every
// match, items the first limit of them (all for 0), cut to m.
func (q *queueMatches) into(out *jsonx.Obj, limit int, m mask) {
	tally := func(values []string, of func(queue.Item) string) *jsonx.Obj {
		n := map[string]int{}
		for _, it := range q.items {
			n[of(it)]++
		}
		o := jsonx.New()
		for _, v := range values {
			if n[v] > 0 {
				o.Set(v, n[v])
			}
		}
		return o
	}
	objs := q.objs
	if objs == nil {
		objs = []*jsonx.Obj{}
	}
	if limit > 0 && len(objs) > limit {
		objs = objs[:limit]
	}
	out.Set("count", len(q.items)).
		Set("counts", jsonx.New(
			"kind", tally(queue.Kinds, func(it queue.Item) string { return it.Kind }),
			"status", tally(queue.Statuses, func(it queue.Item) string { return it.Status }))).
		Set("items", objs)
	if m != nil {
		cutEach(out, "items", m)
	}
}
