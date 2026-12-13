package vault_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/config"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/evals"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/search"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

func ids(idx *vault.Index) []string {
	var out []string
	for _, d := range idx.Docs {
		out = append(out, d.DocID)
	}
	slices.Sort(out)
	return out
}

func TestLoaderIndexesOnlyTaggedDocs(t *testing.T) {
	idx := tk.Loader(tk.FakeVault(t)).Index(false)
	if got := ids(idx); !slices.Equal(got, []string{"daily-20260619", "infra-local-pki", "rb-add-nginx-proxy-host", "report-playbook-mcp-index"}) {
		t.Fatal(got)
	}
}

func TestReadOnlyFoldersAreIndexedAndMarked(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Write(t, filepath.Join(root, "05 Writeups", "example-article", "index.md"),
		"---\ntitle: An Example Article\npublished: true\n---\n\n# An Example Article\n\nbody\n")
	tk.Write(t, filepath.Join(root, "00 Inbox", "Rotate the example key.md"),
		"---\ndoc_id: inbox-20260101-120000\ncreated: 2026-01-01 12:00:00\n---\n\nRotate it.\n")
	idx := tk.Loader(root).Index(false)
	w, ok := idx.ByDocID["writeup-example-article"]
	if !ok || w.ReadOnlyDir != "05 Writeups" || w.Title != "An Example Article" || w.Sensitivity != "public" {
		t.Fatalf("%+v", w)
	}
	n := idx.ByDocID["inbox-20260101-120000"]
	if n == nil || n.ReadOnlyDir != "00 Inbox" || n.Title != "Rotate the example key" {
		t.Fatalf("%+v", n)
	}
	if idx.ByDocID["rb-add-nginx-proxy-host"].ReadOnlyDir != "" {
		t.Fatal("an indexed doc marked read-only")
	}
}

func TestLoaderIndexesLocalAliases(t *testing.T) {
	idx := tk.Loader(tk.FakeVault(t)).Index(false)
	if idx.Aliases["https proxy"] != "rb-add-nginx-proxy-host" || idx.Aliases["offline ca"] != "infra-local-pki" ||
		idx.InvalidAliases["missing target"] != "rb-does-not-exist" {
		t.Fatalf("%v %v", idx.Aliases, idx.InvalidAliases)
	}
}

func configured(t *testing.T, indexed string) (string, *vault.Loader) {
	root := tk.Dir(t)
	_ = os.MkdirAll(filepath.Join(root, "Notes"), 0o755)
	cfg := filepath.Join(root, "config.toml")
	tk.Write(t, cfg, "[vault]\npath = \""+root+"\"\nindexed_dirs = "+indexed+"\n")
	return root, vault.NewLoader(config.Load("", config.Env{"SVMC_CONFIG": cfg, "SVMC_CACHE_SECONDS": "0"}))
}

func TestUnconsumedKeysLandInExtra(t *testing.T) {
	root, l := configured(t, `["Notes"]`)
	tk.Write(t, filepath.Join(root, "Notes", "a.md"), "---\ndoc_id: note-a\ntitle: A\ndoc_type: runbook\nsystem: x\n"+
		"environment: other\nstatus: active\nsensitivity: internal\nexpires: 2027-05-31\nlead_days: 30\n---\n\n# A\n")
	docs := l.Index(false).Docs
	if len(docs) != 1 || jsonx.Compact(docs[0].Extra) != `{"expires":"2027-05-31","lead_days":"30"}` {
		t.Fatal(jsonx.Compact(docs[0].Extra))
	}
}

func TestCoreFieldsNeverDuplicatedIntoExtra(t *testing.T) {
	root, l := configured(t, `["Notes"]`)
	tk.Write(t, filepath.Join(root, "Notes", "b.md"), "---\ndoc_id: note-b\ntitle: B\ndoc_type: runbook\nsystem: x\n"+
		"environment: other\nstatus: active\nsensitivity: internal\ntags: [t]\n---\n\n# B\n")
	if d := l.Index(false).Docs[0]; d.Extra.Len() != 0 {
		t.Fatal(jsonx.Compact(d.Extra))
	}
}

