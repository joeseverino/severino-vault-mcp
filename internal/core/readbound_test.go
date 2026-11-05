package core_test

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

// longDoc writes a doc whose body is exactly chars characters, multibyte
// ones among them so a byte count would cross the bound first: a lead, then
// H2 sections, the last padded to the length. It ends without a newline, so
// the index's body is the same text.
func longDoc(t *testing.T, root string, chars int) string {
	t.Helper()
	body := "Lead says what the doc is for.\n\n## Install\n\nStep one, café.\n\n## Operate\n\nDaily work.\n\n## Archive\n\n"
	pad := chars - utf8.RuneCountInString(body)
	body += strings.Repeat("é", pad%10) + strings.Repeat("\nOps notes", pad/10)
	if utf8.RuneCountInString(body) != chars {
		t.Fatalf("body is %d chars, want %d", utf8.RuneCountInString(body), chars)
	}
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Long Ops.md"), `
doc_id: rb-long-ops
title: Long Ops
doc_type: runbook
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, body)
	return body
}

func TestReadDocReturnsABodyAtTheBoundWhole(t *testing.T) {
	root := tk.FakeVault(t)
	body := longDoc(t, root, core.BoundedBodyChars)
	r := core.ReadDoc(tk.Vault(root), "rb-long-ops", core.ReadArgs{})
	if strings.TrimSuffix(r.Str("body"), "\n") != strings.TrimSuffix(body, "\n") || r.Has("truncated") || r.Has("outline") || r.Has("lead") {
		t.Fatalf("a body of %d chars is read whole: %d chars, truncated=%v", core.BoundedBodyChars, utf8.RuneCountInString(r.Str("body")), r.Has("truncated"))
	}
}

func TestReadDocPastTheBoundAnswersWithTheOutlineAndLead(t *testing.T) {
	root := tk.FakeVault(t)
	body := longDoc(t, root, core.BoundedBodyChars+1)
	v := tk.Vault(root)
	r := core.ReadDoc(v, "rb-long-ops", core.ReadArgs{})
	if r.Has("body") || !r.Bool("truncated") || !r.Bool("body_released") || r.Str("lead") != "Lead says what the doc is for.\n" ||
		r.Str("doc_id") != "rb-long-ops" || r.Str("title") != "Long Ops" {
		t.Fatalf("truncated=%v body=%d chars lead=%q", r.Bool("truncated"), utf8.RuneCountInString(r.Str("body")), r.Str("lead"))
	}
	var slugs []string
	for _, e := range tk.Hits(r, "outline") {
		slugs = append(slugs, e.Str("section"))
		if e.Has("body") {
			t.Fatal("the outline carries no text")
		}
	}
	if len(slugs) < 4 || !slices.Equal(slugs[:4], []string{"overview", "install", "operate", "archive-part-1"}) {
		t.Fatal(slugs)
	}
	steps := strings.Join(strs(r, "next_steps"), "\n")
	if !strings.Contains(steps, `read_doc(doc_id="rb-long-ops", sections=["install"])`) ||
		!strings.Contains(steps, `read_doc(doc_id="rb-long-ops", fields=["body"])`) {
		t.Fatal(steps)
	}
	whole := core.ReadDoc(v, "rb-long-ops", core.ReadArgs{Fields: []string{"body"}})
	if strings.TrimSuffix(whole.Str("body"), "\n") != strings.TrimSuffix(body, "\n") || whole.Has("truncated") {
		t.Fatal("fields=[\"body\"] returns the whole body")
	}
	full := core.ReadDoc(v, "rb-long-ops", core.ReadArgs{Full: true})
	if full.Str("body") != whole.Str("body") || full.Has("truncated") {
		t.Fatal("the CLI's full view returns the whole body")
	}
	part := core.ReadDoc(v, "rb-long-ops", core.ReadArgs{Sections: []string{"3"}})
	if got, _ := tk.Get(part, "sections.0.body").(string); got != "## Operate\n\nDaily work.\n" && got != "## Operate\n\nDaily work." {
		t.Fatal(jsonx.Compact(part))
	}
}

