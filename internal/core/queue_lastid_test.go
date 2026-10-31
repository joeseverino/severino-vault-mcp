package core_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

// itemLines matches every item line, to delete them as a person would.
var itemLines = regexp.MustCompile(`(?m)^- \[.\] .*\n`)

// An id once issued is never issued again, even after a person deletes its
// line: the note's last_id keeps the count, and the note still validates.
func TestAnIDWhoseLineIsDeletedByHandIsNeverIssuedAgain(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "First")
	add(t, v, "Example Tracker", "next", "Second")
	path := filepath.Join(root, trackerQueue)
	tk.Write(t, path, itemLines.ReplaceAllString(tk.Read(t, path), ""))
	if id := add(t, v, "Example Tracker", "next", "Third"); id != "ex-3" {
		t.Fatalf("issued %s again after its line was deleted", id)
	}
	if got := frontmatter.NewNote(tk.Read(t, path)).FM.Text("last_id"); got != "ex-3" {
		t.Fatalf("last_id %q", got)
	}
	if _, problems, ok := core.CheckDoc(v, path); !ok || len(problems) > 0 {
		t.Fatal(problems)
	}
}

// A last_id under another prefix (a queue_prefix that changed) issues
// nothing in its own queue, and still holds that prefix's count for the
// queue that uses it now.
func TestALastIDUnderAnotherPrefixCountsOnlyForThatPrefix(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "First")
	path := filepath.Join(root, trackerQueue)
	note := itemLines.ReplaceAllString(tk.Read(t, path), "")
	tk.Write(t, path, strings.Replace(note, "last_id: ex-1", "last_id: example-site-7", 1))
	if id := add(t, v, "Example Tracker", "next", "Again"); id != "ex-1" {
		t.Fatal(id)
	}
	tk.Write(t, path, strings.Replace(tk.Read(t, path), "last_id: ex-1", "last_id: example-site-7", 1))
	if id := add(t, v, "example-site", "next", "Site"); id != "example-site-8" {
		t.Fatal(id)
	}
}

// A last_id a person mistypes counts for nothing, and the next add writes
// a valid one over it, since no other writer may.
func TestAMistypedLastIDIsReplacedByTheNextAdd(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "First")
	path := filepath.Join(root, trackerQueue)
	tk.Write(t, path, strings.Replace(tk.Read(t, path), "last_id: ex-1", "last_id: EX-9", 1))
	if id := add(t, v, "Example Tracker", "next", "Second"); id != "ex-2" {
		t.Fatal(id)
	}
	if _, problems, ok := core.CheckDoc(v, path); !ok || len(problems) > 0 {
		t.Fatal(problems)
	}
}

// last_id is the queue tool's to keep: set_frontmatter neither sets nor
// unsets it, and offers no argument for it.
func TestSetFrontmatterLeavesLastIDToTheQueue(t *testing.T) {
	root, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "First")
	path := filepath.Join(root, trackerQueue)
	before := tk.Read(t, path)
	for _, c := range []write.Changes{write.With("last_id", "ex-1"), write.With("title", "Q").Unsetting("last_id")} {
		r := core.SetFrontmatter(v, trackerQueue, c)
		if r.Bool("ok") || !strings.Contains(r.Str("error"), "written by the queue tool") {
			t.Fatal(jsonx.Compact(r))
		}
	}
	if tk.Read(t, path) != before {
		t.Fatal("a refused set_frontmatter changed the note")
	}
	for _, create := range []bool{false, true} {
		for _, a := range write.Args(v.Profile.Settable(), "", create) {
			if a.Field.Name == "last_id" {
				t.Fatalf("set_frontmatter offers %s", a.Key)
			}
		}
	}
}
