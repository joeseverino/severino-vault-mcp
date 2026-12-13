package mcpserver

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vaults"
)

// bothVaults is a server over the fake labs vault, with its multisection
// doc, and an empty edu vault, so the frontmatter tools declare both
// profiles' fields.
func bothVaults(t *testing.T) (*mcp.ClientSession, *vaults.Registry) {
	t.Helper()
	reg, root := labsAndEdu(t)
	tk.MultisectionDoc(t, root)
	return connect(t, reg), reg
}

// The names agents pass for an argument that share no spelling with it come
// back as the call that works, renamed: each case is a call an agent made.
func TestUnknownArgumentsNameTheArgumentMeant(t *testing.T) {
	s, _ := bothVaults(t)
	type c = map[string]any
	for _, tc := range []struct {
		tool string
		args c
		step string
	}{
		{"write_doc", c{"action": "append_section", "doc_id": "rb-backup-ops", "heading": "Goal", "content": "x"},
			`write_doc(action="append_section", doc_id="rb-backup-ops", heading="Goal", body="x"): "content" is "body"`},
		{"write_doc", c{"operation": "replace_section", "doc_id": "rb-backup-ops", "heading": "Goal", "body": "x"},
			`write_doc(body="x", doc_id="rb-backup-ops", heading="Goal", action="replace_section"): "operation" is "action"`},
		{"write_doc", c{"mode": "replace_section", "doc_id": "rb-backup-ops", "heading": "Goal", "body": "x"},
			`write_doc(body="x", doc_id="rb-backup-ops", heading="Goal", action="replace_section"): "mode" is "action"`},
		{"log_entries", c{"doc": "rb-backup-ops", "action": "list"}, `log_entries(action="list", doc_id="rb-backup-ops"): "doc" is "doc_id"`},
		{"queue", c{"operation": "list", "max": 5}, `queue(limit=5, action="list"): "max" is "limit", "operation" is "action"`},
		{"read_doc", c{"slug": "rb-backup-ops"}, `read_doc(doc_id="rb-backup-ops"): "slug" is "doc_id"`},
		{"read_doc", c{"doc_id": "rb-backup-ops", "slug": "goal"}, `read_doc(doc_id="rb-backup-ops", sections=["goal"]): "slug" is "sections"`},
		{"read_doc", c{"doc_id": "Backup Ops", "by": "title"}, `read_doc(doc_id="Backup Ops"): "by" is not needed: doc_id takes a doc_id, title or vault path`},
	} {
		r, isErr := call(t, s, tc.tool, tc.args)
		if steps, _ := r.Get("next_steps"); !isErr || !strings.HasPrefix(firstStep(steps), tc.step) {
			t.Errorf("%s %v: want a step starting %s\n%s", tc.tool, tc.args, tc.step, jsonx.Compact(r))
		}
	}
}

// own is every frontmatter argument p gives a tool, by the rule the tool
// derives them with.
func own(p *schema.Profile, tool string) []string {
	var out []string
	for _, a := range scoped[tool](p.Settable()) {
		out = append(out, a.Key)
	}
	return out
}

// A refusal that lists the valid arguments lists the called vault's own:
// none of another vault's fields, each of its own, and an argument only
// another vault takes is unknown here.
func TestARefusalListsOnlyTheCalledVaultsArguments(t *testing.T) {
	s, reg := bothVaults(t)
	labs, edu := reg.Lookup("labs").Profile, reg.Lookup("edu").Profile
	for tool := range scoped {
		for _, tc := range []struct {
			vault       string
			mine, other *schema.Profile
		}{{"labs", labs, edu}, {"edu", edu, labs}} {
			r, isErr := call(t, s, tool, map[string]any{"vault": tc.vault, "not_an_argument": 1})
			msg := r.Str("error")
			if !isErr || !strings.Contains(msg, `for vault "`+tc.vault+`"`) {
				t.Errorf("%s %s: %s", tool, tc.vault, msg)
			}
			mine := own(tc.mine, tool)
			for _, k := range mine {
				if !strings.Contains(msg, strconv.Quote(k)) {
					t.Errorf("%s %s: %s is not listed: %s", tool, tc.vault, k, msg)
				}
			}
			foreign := ""
			for _, k := range own(tc.other, tool) {
				if slices.Contains(mine, k) {
					continue
				}
				foreign = k
				if strings.Contains(msg, strconv.Quote(k)) {
					t.Errorf("%s %s lists %s, another vault's: %s", tool, tc.vault, k, msg)
				}
			}
			if foreign == "" {
				t.Fatalf("%s: the profiles share every field, so the case proves nothing", tool)
			}
			r, isErr = call(t, s, tool, map[string]any{"vault": tc.vault, "relative_path": "x.md", foreign: "x"})
			if !isErr || !strings.Contains(r.Str("error"), "unknown arguments "+strconv.Quote(foreign)) {
				t.Errorf("%s %s took %s: %s", tool, tc.vault, foreign, jsonx.Compact(r))
			}
		}
	}
}