func TestReadDocOutlineSizesAreWhatEachSectionReadReturns(t *testing.T) {
	root := tk.FakeVault(t)
	longDoc(t, root, core.BoundedBodyChars+500)
	v := tk.Vault(root)
	r := core.ReadDoc(v, "rb-long-ops", core.ReadArgs{Fields: []string{"outline"}})
	read := func(ref string) int {
		s := core.ReadDoc(v, "rb-long-ops", core.ReadArgs{Sections: []string{ref}})
		text, _ := tk.Get(s, "sections.0.body").(string)
		return utf8.RuneCountInString(text)
	}
	for _, e := range tk.Hits(r, "outline") {
		want := 0
		if e.Has("parts") {
			// A run of parts is the sum of reading each part by position.
			for p := tk.Get(e, "first_position").(int); p <= tk.Get(e, "last_position").(int); p++ {
				want += read(strconv.Itoa(p))
			}
		} else {
			want = read(e.Str("section"))
		}
		if tk.Get(e, "chars") != want {
			t.Errorf("%s: outline says %v chars, the read returns %d", e.Str("section"), tk.Get(e, "chars"), want)
		}
	}
}

func TestReadDocRefusesAnAmbiguousSectionWithCandidates(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Twin Ops.md"), `
doc_id: rb-twin-ops
title: Twin Ops
doc_type: runbook
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, "## A\n\n### Shape\n\none\n\n## B\n\n### Shape\n\ntwo\n")
	r := core.ReadDoc(tk.Vault(root), "rb-twin-ops", core.ReadArgs{Sections: []string{"Shape"}})
	if r.Has("sections") || r.Bool("body_released") || !slices.Equal(strs(r, "candidates"), []string{"a-shape", "b-shape"}) ||
		!strings.Contains(r.Str("section_error"), `"Shape" names 2 sections`) {
		t.Fatal(jsonx.Compact(r))
	}
	one := core.ReadDoc(tk.Vault(root), "rb-twin-ops", core.ReadArgs{Sections: []string{"b-shape"}})
	if got, _ := tk.Get(one, "sections.0.body").(string); !strings.Contains(got, "two") || strings.Contains(got, "one") {
		t.Fatal(jsonx.Compact(one))
	}
}

func TestReadDocNamesASectionByTextPathSlugPrefixOrPosition(t *testing.T) {
	root := tk.FakeVault(t)
	tk.MultisectionDoc(t, root)
	v := tk.Vault(root)
	for _, ref := range []string{"Troubleshooting", "troubleshooting", "trouble", "3"} {
		r := core.ReadDoc(v, "rb-backup-ops", core.ReadArgs{Sections: []string{ref}})
		if tk.Get(r, "sections.0.section") != "troubleshooting" || r.Has("section_error") {
			t.Errorf("%q: %s", ref, jsonx.Compact(r))
		}
	}
	r := core.ReadDoc(v, "rb-backup-ops", core.ReadArgs{Sections: []string{"1"}})
	if body, _ := tk.Get(r, "sections.0.body").(string); !strings.HasPrefix(body, "Overview line") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := core.ReadDoc(v, "rb-backup-ops", core.ReadArgs{Sections: []string{"4"}}); !r.Has("available_sections") || r.Has("sections") {
		t.Fatal(jsonx.Compact(r))
	}
}