func TestDotIndexesVaultRootNonRecursively(t *testing.T) {
	root, l := configured(t, `[".", "Notes"]`)
	_ = os.MkdirAll(filepath.Join(root, "Hidden"), 0o755)
	tk.Write(t, filepath.Join(root, "Root.md"), "---\ndoc_id: note-root\ntitle: N\n---\n\n# N\n")
	tk.Write(t, filepath.Join(root, "Notes", "a.md"), "---\ndoc_id: note-a\ntitle: N\n---\n\n# N\n")
	tk.Write(t, filepath.Join(root, "Hidden", "b.md"), "---\ndoc_id: note-hidden\ntitle: N\n---\n\n# N\n")
	idx := l.Index(false)
	if _, ok := idx.ByDocID["note-root"]; !ok {
		t.Fatal("root doc missing")
	}
	if _, ok := idx.ByDocID["note-a"]; !ok {
		t.Fatal("named dir doc missing")
	}
	if _, ok := idx.ByDocID["note-hidden"]; ok {
		t.Fatal("unindexed subtree joined")
	}
}

func TestABlockWithoutDocIDIsNotIndexed(t *testing.T) {
	root, l := configured(t, `["Notes"]`)
	tk.Write(t, filepath.Join(root, "Notes", "My Ref_Doc.md"), "---\ntype: reference\ntags: [x]\n---\n\nbody\n")
	tk.Write(t, filepath.Join(root, "Notes", "ok.md"), "---\ndoc_id: note-ok\n---\n")
	if got := ids(l.Index(false)); !slices.Equal(got, []string{"note-ok"}) {
		t.Fatal(got)
	}
}

func TestSkipRulesForTemplatesAndUnderscoreFiles(t *testing.T) {
	root, l := configured(t, `["Notes"]`)
	tk.Write(t, filepath.Join(root, "Notes", "Templates", "t.md"), "---\ndoc_id: note-tpl\n---\n")
	tk.Write(t, filepath.Join(root, "Notes", "_hidden.md"), "---\ndoc_id: note-hidden\n---\n")
	tk.Write(t, filepath.Join(root, "Notes", "ok.md"), "---\ndoc_id: note-ok\n---\n")
	if got := ids(l.Index(false)); !slices.Equal(got, []string{"note-ok"}) {
		t.Fatal(got)
	}
}

func TestIndexMembershipDoesNotDependOnPATHOrGitIgnores(t *testing.T) {
	root, l := configured(t, `["Notes"]`)
	for rel, id := range map[string]string{
		"visible.md": "visible", "ignored.md": "ignored", "sub/visible.md": "nested",
		".hidden.md": "hidden", ".private/note.md": "private", "Templates/note.md": "template",
		"source/note.md": "source", "_hidden.md": "underscore",
	} {
		tk.Doc(t, filepath.Join(root, "Notes", rel), "doc_id: "+id, "body\n")
	}
	tk.Write(t, filepath.Join(root, "Notes", ".ignore"), "ignored.md\n")
	if err := os.Mkdir(filepath.Join(root, "Notes", "directory.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	withTools := ids(l.Index(true))
	t.Setenv("PATH", t.TempDir())
	withoutTools := ids(l.Index(true))
	want := []string{"ignored", "nested", "visible"}
	if !slices.Equal(withTools, want) || !slices.Equal(withoutTools, want) {
		t.Fatalf("with tools %v; without tools %v; want %v", withTools, withoutTools, want)
	}
}

func TestRootIndexSkipsHiddenFilesDirectoriesAndNestedNotes(t *testing.T) {
	root, l := configured(t, `["."]`)
	for _, name := range []string{"visible.md", ".hidden.md", "_hidden.md", "nested/inside.md"} {
		tk.Doc(t, filepath.Join(root, name), "doc_id: "+name, "body\n")
	}
	if err := os.Mkdir(filepath.Join(root, "directory.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ids(l.Index(true)); !slices.Equal(got, []string{"visible.md"}) {
		t.Fatal(got)
	}
}

func TestPathOrderingFollowsComponentsLikePython(t *testing.T) {
	if vault.ComparePaths("a/b.md", "a b/x.md") >= 0 {
		t.Fatal("component order: a < a b")
	}
}

func TestBestSectionPicksTheQueryMatchingSpan(t *testing.T) {
	root := tk.FakeVault(t)
	tk.MultisectionDoc(t, root)
	d := tk.Loader(root).Index(false).ByDocID["rb-backup-ops"]
	hits := search.Rank([]*vault.Doc{d}, "resolver latency", 1)
	if len(hits) != 1 || hits[0].Section == nil || hits[0].Section.Slug != "troubleshooting" {
		t.Fatalf("%+v", hits)
	}
}

func TestComparePathsOrdersByComponent(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"a/b", "a/b", 0},
		{"a", "a/b", -1},
		{"a/b", "a", 1},
		{"a-b/c", "a/b", 1},
		{"a/b", "a-b/c", -1},
		{"", "a", -1},
		{"a//b", "a/b", -1},
	} {
		if got := vault.ComparePaths(c.a, c.b); got != c.want {
			t.Errorf("ComparePaths(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func FuzzComparePaths(f *testing.F) {
	for _, seed := range [][2]string{{"a/b", "a"}, {"a-b/c", "a/b"}, {"", "/"}, {"x//y", "x/y"}} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		want := slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
		if got := vault.ComparePaths(a, b); got != want {
			t.Fatalf("ComparePaths(%q, %q) = %d, want %d", a, b, got, want)
		}
	})
}

// backdate dates every file under root an hour back, past the window in
// which a note just written is read again at the next build.
func backdate(tb testing.TB, root string) {
	hourAgo := time.Now().Add(-time.Hour)
	if err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, hourAgo, hourAgo)
	}); err != nil {
		tb.Fatal(err)
	}
}

