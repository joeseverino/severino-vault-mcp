package search_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/gate"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/search"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

// A word few sections hold outweighs one most of them hold.
func TestBM25ARareWordOutweighsACommonOne(t *testing.T) {
	var docs []*vault.Doc
	for _, id := range []string{"a", "b", "c", "d"} {
		docs = append(docs, doc("note-"+id, "Note "+id, "", gate.Internal, "## Body\n\nThe server restarts nightly.\n"))
	}
	rare := doc("note-rare", "Rare", "", gate.Internal, "## Body\n\nThe zebrafish tank.\n")
	docs = append(docs, rare)
	hits := search.Rank(docs, "server zebrafish", 10)
	if len(hits) != 5 || hits[0].Doc != rare {
		t.Fatalf("want the rare word's doc first of five, got %v", hits)
	}
}

// A doc is one hit, at the section that scored best.
func TestBM25RanksADocOnceAtItsBestSection(t *testing.T) {
	d := doc("rb-restore", "Restore", "", gate.Internal,
		"## Overview\n\nBackups run nightly.\n\n## Restore a snapshot\n\nPick the snapshot, then restore it.\n")
	hits := search.Rank([]*vault.Doc{d}, "restore snapshot", 10)
	if len(hits) != 1 || hits[0].Section == nil || hits[0].Section.Heading != "Restore a snapshot" {
		t.Fatalf("got %+v", hits)
	}
}

// A restricted doc ranks on its title and metadata alone.
func TestBM25NeverReadsARestrictedBody(t *testing.T) {
	d := doc("rb-ca", "Certificate Authority", "pki", gate.Restricted,
		"## Root key\n\nThe zebrafish passphrase lives offline.\n")
	if hits := search.Rank([]*vault.Doc{d}, "zebrafish passphrase", 5); len(hits) != 0 {
		t.Fatalf("restricted body ranked: %v", hits)
	}
	hits := search.Rank([]*vault.Doc{d}, "certificate authority", 5)
	if len(hits) != 1 || hits[0].Section != nil {
		t.Fatalf("want the doc on its title with no section, got %+v", hits)
	}
}

// longEntries is a heading long enough that the index hard-wraps it into
// parts: n one-line entries of filler.
func longEntries(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "- 2026-01-%02d · worker · example-repo · the build ran and the check passed as before.\n", i%28+1)
	}
	return b.String()
}

// Every line of a hard-wrapped heading's later parts is scored, the first
// one too, since only the first part opens with the heading line.
func TestBM25ScoresTheFirstLineOfALaterPart(t *testing.T) {
	body := "## Entries\n\n" + longEntries(60)
	secs := sections.Parse(body, 1)
	if len(secs) < 2 || secs[1].Part != 2 {
		t.Fatalf("fixture is not hard-wrapped: %d sections", len(secs))
	}
	first, _, _ := strings.Cut(secs[1].Body, "\n")
	body = strings.Replace(body, first, first+" zebrafish", 1)
	d := doc("log-example", "Example Log", "", gate.Internal, body)
	if hits := search.Rank([]*vault.Doc{d}, "zebrafish", 5); len(hits) != 1 {
		t.Fatalf("the word on the later part's first line did not score: %+v", hits)
	}
}

func ids(hits []search.Hit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Doc.DocID)
	}
	return out
}

// logDoc is a long append-only log: one heading of filler entries, hard-wrapped
// into many parts, with entry spliced in among them.
func logDoc(entry string) *vault.Doc {
	filler := strings.SplitAfter(longEntries(400), "\n")
	body := "## Entries\n\n" + strings.Join(filler[:200], "") + entry + "\n" + strings.Join(filler[200:], "")
	return doc("log-example", "Example Log", "", gate.Internal, body)
}

// A text search weighs a long log's one heading as the long text it is, so
// the short runbook a query is about outranks the log's one dense entry,
// and the log's hit still points at that entry's part.
func TestATextRankingWeighsAHardWrappedHeadingAsOneSection(t *testing.T) {
	entry := "- 2026-01-15 · worker · example-repo · rotate the relay password: the relay credentials rotate with the relay password script."
	log := logDoc(entry)
	runbook := doc("rb-mail", "Mail", "", gate.Internal,
		"## Overview\n\nThe mail service.\n\n## Credentials\n\nTo rotate the relay password, run the script; the credentials change with it.\n\n"+longEntries(15))
	hits := search.RankTerms([]*vault.Doc{log, runbook}, search.Tokenize("rotate relay password credentials"), 5)
	if len(hits) != 2 || hits[0].Doc != runbook {
		t.Fatalf("want the runbook above the log, got %v", ids(hits))
	}
	if !strings.Contains(hits[1].Section.Body, entry) {
		t.Fatalf("the log's hit points at %q, not the part holding the entry", hits[1].Section.Slug)
	}
}

// A query about the log itself, by its title, still finds the log first.
func TestATextRankingFindsALogByItsTitle(t *testing.T) {
	log := logDoc("- 2026-01-15 · worker · example-repo · the example ran.")
	runbook := doc("rb-mail", "Mail", "", gate.Internal, "## Overview\n\nAn example of the mail log.\n")
	hits := search.RankTerms([]*vault.Doc{log, runbook}, search.Tokenize("example log"), 5)
	if len(hits) == 0 || hits[0].Doc != log {
		t.Fatalf("want the log first, got %v", ids(hits))
	}
}

// A work queue's parts are lists of items, so a text search scores each
// alone: an id finds the long queue holding the item above a short queue
// that mentions it.
func TestATextRankingScoresAQueuePartAlone(t *testing.T) {
	long := logDoc("- [ ] ex-42 is the relay rotation script [id:: ex-42]")
	long.DocType = schema.QueueDocType
	short := doc("queue-other", "Other Queue", "", gate.Internal, "## Open\n\n- [ ] follow up on ex-42\n"+longEntries(15))
	short.DocType = schema.QueueDocType
	hits := search.RankTerms([]*vault.Doc{long, short}, search.Tokenize("ex-42"), 5)
	if len(hits) != 2 || hits[0].Doc != long {
		t.Fatalf("want the queue holding the item first, got %v", ids(hits))
	}
}