// strs is o[k] as strings, a []string or the []any JSON decodes to.
func strs(o *jsonx.Obj, k string) []string {
	v, _ := o.Get(k)
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			s, _ := e.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

// A heading that splits into hundreds of parts is one outline entry in
// every answer that carries the outline, every part still reads by slug or
// position, and the bounded answer stays inside its budget however many
// sections the doc has.
func TestReadDocOutlineCollapsesPartsEverywhereAndStaysInBudget(t *testing.T) {
	root := tk.FakeVault(t)
	var b strings.Builder
	b.WriteString("Lead line.\n\n## Lessons\n\n")
	for range 4000 {
		b.WriteString("- lesson " + strings.Repeat("word ", 40) + "\n")
	}
	const headings = 400
	for i := range headings {
		b.WriteString("\n## Heading number " + strings.Repeat("x", 20) + strings.Repeat("y", i%7) + " " + strconv.Itoa(i) + "\n\nText.\n")
	}
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Many Parts.md"), `
doc_id: rb-many-parts
title: Many Parts
doc_type: runbook
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, b.String())
	v := tk.Vault(root)
	full := tk.Hits(core.ReadDoc(v, "rb-many-parts", core.ReadArgs{Fields: []string{"outline"}}), "outline")
	// The lead, the split heading, and each other heading: one entry apiece.
	if len(full) != 2+headings {
		t.Fatalf("the full outline has %d entries for %d headings and a lead", len(full), 1+headings)
	}
	first := full[1]
	parts := tk.Get(first, "parts").(int)
	if parts < 100 || first.Str("heading_path") != "Lessons" || first.Str("first_part") != "lessons-part-1" ||
		first.Str("last_part") != "lessons-part-"+strconv.Itoa(parts) ||
		tk.Get(first, "first_position") != 2 || tk.Get(first, "last_position") != parts+1 {
		t.Fatal(jsonx.Compact(first))
	}
	// A position still counts parts: the heading after the run is at the
	// position after its last part.
	after := core.ReadDoc(v, "rb-many-parts", core.ReadArgs{Sections: []string{strconv.Itoa(parts + 2)}})
	if tk.Get(after, "sections.0.section") != full[2].Str("section") {
		t.Fatalf("position %d reads %v, want %s", parts+2, tk.Get(after, "sections.0.section"), full[2].Str("section"))
	}
	for _, ref := range []string{first.Str("last_part"), strconv.Itoa(tk.Get(first, "last_position").(int))} {
		s := core.ReadDoc(v, "rb-many-parts", core.ReadArgs{Sections: []string{ref}})
		if tk.Get(s, "sections.0.section") != first.Str("last_part") {
			t.Errorf("%s: %s", ref, jsonx.Compact(s)[:200])
		}
	}

	r := core.ReadDoc(v, "rb-many-parts", core.ReadArgs{})
	if !r.Bool("truncated") {
		t.Fatal(jsonx.Compact(r))
	}
	outline := tk.Hits(r, "outline")
	if len(outline) == 0 || len(outline) >= len(full) {
		t.Fatalf("bounded outline has %d entries of %d", len(outline), len(full))
	}
	for i, e := range outline {
		if jsonx.Compact(e) != jsonx.Compact(full[i]) {
			t.Fatalf("bounded entry %d is %s, the full outline's %s", i, jsonx.Compact(e), jsonx.Compact(full[i]))
		}
	}
	raw, _ := r.Get("outline")
	if got := len(r.Str("lead")) + len(jsonx.Compact(raw)); got > core.BoundedAnswerChars {
		t.Fatalf("lead and outline take %d chars, budget %d", got, core.BoundedAnswerChars)
	}
	steps := strings.Join(strs(r, "next_steps"), "\n")
	if !strings.Contains(steps, "one part of a split heading") ||
		!strings.Contains(steps, strconv.Itoa(len(full)-len(outline))+" more sections are not listed") {
		t.Fatal(steps)
	}

	miss := core.ReadDoc(v, "rb-many-parts", core.ReadArgs{Sections: []string{"no-such-heading"}})
	if got := tk.Hits(miss, "available_sections"); len(got) != len(full) || jsonx.Compact(got[1]) != jsonx.Compact(first) {
		t.Fatalf("a section miss lists %d available sections, the outline %d", len(got), len(full))
	}
}

