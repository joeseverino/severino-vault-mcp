package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
)

func run(t *testing.T, root string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Main(args, &Ctx{Env: tk.Env(root), Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb})
	return code, out.String(), errb.String()
}

func goldenDir() string {
	wd, _ := os.Getwd()
	return filepath.Join(wd, "..", "..", "tests", "golden")
}

func TestSchemaMatchesTheCommittedHQContract(t *testing.T) {
	_, out, _ := run(t, tk.Dir(t), "", "schema", "--json")
	golden, _ := os.ReadFile(filepath.Join(goldenDir(), "schema.json"))
	if out != string(golden) {
		t.Fatalf("schema drifted:\n%s", out)
	}
}

func TestSchemaContractAndFingerprint(t *testing.T) {
	_, out, _ := run(t, tk.Dir(t), "", "schema", "--contract")
	if strings.TrimSpace(out) != jsonx.Pretty(jsonx.Sorted(schema.Labs.ContractDict())) {
		t.Fatal(out)
	}
	_, out, _ = run(t, tk.Dir(t), "", "schema", "--fingerprint")
	if strings.TrimSpace(out) != schema.Labs.Fingerprint() {
		t.Fatal(out)
	}
}

func TestDescribeMatchesTheCommittedContract(t *testing.T) {
	_, out, _ := run(t, tk.Dir(t), "", "describe", "--pretty")
	golden, _ := os.ReadFile(filepath.Join(goldenDir(), "cli-describe.json"))
	if strings.TrimSpace(out) != strings.TrimSpace(string(golden)) {
		t.Fatalf("describe drifted from tests/golden/cli-describe.json; regenerate it deliberately")
	}
}

func TestDescribeIsTheCommandTable(t *testing.T) {
	d := Describe()
	cmds := tk.Hits(d, "commands")
	var names []string
	for _, c := range cmds {
		names = append(names, c.Str("name"))
	}
	for _, want := range []string{"find", "read", "describe", "schema", "export", "serve"} {
		if !slices.Contains(names, want) {
			t.Fatalf("missing %s", want)
		}
	}
	seen := map[string]bool{}
	for _, cmd := range commands {
		if seen[cmd.Name] || cmd.Run == nil {
			t.Fatalf("command %s duplicated or unrunnable", cmd.Name)
		}
		seen[cmd.Name] = true
	}
	byName := map[string]*jsonx.Obj{}
	for _, c := range cmds {
		byName[c.Str("name")] = c
	}
	if byName["touch-reviewed"].Str("effect") != "vault_write" || byName["find"].Str("effect") != "read" {
		t.Fatal("effects")
	}
	args := tk.Hits(byName["find"], "args")
	if args[0].Str("name") != "query" || !args[0].Bool("positional") || !args[1].Bool("takes_value") || args[len(args)-1].Bool("takes_value") {
		t.Fatal(jsonx.Compact(args))
	}
}

func TestFindAndReadEmitTheMenu(t *testing.T) {
	root := tk.FakeVault(t)
	code, out, _ := run(t, root, "", "find", "nginx proxy")
	var payload map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &payload) != nil || !payload["ok"].(bool) {
		t.Fatal(out)
	}
	hit := payload["hits"].([]any)[0].(map[string]any)
	if hit["doc_id"] != "rb-add-nginx-proxy-host" {
		t.Fatal(out)
	}
	code, out, _ = run(t, root, "", "read", "rb-add-nginx-proxy-host", "--sections", hit["section"].(string))
	if code != 0 || !strings.Contains(out, `"sections":[{"section":"goal"`) || !strings.Contains(out, "Expose an internal service") {
		t.Fatal(out)
	}
}

// The CLI prints whole results for the scripts that read them; --fields is
// the same mask the MCP tools take.
func TestFieldsNarrowTheCLIThroughTheSameMask(t *testing.T) {
	root := tk.FakeVault(t)
	code, out, _ := run(t, root, "", "find", "nginx proxy", "--fields", "doc_id", "tags")
	if code != 0 || !strings.Contains(out, `"hits":[{"doc_id":"rb-add-nginx-proxy-host","title":"Add Nginx Proxy Host","tags":["nginx","network-operations"]}`) {
		t.Fatal(out)
	}
	code, out, _ = run(t, root, "", "read", "rb-add-nginx-proxy-host", "--fields", "outline")
	if code != 0 || strings.Contains(out, `"body"`) || !strings.Contains(out, `"outline":[{"section":"goal","heading_path":"Goal","chars":55}]`) {
		t.Fatal(out)
	}
	code, out, _ = run(t, root, "", "find", "nginx proxy", "--fields", "system", "--fields", "tags")
	if code != 0 || !strings.Contains(out, `"hits":[{"doc_id":"rb-add-nginx-proxy-host","title":"Add Nginx Proxy Host","system":"Nginx Proxy Manager","tags":["nginx","network-operations"]}`) {
		t.Fatalf("a repeated --fields kept only some names: %s", out)
	}
	if code, out, _ = run(t, root, "", "find", "nginx", "--fields", "zzcanary"); code != 1 || strings.Contains(out, "zzcanary") {
		t.Fatal(code, out)
	}
}

func TestReadExitsOneWhenNotOK(t *testing.T) {
	if code, _, _ := run(t, tk.FakeVault(t), "", "read", "rb-nope"); code != 1 {
		t.Fatal(code)
	}
}