// find given a filter as its by value answers with the call that filters,
// in every vault.
func TestFindByAFilterNamesTheFilterInEveryVault(t *testing.T) {
	s, _ := bothVaults(t)
	for _, vault := range []string{"labs", "edu"} {
		r, isErr := call(t, s, "find", map[string]any{"query": "wiki", "by": "system", "vault": vault})
		want := `find(query="wiki", vault="` + vault + `", system="wiki") to keep docs whose system matches`
		if steps, _ := r.Get("next_steps"); !isErr || !strings.HasPrefix(firstStep(steps), want) {
			t.Errorf("%s: want a step starting %s\n%s", vault, want, jsonx.Compact(r))
		}
	}
}

// stepCall reads the tool call a step starts with: its tool and its
// arguments, each value as JSON.
func stepCall(t *testing.T, step string) (string, map[string]any) {
	t.Helper()
	tool, rest, ok := strings.Cut(step, "(")
	args := map[string]any{}
	for ok && !strings.HasPrefix(rest, ")") {
		var key string
		key, rest, ok = strings.Cut(rest, "=")
		dec := json.NewDecoder(strings.NewReader(rest))
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		args[key] = v
		rest = strings.TrimPrefix(rest[dec.InputOffset():], ", ")
	}
	if !ok {
		t.Fatalf("no call in %s", step)
	}
	return tool, args
}

// A refused create names every problem with it at once, with one call that
// fixes them all: that call, with each "..." filled in as the error says
// and the same body, goes through. Each case is a create an agent made.
func TestARefusedCreateNamesEveryProblemAndOneCallThatFixesThem(t *testing.T) {
	type c = map[string]any
	fill := map[string]any{"title": "Rotate Example Token", "doc_type": "runbook", "system": "homelab", "status": "draft",
		"doc_id": "rb-rotate-example-token", "body": "## Steps\n"}
	for _, tc := range []struct {
		args     c
		problems []string
	}{
		// An unknown argument, no path, three needed fields, a doc_id
		// without a prefix and a status the profile lacks.
		{c{"content": "## Steps\n", "doc_id": "rotate-token", "status": "bogus"}, []string{`unknown arguments "content"`,
			"creating a doc needs relative_path, title, doc_type, system", `doc_id "rotate-token" must start with`, `status "bogus" not in`}},
		// A path outside the indexed folders, a field another vault declares.
		{c{"body": "## Steps\n", "relative_path": "Elsewhere/Rotate Example Token.md", "title": "Rotate Example Token", "doc_type": "runbook", "course": "CS1"},
			[]string{`unknown arguments "course" for vault "labs"`, "relative_path must be a .md file under the indexed dirs", "creating a doc needs doc_id, system"}},
		// No body, and a heading only a section action takes.
		{c{"relative_path": "03 Runbooks/Rotate Example Token.md", "doc_id": "rb-rotate-example-token", "title": "Rotate Example Token",
			"doc_type": "runbook", "system": "homelab", "heading": "Steps"}, []string{"creating a doc needs body", "heading only applies to the section actions"}},
	} {
		s, _ := bothVaults(t)
		r, isErr := call(t, s, "write_doc", tc.args)
		for _, want := range tc.problems {
			if !isErr || !strings.Contains(r.Str("error"), want) {
				t.Errorf("%v: want %q in the one refusal\n%s", tc.args, want, jsonx.Compact(r))
			}
		}
		steps, _ := r.Get("next_steps")
		tool, fixed := stepCall(t, firstStep(steps))
		for k, v := range fixed {
			switch str, _ := v.(string); {
			case !strings.Contains(str, "..."):
			case k == "relative_path":
				fixed[k] = strings.ReplaceAll(str, "...", "Rotate Example Token.md")
			default:
				fixed[k] = fill[k]
			}
		}
		if _, ok := fixed["body"]; !ok {
			fixed["body"] = fill["body"]
		}
		if r, _ := call(t, s, tool, fixed); !r.Bool("ok") {
			t.Errorf("%v: the step's call, filled in, is refused: %v\n%s", tc.args, fixed, jsonx.Compact(r))
		}
	}
}
