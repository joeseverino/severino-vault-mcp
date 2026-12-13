package write_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

func linkDoc(t *testing.T, sensitivity string) (string, string) {
	root := tk.Dir(t)
	p := filepath.Join(root, "02 Infrastructure", "doc.md")
	tk.Write(t, p, "---\ndoc_id: report-link-test\ntitle: Link Test\ndoc_type: architecture_note\nsystem: test\n"+
		"environment: other\nstatus: active\nsensitivity: "+sensitivity+"\nlast_reviewed: 2026-01-01\n---\n\n"+
		"Open [Dashboard](https://old.example \"legacy note\").\n")
	return root, p
}

func addFM(root, rel, docID, title, docType, status, env, sens string, p *schema.Profile) *jsonx.Obj {
	return write.SetFrontmatter(tk.Loader(root), rel, write.With("doc_id", docID, "title", title, "doc_type", docType, "system", "gt",
		"environment", env, "status", status, "sensitivity", sens), p)
}

func TestWritePathValidatesAgainstTheHandedProfile(t *testing.T) {
	root := tk.Dir(t)
	tk.Write(t, filepath.Join(root, "03 Runbooks", "cs6250.md"), "# CS6250\n")
	if r := addFM(root, "03 Runbooks/cs6250.md", "course-cs6250", "CS6250", "course", "active", "gatech", "internal", schema.Labs); r.Bool("ok") || !strings.Contains(r.Str("error"), "doc_type") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := addFM(root, "03 Runbooks/cs6250.md", "course-cs6250", "CS6250", "course", "active", "gatech", "internal", schema.Education); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestAddFrontmatterTaskRetrofitRidesTheTaskContract(t *testing.T) {
	root := tk.Dir(t)
	tk.Write(t, filepath.Join(root, "07 Backlog", "loose-todo.md"), "# Loose todo\n")
	l := tk.Loader(root)
	task := func(docID, title, status string) write.Changes {
		return write.With("doc_id", docID, "title", title, "doc_type", "task", "system", "backlog", "status", status)
	}
	if r := write.SetFrontmatter(l, "07 Backlog/loose-todo.md", task("task-loose-todo", "Loose todo", "open"), schema.Labs); r.Bool("ok") {
		t.Fatal("labs declares no tasks", jsonx.Compact(r))
	}
	r := write.SetFrontmatter(l, "07 Backlog/loose-todo.md", task("task-loose-todo", "Loose todo", "open"), tk.TaskProfile())
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	text := tk.Read(t, filepath.Join(root, "07 Backlog", "loose-todo.md"))
	for _, want := range []string{"doc_type: task", "status: open", "effort: S", "priority: med"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(text, "environment:") || strings.Contains(text, "sensitivity:") {
		t.Fatal(text)
	}
	tk.Write(t, filepath.Join(root, "07 Backlog", "bad.md"), "# Bad\n")
	bad := write.SetFrontmatter(l, "07 Backlog/bad.md", task("task-bad", "Bad", "deprecated"), tk.TaskProfile())
	if bad.Bool("ok") || !strings.Contains(bad.Str("error"), "task lifecycle") {
		t.Fatal(jsonx.Compact(bad))
	}
}

func TestPathGuardsRefuseEscapesAndUnindexedDirs(t *testing.T) {
	root := tk.Dir(t)
	tk.Write(t, filepath.Join(root, "Elsewhere", "x.md"), "# X\n")
	l := tk.Loader(root)
	if r := write.TouchReviewed(l, "../outside.md", schema.Labs); !strings.Contains(r.Str("error"), "escapes vault root") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := write.TouchReviewed(l, "Elsewhere/x.md", schema.Labs); !strings.Contains(r.Str("error"), "outside the indexed dirs") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestEveryWriterRefusesTheReadOnlyFolders(t *testing.T) {
	root := tk.Dir(t)
	writeup := filepath.Join(root, "05 Writeups", "example-article", "index.md")
	tk.Write(t, writeup, "---\ntitle: Example Article\npublished: true\n---\n\n# Example Article\n\n## Body\n\n"+
		"See [site](https://old.example).\n")
	inbox := filepath.Join(root, "00 Inbox", "capture.md")
	tk.Write(t, inbox, "---\ndoc_id: inbox-20260101-120000\ncreated: 2026-01-01 12:00:00\n---\n\nA capture.\n")
	before := tk.Read(t, writeup) + tk.Read(t, inbox)
	l := tk.Loader(root)
	refused := func(name string, r *jsonx.Obj) {
		t.Helper()
		e := r.Str("error")
		if r.Bool("ok") || !strings.Contains(e, "read-only") || !strings.Contains(e, "\"05 Writeups\"") || !strings.Contains(e, "\"00 Inbox\"") {
			t.Fatalf("%s: %s", name, jsonx.Compact(r))
		}
	}
	refused("set_frontmatter", write.SetFrontmatter(l, "05 Writeups/example-article/index.md", write.With("status", "active"), schema.Labs))
	refused("touch_reviewed", write.TouchReviewed(l, "00 Inbox/capture.md", schema.Labs))
	refused("create", write.CreateDoc(l, "00 Inbox/new.md", "body\n",
		write.With("doc_id", "note-new", "title", "New", "doc_type", "architecture_note", "system", "example"), schema.Labs))
	refused("edit_section", write.EditSection(l, "05 Writeups/example-article/index.md", "Body", "new\n", false, schema.Labs))
	if r := write.BackfillAliases(l); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	if tk.Read(t, writeup)+tk.Read(t, inbox) != before {
		t.Fatal("a read-only file changed")
	}
}

func TestBackfillAliasesSetsTitleAliasIdempotently(t *testing.T) {
	root := tk.Dir(t)
	proj := filepath.Join(root, "01 Projects", "sitedrift")
	tk.Write(t, filepath.Join(proj, "index.md"), "---\ndoc_id: project-sitedrift\ntitle: 'sitedrift: DEV/LIVE compare & SEO'\n"+
		"doc_type: decision_record\nsystem: tools\nenvironment: local_mac\nstatus: active\nsensitivity: internal\n---\n\nbody\n")
	r := write.BackfillAliases(tk.Loader(root))
	upd, _ := r.Get("updated")
	if !r.Bool("ok") || len(upd.([]string)) != 1 || upd.([]string)[0] != "01 Projects/sitedrift/index.md" {
		t.Fatal(jsonx.Compact(r))
	}
	fm, _ := frontmatter.Read(filepath.Join(proj, "index.md"))
	if jsonx.Compact(func() any { v, _ := fm.Get("aliases"); return v }()) != `["sitedrift: DEV/LIVE compare & SEO"]` {
		t.Fatal(jsonx.Compact(fm))
	}
	r2 := write.BackfillAliases(tk.Loader(root))
	if upd2, _ := r2.Get("updated"); len(upd2.([]string)) != 0 {
		t.Fatal("not idempotent")
	}
}

func TestTouchReviewedIsANoOpWhenAlreadyToday(t *testing.T) {
	root := tk.Dir(t)
	p := filepath.Join(root, "03 Runbooks", "x.md")
	tk.Write(t, p, "---\ndoc_id: rb-x\nlast_reviewed: "+clock.TodayISO()+"\n---\n\nbody\n")
	if r := write.TouchReviewed(tk.Loader(root), "03 Runbooks/x.md", schema.Labs); !r.Bool("no_op") {
		t.Fatal(jsonx.Compact(r))
	}
	if info, _ := os.Stat(p); info.Size() == 0 {
		t.Fatal("file emptied")
	}
}

func TestFrontmatterWritersRefuseTraversalAndEscapingSymlinks(t *testing.T) {
	root, _ := linkDoc(t, "internal")
	outside := filepath.Join(filepath.Dir(root), "outside-doc.md")
	tk.Write(t, outside, "# outside\n")
	t.Cleanup(func() { _ = os.Remove(outside) })
	if err := os.Symlink(outside, filepath.Join(root, "02 Infrastructure", "link.md")); err != nil {
		t.Fatal(err)
	}
	l := tk.Loader(root)
	for _, rel := range []string{"../outside-doc.md", "02 Infrastructure/../../outside-doc.md", "02 Infrastructure/link.md"} {
		for name, r := range map[string]*jsonx.Obj{
			"touch": write.TouchReviewed(l, rel, schema.Labs),
			"set":   write.SetFrontmatter(l, rel, write.With("title", "Changed"), schema.Labs),
		} {
			if r.Bool("ok") {
				t.Fatalf("%s(%q) accepted: %s", name, rel, jsonx.Compact(r))
			}
		}
	}
	if got := tk.Read(t, outside); got != "# outside\n" {
		t.Fatalf("outside file changed: %q", got)
	}
}

// An update refuses any problem by validate's rules that the block it would
// write has and the block before did not, so no write leaves a doc failing
// validate in a way it didn't before; a problem already there stays
// editable around.
func TestAnUpdateRefusesEveryProblemItIntroduces(t *testing.T) {
	root := tk.Dir(t)
	l := tk.Loader(root)
	front := func(docType string) string {
		return "doc_id: note-example\ntitle: Example\ndoc_type: " + docType + "\nsystem: example\nenvironment: other\nstatus: active\nsensitivity: internal"
	}
	runbook := "03 Runbooks/Example.md"
	tk.Doc(t, filepath.Join(root, runbook), front("runbook"), "# Example\n")
	for _, c := range []struct {
		name string
		rel  string
		with write.Changes
		want string
	}{
		{"kind on a runbook", runbook, write.With(schema.ReportKindField, "audit"), "kind only applies to doc_type \"report\""},
		{"a report without its kind", "03 Runbooks/Reports/Example.md", write.With("doc_type", schema.ReportDocType), "missing required field: kind"},
		{"a report outside a Reports folder", runbook, write.With("doc_type", schema.ReportDocType, schema.ReportKindField, "audit"), "lives in a \"Reports\" folder"},
	} {
		full := filepath.Join(root, c.rel)
		if c.rel != runbook {
			tk.Doc(t, full, front("runbook"), "# Example\n")
		}
		before := tk.Read(t, full)
		r := write.SetFrontmatter(l, c.rel, c.with, schema.Labs)
		if r.Bool("ok") || !strings.Contains(r.Str("error"), c.want) {
			t.Errorf("%s: %s", c.name, jsonx.Compact(r))
		}
		if tk.Read(t, full) != before {
			t.Errorf("%s: a refused update wrote the file", c.name)
		}
	}

	// A doc already failing validate (a runbook in a Reports folder, an
	// unknown environment) still takes an edit that adds nothing new.
	legacy := "03 Runbooks/Reports/Legacy.md"
	tk.Doc(t, filepath.Join(root, legacy), strings.NewReplacer("note-example", "note-legacy", "environment: other", "environment: moon").Replace(front("runbook")), "# Legacy\n")
	if r := write.SetFrontmatter(l, legacy, write.With("title", "Legacy Notes"), schema.Labs); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestABlockCreateNamesEveryProblemAtOnce(t *testing.T) {
	root := tk.Dir(t)
	for _, id := range []string{"report-pick-a-broker", "report-pick-a-store", "note-pick-a-name"} {
		tk.Doc(t, filepath.Join(root, "02 Infrastructure", id+".md"), "doc_id: "+id+"\ntitle: "+id+
			"\ndoc_type: decision_record\nsystem: homelab\nenvironment: other\nstatus: active\nsensitivity: internal\nlast_reviewed: 2026-01-01", "# "+id+"\n")
	}
	p := filepath.Join(root, "02 Infrastructure", "pick-a-queue.md")
	tk.Write(t, p, "# Pick A Queue\n")
	r := write.SetFrontmatter(tk.Loader(root), "02 Infrastructure/pick-a-queue.md",
		write.With("title", "Pick A Queue", "doc_type", "decision_record", "sensitivity", "secret").Unsetting("tags"), schema.Labs)
	msg := r.Str("error")
	for _, want := range []string{
		"no frontmatter yet; creating one needs doc_id, system",
		"doc_id is needed: it starts with one of " + pystr.Quoted(schema.Labs.DocIDPrefixes),
		`decision_record docs here use "report-" (2 of 3)`,
		`sensitivity "secret" not in`,
		"no frontmatter yet; unset only applies to an update",
	} {
		if r.Bool("ok") || !strings.Contains(msg, want) {
			t.Errorf("want %q in %s", want, jsonx.Compact(r))
		}
	}
	for _, unwanted := range []string{"must start with", "missing required field"} {
		if strings.Contains(msg, unwanted) {
			t.Errorf("an absent field is named once, not as %q: %s", unwanted, msg)
		}
	}
	if tk.Read(t, p) != "# Pick A Queue\n" {
		t.Fatal("refused create wrote the file")
	}
}