// logNote writes a bounded note of top-level bullets under one heading,
// each made by line(i), and returns the bounded read.
func logNote(t *testing.T, docID string, line func(i int) string) *jsonx.Obj {
	t.Helper()
	root := tk.FakeVault(t)
	var b strings.Builder
	b.WriteString("What the note holds.\n\n## Entries\n\n")
	for i := 0; utf8.RuneCountInString(b.String()) <= core.BoundedBodyChars; i++ {
		b.WriteString("- " + line(i) + "\n")
	}
	tk.Doc(t, filepath.Join(root, "02 Infrastructure", docID+".md"), `
doc_id: `+docID+`
title: `+docID+`
doc_type: architecture_note
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, b.String())
	r := core.ReadDoc(tk.Vault(root), docID, core.ReadArgs{})
	if !r.Bool("truncated") {
		t.Fatal(jsonx.Compact(r))
	}
	return r
}

// A bounded read of a log of dated entries names the log_entries list and
// how many entries are open, which no outline shows.
func TestReadDocOfALogNamesItsOpenEntries(t *testing.T) {
	entries, open := 0, 0
	r := logNote(t, "infra-example-log", func(i int) string {
		entries++
		text := "2026-10-" + strconv.Itoa(10+i%20) + " · worker · example · lesson " + strconv.Itoa(i) + " " + strings.Repeat("word ", 12)
		if i%3 == 0 {
			return text + "→ fixed: abc1234"
		}
		open++
		return text
	})
	steps := strs(r, "next_steps")
	want := `log_entries(doc_id="infra-example-log") for its ` + strconv.Itoa(open) + " open entries"
	if len(steps) == 0 || !strings.HasPrefix(steps[0], want) {
		t.Fatalf("want a first step starting %q, got %q (%d entries)", want, steps, entries)
	}
}

// A note of undated bullets, as a queue note's items are, is no log: the
// queue tool reads those, never log_entries.
func TestReadDocOfUndatedBulletsNamesNoLog(t *testing.T) {
	r := logNote(t, "infra-example-queue", func(i int) string {
		return "[ ] ex-" + strconv.Itoa(i) + " ship the piece " + strings.Repeat("word ", 12) + "⏫ 📅 2026-11-0" + strconv.Itoa(1+i%9)
	})
	if steps := strings.Join(strs(r, "next_steps"), "\n"); strings.Contains(steps, "log_entries") {
		t.Fatal(steps)
	}
}

// reportDoc writes a doc of a lead, a brief and the given H2 sections, in
// that order, and returns its body.
func reportDoc(t *testing.T, root, docID string, entries ...string) string {
	t.Helper()
	body := "# A report\n\n## Brief\n\n" + strings.Repeat("What was asked, and why. ", 60) + "\n"
	for _, e := range entries {
		body += "\n" + e
	}
	body = strings.TrimSuffix(body, "\n")
	tk.Doc(t, filepath.Join(root, "04 Reference", docID+".md"), `
doc_id: `+docID+`
title: Report `+docID+`
doc_type: reference
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, body)
	return body
}

func entry(heading string, words int) string {
	return "## " + heading + "\n\n" + strings.Repeat("Done and found. ", words) + "\n\n### Gates\n\ncheck exit 0\n"
}

