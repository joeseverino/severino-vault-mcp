package core_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

func TestAnUnknownIDPrefixListsThePrefixesAndNamesTheProjectsOwn(t *testing.T) {
	_, v := queueVault(t)
	add(t, v, "Example Tracker", "next", "Work")
	r := core.Queue(v, core.QueueArgs{Action: "close", ID: "example-tracker-1", Resolution: "x"})
	refusedWith(t, r, "no queue uses the id prefix", "ex, example-site", `its prefix is \"ex\"`)
}

func TestAnIDThatIsNotPrefixNumberNamesTheForm(t *testing.T) {
	_, v := queueVault(t)
	r := core.Queue(v, core.QueueArgs{Action: "set", ID: "ex-1 ex-2 pass/x", Status: "open"})
	refusedWith(t, r, "<prefix>-<number>", "example-3", "one id per call")
}

func TestCloseWithoutAResolutionShowsTheCLIForm(t *testing.T) {
	_, v := queueVault(t)
	id := add(t, v, "Example Tracker", "next", "Work")
	r := core.Queue(v, core.QueueArgs{Action: "close", ID: id})
	refusedWith(t, r, "queue close "+id+" --resolution")
}

func TestAQueueThatFailsValidationNamesTheSetFrontmatterThatRepairsIt(t *testing.T) {
	root, v := queueVault(t)
	tk.Doc(t, filepath.Join(root, trackerQueue), "doc_id: queue-example-tracker\ntitle: Q\nsystem: Example Tracker\nstatus: active",
		"# Q\n\n## Open\n\n## Closed\n")
	r := core.Queue(v, core.QueueArgs{Action: "add", Project: "Example Tracker", Kind: "next", Text: new("Work")})
	refusedWith(t, r, `set_frontmatter(relative_path=\"`+trackerQueue+`\", doc_type=\"queue\"`)
	if strings.Contains(jsonx.Compact(r), "the fields the error names") {
		t.Fatal(jsonx.Compact(r))
	}
}

// project takes a project's queue prefix or one of its repos as well as its
// folder name; a value that names nothing is refused with the call that
// names the project it most likely meant.
func TestProjectTakesTheQueuePrefixOrARepoAndNamesTheOneMeant(t *testing.T) {
	_, v := queueVault(t)
	for _, given := range []string{"ex", "EX", "example-tracker-ext"} {
		r := mustOK(t, core.Queue(v, core.QueueArgs{Action: "add", Project: given, Kind: "next", Text: new("Filed by " + given)}))
		if r.Str("project") != "Example Tracker" {
			t.Fatal(given, jsonx.Compact(r))
		}
	}
	r := core.Queue(v, core.QueueArgs{Action: "add", Project: "exmaple-site", Kind: "next", Text: new("Typo")})
	refusedWith(t, r, `the closest is project \"example-site\"`,
		`queue(action=\"add\", kind=\"next\", text=\"Typo\", project=\"example-site\")`)
	step := tk.Get(r, "next_steps.0").(string)
	if !strings.HasPrefix(step, `queue(action="add", kind="next", text="Typo", project="example-site")`) {
		t.Fatal("the first step is not the ready call:", step)
	}
}

// A prefix or repo two projects share is refused naming both.
func TestAPrefixTwoProjectsShareIsRefusedNamingBoth(t *testing.T) {
	root, v := queueVault(t)
	tk.Doc(t, filepath.Join(root, "01 Projects/Example Other/index.md"),
		"doc_id: project-example-other\ntitle: Example Other\ndoc_type: architecture_note\nsystem: Example\n"+
			"environment: other\nstatus: active\nsensitivity: internal\nqueue_prefix: ex",
		"# Example Other\n")
	r := core.Queue(v, core.QueueArgs{Action: "list", Project: "ex"})
	if r.Bool("ok") || r.Str("error") != `projects "Example Other", "Example Tracker" each use queue_prefix "ex"; give the folder name as project` {
		t.Fatal(jsonx.Compact(r))
	}
}

// A body that is the detail itself, not a doc_id, is refused with the step
// that writes it into a doc and files the item with that doc's id.
func TestABodyThatIsTheDetailIsRefusedWithTheWriteDocStep(t *testing.T) {
	root, v := queueVault(t)
	detail := "The lock drops a waiting writer's append when the rename races it; reproduce with two writers."
	r := core.Queue(v, core.QueueArgs{Action: "add", Project: "ex", Kind: "next", Text: new("Fix the lock race in internal/fsx"), Body: new(detail)})
	refusedWith(t, r, "body takes the doc_id of a doc holding the item's detail, not the detail itself")
	step := tk.Get(r, "next_steps.0").(string)
	want := `write_doc(action="create", relative_path="01 Projects/Example Tracker/fix-the-lock-race-in-internal-fsx.md", body=` + strconv.Quote(detail) +
		`) to hold the detail, then queue(action="add", kind="next", text="Fix the lock race in internal/fsx", project="Example Tracker", body="<its doc_id>")`
	if step != want {
		t.Fatalf("step:\n%s\nwant:\n%s", step, want)
	}
	if _, err := os.Stat(filepath.Join(root, trackerQueue)); err == nil {
		t.Fatal("a refused add created the queue")
	}
	// A doc_id that names no doc keeps its own refusal.
	r = core.Queue(v, core.QueueArgs{Action: "add", Project: "ex", Kind: "next", Text: new("Fix it"), Body: new("arch-missing-doc")})
	if r.Bool("ok") || strings.Contains(r.Str("error"), "not the detail itself") || !r.Has("next_steps") {
		t.Fatal(jsonx.Compact(r))
	}
}