// benchVault is a vault to build in the benchmarks and a fresh loader over
// it: the fixture, or with SVMC_EVAL_VAULT a copy of a real vault, so a
// benchmark that touches a note never writes the vault it was given.
func benchVault(b *testing.B) (string, func() *vault.Loader) {
	if real := os.Getenv("SVMC_EVAL_VAULT"); real != "" {
		root := b.TempDir()
		if err := os.CopyFS(root, os.DirFS(real)); err != nil {
			b.Fatal(err)
		}
		backdate(b, root)
		return root, func() *vault.Loader { return vault.NewLoader(evals.RealConfig(root)) }
	}
	root := tk.FakeVault(b)
	tk.MultisectionDoc(b, root)
	backdate(b, root)
	return root, func() *vault.Loader { return tk.Loader(root) }
}

// BenchmarkIndexBuild is a first build, which reads every note.
func BenchmarkIndexBuild(b *testing.B) {
	_, loader := benchVault(b)
	b.ReportAllocs()
	for b.Loop() {
		loader().Index(false)
	}
}

// BenchmarkIndexRebuild is the check and build after one note changed.
func BenchmarkIndexRebuild(b *testing.B) {
	_, loader := benchVault(b)
	l := loader()
	note := l.Index(false).Docs[0].Path
	at := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		at = at.Add(time.Second)
		if err := os.Chtimes(note, at, at); err != nil {
			b.Fatal(err)
		}
		l.Index(true)
	}
}

// Callers sharing a loader build and read one index at a time (run under
// -race).
func TestLoaderIsSafeForConcurrentUse(t *testing.T) {
	l := tk.Loader(tk.FakeVault(t))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if idx := l.Index(i%2 == 0); len(idx.Docs) == 0 {
				t.Error("empty index")
			}
			l.Invalidate()
			_ = l.Builds()
		})
	}
	wg.Wait()
}

