package mcpserver

import (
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
		{"write_doc", c{"relative_path": "03 Runbooks/New.md", "content": "x"}, `write_doc(relative_path="03 Runbooks/New.md", body="x"): "content" is "body"`},
		{"write_doc", c{"operation": "replace_section", "doc_id": "rb-backup-ops", "heading": "Goal", "body": "x"},
			`write_doc(body="x", doc_id="rb-backup-ops", heading="Goal", mode="replace_section"): "operation" is "mode"`},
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
