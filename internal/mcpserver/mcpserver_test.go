package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/config"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/provider"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vaults"
)

var coreTools = []string{"find", "log_entries", "move_doc", "move_folder", "queue", "read_doc", "set_frontmatter", "write_doc"}

// TestMain doubles as a fake vault provider when re-executed with
// FAKE_PROVIDER set to the vault name it should serve, so the provider seam
// is tested over a real process.
func TestMain(m *testing.M) {
	if name := os.Getenv("FAKE_PROVIDER"); name != "" {
		runFakeProvider(name)
		return
	}
	// Claude Code gives every process it starts, a test run included, the
	// session's project root; a test that wants one sets it itself.
	_ = os.Unsetenv(projectDirEnv)
	os.Exit(m.Run())
}

func runFakeProvider(name string) {
	s := mcp.NewServer(&mcp.Implementation{Name: "fake-provider", Version: "1"}, &mcp.ServerOptions{Instructions: "Example: fake provider instructions."})
	profile := &schema.Profile{
		Name: name, DocTypes: []string{"renewal", "task"}, Environments: []string{"other"}, Statuses: []string{"active"},
		Sensitivities: []string{"internal"}, DocIDPrefixes: []string{"renewal-", "task-"}, RequiredFields: []string{"doc_id", "title", "doc_type"},
		TaskStatuses: []string{"open", "done"}, TaskRequiredFields: []string{"doc_id", "title", "doc_type", "status"}, TaskFields: []string{"status"},
		DocumentSchemas: map[string]schema.DocumentSchema{"renewal": {Fields: map[string]schema.Field{"renews": {Required: true, Kind: "date"}}}},
	}
	s.AddResource(&mcp.Resource{URI: provider.ProfileURI, Name: "profile", MIMEType: "application/json"},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: provider.ProfileURI, Text: jsonx.Compact(profile.ContractDict())}}}, nil
		})
	s.AddTool(&mcp.Tool{Name: "example_lookup", Description: "fake lookup", InputSchema: json.RawMessage(`{"type":"object","properties":{"days":{"type":"integer"}}}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true,"args":` + string(req.Params.Arguments) + `}`}}}, nil
		})
	s.AddTool(&mcp.Tool{Name: "find", Description: "collides", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	_ = s.Run(context.Background(), &mcp.StdioTransport{})
}

func connect(t *testing.T, reg *vaults.Registry) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	server := New(reg, serverLog(t))
	st, ct := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// serverLog is the log of a server a test builds: it fails the test on a
// result key the tool's output schema leaves out, which every core tool's
// answer is checked for on its way out, and drops the rest.
func serverLog(t *testing.T) io.Writer {
	return writerFunc(func(p []byte) (int, error) {
		for line := range strings.Lines(string(p)) {
			if rest, ok := strings.CutPrefix(line, undeclaredLine); ok {
				t.Errorf("undeclared result keys of %s", rest)
			}
		}
		return len(p), nil
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func tools(t *testing.T, s *mcp.ClientSession) map[string]*mcp.Tool {
	out := map[string]*mcp.Tool{}
	for tool, err := range s.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		out[tool.Name] = tool
	}
	return out
}

func names(m map[string]*mcp.Tool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func vaultProp(t *testing.T, tool *mcp.Tool) map[string]any {
	schema := tool.InputSchema.(map[string]any)
	return schema["properties"].(map[string]any)["vault"].(map[string]any)
}

func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (*jsonx.Obj, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	v, err := jsonx.Decode([]byte(text))
	if err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return v.(*jsonx.Obj), res.IsError
}

func labsOnly(t *testing.T) (*vaults.Registry, string) {
	root := tk.FakeVault(t)
	env := tk.Env(root)
	return vaults.Build(context.Background(), env, io.Discard), root
}

// set_frontmatter names the doc by doc_id alone, as every doc-naming tool
// does, and a file without frontmatter still registers by relative_path.
func TestSetFrontmatterTakesDocIDAlone(t *testing.T) {
	reg, root := labsOnly(t)
	s := connect(t, reg)
	rel := "03 Runbooks/Add Nginx Proxy Host.md"
	for ref, status := range map[string]string{"rb-add-nginx-proxy-host": "deprecated", "Add Nginx Proxy Host": "draft", rel: "active"} {
		if r, isErr := call(t, s, "set_frontmatter", map[string]any{"doc_id": ref, "status": status}); isErr || !r.Bool("ok") {
			t.Fatalf("%s: %s", ref, jsonx.Compact(r))
		}
		if body := tk.Read(t, filepath.Join(root, rel)); !strings.Contains(body, "\nstatus: "+status+"\n") || !strings.Contains(body, "\ndoc_id: rb-add-nginx-proxy-host\n") {
			t.Fatalf("%s: status %s not written", ref, status)
		}
	}
	tk.Write(t, filepath.Join(root, "01 Projects", "stub.md"), "# Stub\n")
	r, isErr := call(t, s, "set_frontmatter", map[string]any{"relative_path": "01 Projects/stub.md",
		"doc_id": "note-stub", "title": "Stub", "doc_type": "architecture_note", "system": "Stub"})
	if isErr || !r.Bool("ok") || !strings.HasPrefix(tk.Read(t, filepath.Join(root, "01 Projects", "stub.md")), "---\ndoc_id: note-stub\n") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestLabsOnlyWhenEduAndProvidersAreAbsent(t *testing.T) {
	reg, _ := labsOnly(t)
	got := tools(t, connect(t, reg))
	if !slices.Equal(names(got), coreTools) {
		t.Fatal(names(got))
	}
	if vp := vaultProp(t, got["find"]); vp["const"] != "labs" || vp["default"] != "labs" {
		t.Fatal(vp)
	}
}

func eduConfig(t *testing.T, root string) string {
	vault := filepath.Join(root, "edu-vault")
	os.MkdirAll(vault, 0o755)
	cfg := filepath.Join(root, "edu.toml")
	tk.Write(t, cfg, "[vault]\npath = \""+vault+"\"\n")
	return cfg
}

// The edu vault is reached through the shared tools; it registers none of
// its own.
func TestEduVaultRegistersWhenItsConfigExists(t *testing.T) {
	root := tk.FakeVault(t)
	env := tk.Env(root, "SVMC_EDU_CONFIG", eduConfig(t, root))
	got := tools(t, connect(t, vaults.Build(context.Background(), env, io.Discard)))
	if !slices.Equal(names(got), coreTools) {
		t.Fatal(names(got))
	}
	if vp := vaultProp(t, got["find"]); !slices.Equal(toStrings(vp["enum"]), []string{"labs", "edu"}) || vp["default"] != "labs" {
		t.Fatal(vp)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestLabsOverridesNeverReachTheEduVault(t *testing.T) {
	root := tk.Dir(t)
	env := tk.Env(root, "SVMC_EDU_CONFIG", eduConfig(t, root), "SVMC_VAULT_PATH", filepath.Join(root, "labs-vault"))
	if got := vaults.Edu(env).Config.VaultPath; got != filepath.Join(root, "edu-vault") {
		t.Fatal(got)
	}
	if vaults.Edu(env).Profile.Name != "education" {
		t.Fatal("edu profile")
	}
}

func TestToolCallsRouteAndValidate(t *testing.T) {
	reg, _ := labsOnly(t)
	s := connect(t, reg)
	r, isErr := call(t, s, "find", map[string]any{"query": "nginx proxy"})
	if isErr || tk.Get(r, "hits.0.doc_id") != "rb-add-nginx-proxy-host" {
		t.Fatal(jsonx.Compact(r))
	}
	if r, isErr := call(t, s, "find", map[string]any{"query": "x", "vault": "example"}); !isErr || !strings.Contains(r.Str("error"), "unknown vault \"example\"") {
		t.Fatal(jsonx.Compact(r))
	}
	for _, by := range []string{"fuzzy", "system", "project"} {
		if r, isErr := call(t, s, "find", map[string]any{"query": "x", "by": by}); !isErr || !strings.Contains(r.Str("error"), "by: input should be \"relevance\" or \"text\"") {
			t.Fatal(jsonx.Compact(r))
		}
	}
	if r, isErr := call(t, s, "find", map[string]any{"query": "nginx proxy", "system": "no such system"}); isErr || len(tk.Hits(r, "hits")) != 0 ||
		tk.Get(r, "filters.system") != "no such system" {
		t.Fatal(jsonx.Compact(r))
	}
	if r, isErr := call(t, s, "find", map[string]any{}); !isErr || !strings.Contains(r.Str("error"), "query: field required") {
		t.Fatal(jsonx.Compact(r))
	}
	if r, _ := call(t, s, "read_doc", map[string]any{"doc_id": "infra-local-pki"}); r.Bool("body_released") || r.Has("body") {
		t.Fatal(jsonx.Compact(r))
	}
}

// The server serves tools only: read_doc reads the Quick Index and every doc,
// so it advertises no resources and a client opens no resource listen.
func TestTheServerAdvertisesNoResources(t *testing.T) {
	reg, _ := labsOnly(t)
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		ctx := context.Background()
		st, ct := mcp.NewInMemoryTransports()
		if _, err := New(reg, serverLog(t)).Connect(ctx, st, nil); err != nil {
			t.Fatal(err)
		}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
			Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		caps := session.InitializeResult().Capabilities
		session.Close()
		if caps.Resources != nil || caps.Tools == nil {
			t.Errorf("protocol %q: capabilities %+v, want tools and no resources", version, caps)
		}
	}
}

// providerFixture writes a labs config declaring the fake provider (this test
// binary) for a vault named by the profile it serves.
func providerFixture(t *testing.T, root string, extra string) config.Env {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exampleVault := filepath.Join(root, "example-vault")
	os.MkdirAll(filepath.Join(exampleVault, "Renewals"), 0o755)
	tk.Write(t, filepath.Join(exampleVault, "Renewals", "untagged.md"), "# Untagged\n")
	exampleCfg := filepath.Join(root, "example.toml")
	tk.Write(t, exampleCfg, "[vault]\npath = \""+exampleVault+"\"\nindexed_dirs = [\"Renewals\"]\n")
	labsCfg := filepath.Join(root, "labs.toml")
	tk.Write(t, labsCfg, "[[providers]]\ncommand = \""+self+"\"\nconfig = \""+exampleCfg+"\"\nenv = { FAKE_PROVIDER = \"example\" }\n"+extra)
	vaults.ProviderTimeout = 30 * time.Second
	return tk.Env(root, "SVMC_CONFIG", labsCfg)
}

func TestProviderToolsProfileAndInstructionsAreReexported(t *testing.T) {
	root := tk.FakeVault(t)
	reg := vaults.Build(context.Background(), providerFixture(t, root, ""), io.Discard)
	t.Cleanup(reg.Close)
	if reg.Lookup("example") == nil || reg.Lookup("example").Profile.Name != "example" {
		t.Fatal(reg.Names())
	}
	s := connect(t, reg)
	got := tools(t, s)
	if _, ok := got["example_lookup"]; !ok {
		t.Fatal(names(got))
	}
	if got["find"].Description == "collides" {
		t.Fatal("provider overrode a core tool")
	}
	if vp := vaultProp(t, got["find"]); !slices.Equal(toStrings(vp["enum"]), []string{"labs", "example"}) {
		t.Fatal(vp)
	}
	r, isErr := call(t, s, "example_lookup", map[string]any{"days": 2})
	if isErr || jsonx.Compact(r) != `{"ok":true,"args":{"days":2}}` {
		t.Fatal(jsonx.Compact(r))
	}
	if !strings.Contains(s.InitializeResult().Instructions, "fake provider instructions") {
		t.Fatal("instructions not composed")
	}
	// The provider's profile governs writes in its vault.
	bad, _ := call(t, s, "set_frontmatter", map[string]any{"relative_path": "Renewals/untagged.md", "vault": "example",
		"doc_id": "rb-x", "title": "X", "doc_type": "runbook", "system": "x"})
	if bad.Bool("ok") || !strings.Contains(bad.Str("error"), "doc_type \"runbook\" not in") {
		t.Fatal(jsonx.Compact(bad))
	}
}

// Every registered tool, core or provider, refuses an argument its schema
// doesn't declare, naming it and the valid ones, so no tool can ship open.
func TestEveryToolRejectsUnknownArguments(t *testing.T) {
	root := tk.FakeVault(t)
	env := providerFixture(t, root, "")
	env["SVMC_EDU_CONFIG"] = eduConfig(t, root)
	reg := vaults.Build(context.Background(), env, io.Discard)
	t.Cleanup(reg.Close)
	s := connect(t, reg)
	all := tools(t, s)
	for _, want := range []string{"set_frontmatter", "example_lookup"} {
		if _, ok := all[want]; !ok {
			t.Fatalf("%s not registered: %v", want, names(all))
		}
	}
	for name, tool := range all {
		r, isErr := call(t, s, name, map[string]any{"not_an_argument": 1})
		if !isErr || !strings.Contains(r.Str("error"), "unknown arguments \"not_an_argument\"") {
			t.Errorf("%s accepted an unknown argument: %s", name, jsonx.Compact(r))
		}
		// A frontmatter tool lists the labs fields, the vault the call names
		// by default, and none only another vault declares; every other tool
		// lists all it declares.
		var others []string
		if _, frontmatter := scoped[name]; frontmatter {
			for _, v := range reg.Vaults {
				if v.Profile != nil && v.Name != "labs" {
					others = append(others, own(v.Profile, name)...)
				}
			}
		}
		props, _ := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
		for prop := range props {
			elsewhere := slices.Contains(others, prop) && !slices.Contains(own(reg.Lookup("labs").Profile, name), prop)
			if listed := strings.Contains(r.Str("error"), strconv.Quote(prop)); listed == elsewhere {
				t.Errorf("%s: error lists %s %v: %s", name, prop, listed, r.Str("error"))
			}
		}
	}
}

func TestSetFrontmatterRefusesAFieldsObject(t *testing.T) {
	reg, root := labsOnly(t)
	before := tk.Read(t, filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md"))
	r, isErr := call(t, connect(t, reg), "set_frontmatter", map[string]any{
		"relative_path": "03 Runbooks/Add Nginx Proxy Host.md", "fields": map[string]any{"status": "draft"}})
	if !isErr || !strings.Contains(r.Str("error"), `unknown arguments "fields" for vault "labs"; valid arguments are "`) {
		t.Fatal(jsonx.Compact(r))
	}
	if tk.Read(t, filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md")) != before {
		t.Fatal("refused call wrote")
	}
}

func TestWriteDocCreatesThenEditsASection(t *testing.T) {
	reg, root := labsOnly(t)
	s := connect(t, reg)
	rel := "03 Runbooks/Rotate Example Token.md"
	create := map[string]any{"relative_path": rel, "doc_id": "rb-rotate-example-token", "title": "Rotate Example Token",
		"doc_type": "runbook", "system": "homelab", "body": "## Steps\n\n1. Run `x`.\n"}
	if r, isErr := call(t, s, "write_doc", create); isErr || !r.Bool("ok") || r.Str("relative_path") != rel {
		t.Fatal(jsonx.Compact(r))
	}
	r, isErr := call(t, s, "write_doc", map[string]any{"action": "replace_section", "doc_id": "rb-rotate-example-token",
		"heading": "Steps", "body": "1. Run `y`.\n"})
	if isErr || !r.Bool("ok") || !strings.HasSuffix(tk.Read(t, filepath.Join(root, rel)), "## Steps\n\n1. Run `y`.\n") {
		t.Fatal(jsonx.Compact(r))
	}
	if r, isErr := call(t, s, "write_doc", map[string]any{"action": "rewrite", "body": "x"}); !isErr || !strings.Contains(r.Str("error"), "action: input should be") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestProvidersAreOnlyWhatTheConfigDeclares(t *testing.T) {
	root := tk.FakeVault(t)
	// A second entry serving the same vault name, and one missing its config.
	self, _ := os.Executable()
	extra := "\n[[providers]]\ncommand = \"" + self + "\"\nconfig = \"" + filepath.Join(root, "example.toml") + "\"\nenv = { FAKE_PROVIDER = \"example\" }\n" +
		"\n[[providers]]\ncommand = \"" + self + "\"\n"
	var log strings.Builder
	reg := vaults.Build(context.Background(), providerFixture(t, root, extra), &log)
	t.Cleanup(reg.Close)
	if !slices.Equal(reg.Names(), []string{"labs", "example"}) || len(reg.Providers) != 1 {
		t.Fatal(reg.Names())
	}
	if !strings.Contains(log.String(), "vault example already exists") || !strings.Contains(log.String(), "providers[2] needs command and config") {
		t.Fatal(log.String())
	}
	// No config, no providers.
	if reg := vaults.Build(context.Background(), tk.Env(tk.Dir(t)), io.Discard); len(reg.Providers) != 0 {
		t.Fatal(reg.Names())
	}
}

func TestProviderSpecsFromConfig(t *testing.T) {
	root := tk.Dir(t)
	cfg := filepath.Join(root, "config.toml")
	tk.Write(t, cfg, "[[providers]]\ncommand = \"example-mcp\"\nargs = [\"serve\"]\nconfig = \"~/example.toml\"\nenv = { EXAMPLE_HOME = \"/x\" }\n")
	specs := vaults.ProviderSpecs(config.Env{"SVMC_CONFIG": cfg, "HOME": os.Getenv("HOME")}, io.Discard)
	if len(specs) != 1 || specs[0].Command != "example-mcp" || !slices.Equal(specs[0].Args, []string{"serve"}) ||
		!strings.HasSuffix(specs[0].Config, "/example.toml") || specs[0].Env["EXAMPLE_HOME"] != "/x" {
		t.Fatalf("%+v", specs)
	}
}

// The registered tool names are a contract Claude Code binds to:
// tests/golden/mcp-tools.txt, composed as labs plus an empty edu vault.
func TestToolNamesMatchTheGolden(t *testing.T) {
	root := tk.Dir(t)
	env := tk.Env(root, "SVMC_EDU_CONFIG", eduConfig(t, root))
	matchGolden(t, "mcp-tools.txt", names(tools(t, connect(t, vaults.Build(context.Background(), env, io.Discard)))))
}

// The prompt names are the slash commands a person types in Claude Code:
// tests/golden/mcp-prompts.txt.
func TestPromptNamesMatchTheGolden(t *testing.T) {
	reg, _ := labsOnly(t)
	var got []string
	for p, err := range connect(t, reg).Prompts(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Name)
	}
	slices.Sort(got)
	matchGolden(t, "mcp-prompts.txt", got)
}

// matchGolden holds names, one per line, to tests/golden/<file>;
// SVMC_UPDATE_GOLDEN=1 rewrites it.
func matchGolden(t *testing.T, file string, names []string) {
	t.Helper()
	got := strings.Join(names, "\n") + "\n"
	wd, _ := os.Getwd()
	path := filepath.Join(wd, "..", "..", "tests", "golden", file)
	if os.Getenv("SVMC_UPDATE_GOLDEN") == "1" { // mise run golden:update
		tk.Write(t, path, got)
	}
	golden, err := os.ReadFile(path)
	if err != nil || got != string(golden) {
		t.Fatalf("%s drifted:\n%s", file, got)
	}
}

func TestQueueLinkKeysGivenAtTheTopLevelAnswerWithTheLinksForm(t *testing.T) {
	reg, _ := labsOnly(t)
	r, isErr := call(t, connect(t, reg), "queue", map[string]any{"action": "add", "kind": "next", "text": "x", "branch": "pass/x"})
	out := jsonx.Compact(r)
	if !isErr || !strings.Contains(out, `links={\"branch\":\"pass/x\"}`) || strings.Contains(out, `, branch=`) {
		t.Fatal(out)
	}
}

// Parallel tool calls, as a client sends them, share one vault index: reads
// and writes that invalidate it run together without a data race (run under
// -race) and every read still sees a whole index.
func TestParallelCallsShareTheIndexSafely(t *testing.T) {
	root := tk.FakeVault(t)
	rel := "03 Runbooks/Add Nginx Proxy Host.md"
	for _, seconds := range []string{"0", "60"} {
		t.Run("cache_seconds="+seconds, func(t *testing.T) {
			reg := vaults.Build(context.Background(), tk.Env(root, "SVMC_CACHE_SECONDS", seconds), io.Discard)
			s := connect(t, reg)
			var wg sync.WaitGroup
			for i := range 12 {
				wg.Go(func() {
					for j := range 4 {
						switch {
						case i%4 == 0:
							call(t, s, "set_frontmatter", map[string]any{"relative_path": rel, "status": []string{"active", "draft"}[(i+j)%2]})
						case i%2 == 0:
							if r, isErr := call(t, s, "find", map[string]any{"query": "nginx"}); isErr || r.Has("error") {
								t.Error(jsonx.Compact(r))
							}
						default:
							if r, isErr := call(t, s, "read_doc", map[string]any{"doc_id": "rb-add-nginx-proxy-host"}); isErr || r.Has("error") {
								t.Error(jsonx.Compact(r))
							}
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

// close takes items as a list of objects and answers one result per item; a
// malformed item is refused before anything is written.
func TestQueueCloseTakesSeveralItems(t *testing.T) {
	reg, _ := labsOnly(t)
	s := connect(t, reg)
	var ids []string
	for _, text := range []string{"First", "Second"} {
		r, isErr := call(t, s, "queue", map[string]any{"action": "add", "project": "backlog", "kind": "next", "text": text})
		if isErr {
			t.Fatal(jsonx.Compact(r))
		}
		ids = append(ids, r.Str("id"))
	}
	r, isErr := call(t, s, "queue", map[string]any{"action": "close", "resolution": "stale", "items": []any{
		map[string]any{"id": ids[0]}, map[string]any{"id": ids[1], "status": "dropped", "resolution": "superseded"},
	}})
	if isErr || jsonx.Compact(tk.Get(r, "results.1")) != `{"ok":true,"id":"`+ids[1]+`","project":"backlog","status":"dropped","resolution":"superseded"}` ||
		tk.Get(r, "results.0.resolution") != "stale" {
		t.Fatal(jsonx.Compact(r))
	}
	for _, items := range []any{"x", []any{"x"}, []any{map[string]any{"resolution": "r"}}, []any{map[string]any{"id": "x", "agent": "a"}}} {
		if r, isErr := call(t, s, "queue", map[string]any{"action": "close", "items": items}); !isErr || !strings.Contains(r.Str("error"), "items") {
			t.Fatal(jsonx.Compact(r))
		}
	}
}