// Past cache_seconds the index is rebuilt only when the vault changed: an
// unchanged vault keeps the same index, and every kind of change gives a new
// one, equal to a first build of the same files, that reads only the note
// the change touched and shares every other doc with the index before it.
func TestIndexRebuildsOnlyWhenTheVaultChanged(t *testing.T) {
	root := tk.FakeVault(t)
	backdate(t, root)
	now := clock.Now
	t.Cleanup(func() { clock.Now = now })
	later := func() time.Time { return time.Now().Add(time.Hour) }
	clock.Now = later
	l := tk.Loader(root)
	idx := l.Index(false)
	if l.Index(false) != idx || l.Index(true) != idx {
		t.Fatal("an unchanged vault was indexed again")
	}
	const probe = "rb-signature-probe"
	note := filepath.Join(root, "03 Runbooks", "Signature Probe.md")
	probeDoc := func(title string) string {
		return "---\ndoc_id: " + probe + "\ntitle: " + title + "\ndoc_type: runbook\nstatus: active\n---\nBody.\n"
	}
	move := func(to string) func() {
		return func() {
			to = filepath.Join(root, to)
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(note, to); err != nil {
				t.Fatal(err)
			}
			note = to
		}
	}
	aliases := filepath.Join(root, ".svmc", "aliases.toml")
	for _, c := range []struct {
		name   string
		change func()
		holds  func(*vault.Index) bool
	}{
		{"a note added", func() { tk.Write(t, note, probeDoc("Signature Probe")) },
			func(idx *vault.Index) bool { return idx.ByDocID[probe] != nil }},
		{"a note edited", func() { tk.Write(t, note, probeDoc("Signature Probe Renamed")) },
			func(idx *vault.Index) bool { return idx.ByDocID[probe].Title == "Signature Probe Renamed" }},
		{"a note renamed", move("03 Runbooks/Signature Probe Moved.md"),
			func(idx *vault.Index) bool { return idx.ByDocID[probe].Stem() == "Signature Probe Moved" }},
		{"a note moved into the archive", move("99 Archive/Signature Probe.md"),
			func(idx *vault.Index) bool {
				return idx.ByDocID[probe].Archived && slices.Contains(idx.Archived, idx.ByDocID[probe])
			}},
		{"a note moved out of the archive", move("03 Runbooks/Signature Probe.md"),
			func(idx *vault.Index) bool { return slices.Contains(idx.Docs, idx.ByDocID[probe]) }},
		{"the aliases file changed", func() { tk.Write(t, aliases, tk.Read(t, aliases)+"\"probe\" = \""+probe+"\"\n") },
			func(idx *vault.Index) bool { return idx.Aliases["probe"] == probe }},
		{"a project folder added", func() {
			tk.Write(t, filepath.Join(root, "01 Projects", "Example Site", "index.md"), "# Example Site\n")
		},
			func(idx *vault.Index) bool { return slices.Contains(idx.Projects, "Example Site") }},
		{"a note deleted", func() {
			if err := os.Remove(note); err != nil {
				t.Fatal(err)
			}
		}, func(idx *vault.Index) bool { return idx.ByDocID[probe] == nil }},
	} {
		c.change()
		next := l.Index(false)
		if next == idx || !c.holds(next) {
			t.Fatalf("%s: not indexed again", c.name)
		}
		if fresh := tk.Loader(root).Index(false); !reflect.DeepEqual(next, fresh) {
			t.Fatalf("%s: the rebuilt index differs from a first build", c.name)
		}
		for _, d := range idx.WithArchived() {
			if d.DocID != probe && !slices.Contains(next.WithArchived(), d) {
				t.Fatalf("%s: %s was read again", c.name, d.DocID)
			}
		}
		if l.Index(false) != next {
			t.Fatalf("%s: indexed again with no further change", c.name)
		}
		idx = next
	}

	// A note read within racyWindow of its modification is read again at
	// each check until it is older, so a rewrite that keeps its size and
	// time is seen.
	tk.Write(t, note, probeDoc("Signature Probe A"))
	info, err := os.Stat(note)
	if err != nil {
		t.Fatal(err)
	}
	clock.Now = func() time.Time { return info.ModTime().Add(time.Second) }
	if l.Index(false).ByDocID[probe].Title != "Signature Probe A" {
		t.Fatal("an added note was not indexed")
	}
	tk.Write(t, note, probeDoc("Signature Probe B"))
	if err := os.Chtimes(note, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if l.Index(false).ByDocID[probe].Title != "Signature Probe B" {
		t.Fatal("a same-size rewrite of a racy note kept its first text")
	}
	clock.Now = later
	settled := l.Index(false)
	if l.Index(false) != settled {
		t.Fatal("a note past racyWindow was read again")
	}
}