// An append-only doc, whose last H2 headings repeat one heading stamped with
// an ISO 8601 date-time, reads by default as its newest entry, whole however
// many parts it splits into, with the outline and the calls for the rest.
func TestReadDocOfAnAppendOnlyDocReturnsItsNewestEntry(t *testing.T) {
	root := tk.FakeVault(t)
	newest := entry("Update 2026-10-31 04:47:43", 300)
	body := reportDoc(t, root, "report-entries", entry("Update 2026-10-30 22:15:37", 300), newest)
	v := tk.Vault(root)
	r := core.ReadDoc(v, "report-entries", core.ReadArgs{})
	secs := tk.Hits(r, "sections")
	if r.Has("body") || !r.Bool("truncated") || !r.Bool("body_released") || len(secs) != 1 || !r.Has("outline") || r.Str("lead") != "# A report\n" {
		t.Fatalf("keys %v", r.Keys())
	}
	got := secs[0].Str("body")
	if got != strings.TrimSuffix(newest, "\n") || secs[0].Str("heading_path") != "Update 2026-10-31 04:47:43" {
		t.Fatalf("newest entry: %d chars, want %d; heading_path %q", utf8.RuneCountInString(got), utf8.RuneCountInString(newest), secs[0].Str("heading_path"))
	}
	again := tk.Hits(core.ReadDoc(v, "report-entries", core.ReadArgs{Sections: []string{secs[0].Str("section")}}), "sections")
	if len(again) != 1 || again[0].Str("body") != got {
		t.Fatalf("section %q does not read the same entry back", secs[0].Str("section"))
	}
	steps := strings.Join(strs(r, "next_steps"), "\n")
	if !strings.Contains(steps, `read_doc(doc_id="report-entries", sections=["Update 2026-10-30 22:15:37"])`) ||
		!strings.Contains(steps, `read_doc(doc_id="report-entries", fields=["body"])`) {
		t.Fatal(steps)
	}
	for name, a := range map[string]core.ReadArgs{
		"fields body":       {View: core.View{Fields: []string{"body"}}},
		"fields title body": {View: core.View{Fields: []string{"title", "body"}}},
		"the CLI's view":    {View: core.View{Full: true}},
	} {
		if w := core.ReadDoc(v, "report-entries", a); w.Str("body") != body || w.Has("truncated") || w.Has("sections") {
			t.Errorf("%s returns the whole body: %d chars, want %d", name, utf8.RuneCountInString(w.Str("body")), utf8.RuneCountInString(body))
		}
	}
}

// A doc that only looks dated reads whole: a date without a clock time, an
// invalid stamp, stamps going back in time, and a doc of entries alone.
func TestReadDocOfADocThatOnlyLooksDatedReadsWhole(t *testing.T) {
	root := tk.FakeVault(t)
	cases := map[string][]string{
		"date only":     {entry("Notes 2026-10-30", 300), entry("Notes 2026-10-31", 300)},
		"invalid stamp": {entry("Run 2026-10-30 10:00", 300), entry("Run 2026-13-45 10:00", 300)},
		"newest first":  {entry("Run 2026-10-31 10:00", 300), entry("Run 2026-10-30 10:00", 300)},
		"undated last":  {entry("Run 2026-10-30 10:00", 300), entry("Wrap-up", 300)},
	}
	i := 0
	for name, entries := range cases {
		i++
		id := "report-looks-dated-" + strconv.Itoa(i)
		body := reportDoc(t, root, id, entries...)
		if r := core.ReadDoc(tk.Vault(root), id, core.ReadArgs{}); r.Str("body") != body || r.Has("sections") {
			t.Errorf("%s: keys %v", name, r.Keys())
		}
	}
	only := "Lead.\n\n" + entry("Run 2026-10-30 10:00", 300) + "\n" + entry("Run 2026-10-31 10:00", 300)
	only = strings.TrimSuffix(only, "\n")
	tk.Doc(t, filepath.Join(root, "04 Reference", "only-entries.md"), `
doc_id: report-only-entries
title: Only Entries
doc_type: reference
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, only)
	if r := core.ReadDoc(tk.Vault(root), "report-only-entries", core.ReadArgs{}); r.Str("body") != only {
		t.Errorf("a doc of entries alone reads whole: keys %v", r.Keys())
	}
}

// A one-entry report whose brief is short reads whole, since the entry,
// outline and lead would be the longer answer.
func TestReadDocOfAnAppendOnlyDocReadsWholeWhenThatIsShorter(t *testing.T) {
	root := tk.FakeVault(t)
	body := "# A report\n\n## Brief\n\nWhat was asked.\n\n" + strings.TrimSuffix(entry("Update 2026-10-31 04:47:43", 300), "\n")
	tk.Doc(t, filepath.Join(root, "04 Reference", "report-one-entry.md"), `
doc_id: report-one-entry
title: Report One Entry
doc_type: reference
system: Example
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
`, body)
	r := core.ReadDoc(tk.Vault(root), "report-one-entry", core.ReadArgs{})
	if r.Str("body") != body || r.Has("sections") {
		t.Fatalf("keys %v", r.Keys())
	}
}
