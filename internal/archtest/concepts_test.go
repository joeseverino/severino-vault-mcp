package archtest

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/cli"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/mcpserver"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vaults"
)

// Every tool names one concept by one word: no registered tool's argument
// or result key, at any depth, and no CLI argument, is a synonym
// core.Concepts lists, so a name an agent learns from one tool is the name
// the next one takes. Each concept's own name is in use, so the list names
// only live concepts.
func TestOneNamePerConcept(t *testing.T) {
	used := map[string][]string{} // name -> where it appears
	for _, tool := range registeredTools(t) {
		schemaNames(tool.InputSchema, tool.Name+" argument", used)
		schemaNames(tool.OutputSchema, tool.Name+" result", used)
	}
	cmds, _ := cli.Describe().Get("commands")
	for _, cmd := range cmds.([]*jsonx.Obj) {
		args, _ := cmd.Get("args")
		for _, a := range args.([]*jsonx.Obj) {
			name := strings.ReplaceAll(strings.TrimPrefix(a.Str("name"), "--"), "-", "_")
			used[name] = append(used[name], "cli "+cmd.Str("name")+" argument")
		}
	}
	for _, c := range core.Concepts {
		if len(used[c.Name]) == 0 {
			t.Errorf("concept %s: no tool or command uses the name; drop the concept or name it as the tools do", c.Name)
		}
		for _, s := range c.Synonyms {
			for _, where := range slices.Compact(slices.Sorted(slices.Values(used[s]))) {
				t.Errorf("%s %q names %s; call it %q as every other tool does", where, s, c.Name, c.Name)
			}
		}
	}
}

// registeredTools are the tools a server over a throwaway labs vault lists.
func registeredTools(t *testing.T) []*mcp.Tool {
	t.Helper()
	ctx := context.Background()
	reg := vaults.Build(ctx, tk.Env(tk.FakeVault(t)), io.Discard)
	t.Cleanup(reg.Close)
	st, ct := mcp.NewInMemoryTransports()
	if _, err := mcpserver.New(reg, io.Discard).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "archtest", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	var out []*mcp.Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tool)
	}
	if len(out) == 0 {
		t.Fatal("the server listed no tools")
	}
	return out
}

// schemaNames records every property name a JSON Schema declares, inside
// array items, alternatives and maps too.
func schemaNames(schema any, where string, used map[string][]string) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	var walk func(any)
	walk = func(n any) {
		switch n := n.(type) {
		case map[string]any:
			if props, ok := n["properties"].(map[string]any); ok {
				for k, p := range props {
					used[k] = append(used[k], where)
					walk(p)
				}
			}
			for _, k := range []string{"items", "additionalProperties"} {
				walk(n[k])
			}
			walk(n["anyOf"])
		case []any:
			for _, x := range n {
				walk(x)
			}
		}
	}
	walk(v)
}