func TestArgumentErrorsExitTwo(t *testing.T) {
	root := tk.Dir(t)
	for _, args := range [][]string{{"find"}, {"find", "q", "--limit", "x"}, {"export", "fitness"}, {"nope"}, {"find", "q", "--bogus"}, {"find", "q", "--limit", "1", "--limit", "2"}} {
		if code, _, errOut := run(t, root, "", args...); code != 2 || !strings.Contains(errOut, "error:") {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
}

func TestLongOptionPrefixesResolve(t *testing.T) {
	if code, out, _ := run(t, tk.FakeVault(t), "", "find", "nginx", "--lim", "1", "--pre"); code != 0 || !strings.Contains(out, "\n  \"ok\": true") {
		t.Fatal(out)
	}
}

func TestUpdateFrontmatterEmptySetClears(t *testing.T) {
	root := tk.FakeVault(t)
	code, out, _ := run(t, root, "", "update-frontmatter", "03 Runbooks/Add Nginx Proxy Host.md", "--set-tags")
	if code != 0 || !strings.Contains(out, `"changed_fields":["tags"]`) {
		t.Fatal(out)
	}
	// A cleared list is left out of the block, as an empty one always is.
	if fm := frontmatter.NewNote(tk.Read(t, filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md"))).FM; fm.Has("tags") {
		t.Fatal("tags not cleared")
	}
}

func TestUpdateFrontmatterNamesTheDocByDocIDAlone(t *testing.T) {
	root := tk.FakeVault(t)
	path := filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md")
	for ref, status := range map[string]string{"rb-add-nginx-proxy-host": "deprecated", "Add Nginx Proxy Host": "draft", "03 Runbooks/Add Nginx Proxy Host.md": "active"} {
		if code, out, _ := run(t, root, "", "update-frontmatter", "--doc-id", ref, "--status", status); code != 0 {
			t.Fatalf("%s: %d %s", ref, code, out)
		}
		if fm := frontmatter.NewNote(tk.Read(t, path)).FM; fm.Str("status") != status || fm.Str("doc_id") != "rb-add-nginx-proxy-host" {
			t.Fatalf("%s: status %q doc_id %q", ref, fm.Str("status"), fm.Str("doc_id"))
		}
	}
	if code, out, _ := run(t, root, "", "update-frontmatter", "--status", "draft"); code != 1 || !strings.Contains(out, "doc_id or relative_path") {
		t.Fatal(code, out)
	}
}

func TestUpdateFrontmatterUnsetRemovesAFieldAndRefusesARequiredOne(t *testing.T) {
	root := tk.FakeVault(t)
	rel := "03 Runbooks/Add Nginx Proxy Host.md"
	if code, out, _ := run(t, root, "", "update-frontmatter", rel, "--unset", "title"); code != 1 || !strings.Contains(out, "title is required") {
		t.Fatal(code, out)
	}
	code, out, _ := run(t, root, "", "update-frontmatter", rel, "--unset", "tags")
	if code != 0 || !strings.Contains(out, `"changed_fields":["tags"]`) {
		t.Fatal(code, out)
	}
	if fm := frontmatter.NewNote(tk.Read(t, filepath.Join(root, rel))).FM; fm.Has("tags") || !fm.Has("title") {
		t.Fatal("tags not removed")
	}
}

func TestDailyWriteReadsStdin(t *testing.T) {
	root := tk.Dir(t)
	code, out, _ := run(t, root, "brief body", "daily-write", "--date", "2026-06-25")
	if code != 0 || !strings.Contains(out, `"created":true`) {
		t.Fatal(out)
	}
}

func TestExportEducationUsesTheEduConfig(t *testing.T) {
	root := tk.Dir(t)
	edu := filepath.Join(root, "edu")
	tk.Write(t, filepath.Join(edu, "GT", "index.md"), "---\ndoc_id: res-gt\ntitle: GT\ndoc_type: resource\nstatus: active\ninstitution: GT\nslug: gt\n---\n")
	cfg := filepath.Join(root, "edu.toml")
	tk.Write(t, cfg, "[vault]\npath = \""+edu+"\"\nindexed_dirs = [\"GT\"]\n")
	var out, errb bytes.Buffer
	env := tk.Env(root, "SVMC_EDU_CONFIG", cfg, "SVMC_VAULT_PATH", filepath.Join(root, "labs-elsewhere"))
	code := Main([]string{"export", "education"}, &Ctx{Env: env, Stdout: &out, Stderr: &errb})
	if code != 0 || !strings.Contains(out.String(), `"slug":"gt"`) {
		t.Fatal(out.String(), errb.String())
	}
}

func TestFingerprintIsStable(t *testing.T) {
	_, a, _ := run(t, tk.Dir(t), "", "--fingerprint")
	_, b, _ := run(t, tk.Dir(t), "", "--fingerprint")
	if a != b || len(strings.TrimSpace(a)) != 16 {
		t.Fatal(a, b)
	}
}

func TestHQManifestPrintsEntries(t *testing.T) {
	root := tk.FakeVault(t)
	code, out, errOut := run(t, root, "", "hq-manifest", root, "03 Runbooks")
	if code != 0 || !strings.Contains(out, "rb-add-nginx-proxy-host") || !strings.Contains(errOut, "ok: 2 entries") {
		t.Fatal(out, errOut)
	}
}
