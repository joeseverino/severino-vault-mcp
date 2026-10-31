package core_test

import (
	"errors"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/clock"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/config"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/frontmatter"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/gate"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/query"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	tk "github.com/joeseverino/severino-vault-mcp/v3/internal/testkit"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

func find(v *core.Vault, q string) *jsonx.Obj {
	return core.Find(v, q, core.FindArgs{By: "relevance", Limit: 10, ContextLines: 1})
}

func findBy(v *core.Vault, q, by string) *jsonx.Obj {
	return core.Find(v, q, core.FindArgs{By: by, Limit: 10, ContextLines: 1})
}

// findFull is find's whole, unmasked result.
func findFull(v *core.Vault, q, by string) *jsonx.Obj {
	return core.Find(v, q, core.FindArgs{By: by, Limit: 10, ContextLines: 1, Full: true})
}

// ----- the two-vault fixture from test_core_tools ------------------------------------

type twoVaults struct{ labs, edu *core.Vault }

func newTwoVaults(t *testing.T) twoVaults {
	tmp := tk.Dir(t)
	labs := filepath.Join(tmp, "labs")
	tk.Doc(t, filepath.Join(labs, "03 Runbooks", "Add Proxy Host.md"), `
doc_id: rb-add-proxy-host
title: Add Proxy Host
doc_type: runbook
system: Nginx Proxy Manager
environment: homelab
status: active
sensitivity: internal
last_reviewed: 2026-01-01
related_projects: [homelab-apps]
tags: [nginx]
`, "## Goal\n\nExpose a service through the proxy.\n")
	_ = os.MkdirAll(filepath.Join(labs, "01 Projects", "homelab-apps"), 0o755)
	tk.Write(t, filepath.Join(labs, "03 Runbooks", "Untagged.md"), "# Untagged\n")

	edu := filepath.Join(tmp, "edu")
	tk.Doc(t, filepath.Join(edu, "01 Projects", "CS6250", "index.md"), `
doc_id: course-cs6250
title: Computer Networks
doc_type: course
system: Georgia Tech
environment: gatech
status: active
sensitivity: internal
last_reviewed: 2026-01-01
`, "## Site\n\n- Routing and BGP.\n")
	tk.Doc(t, filepath.Join(edu, "03 Runbooks", "Exam Answers.md"), `
doc_id: res-exam-answers
title: Exam Answers
doc_type: resource
system: Georgia Tech
environment: gatech
status: active
sensitivity: restricted
last_reviewed: 2026-01-01
`, "## Answers\n\nsecret body\n")
	tk.Write(t, filepath.Join(edu, "03 Runbooks", "Lecture.md"), "# Lecture\n")

	mk := func(name, root string, p *schema.Profile) *core.Vault {
		env := tk.Env(root, "SVMC_RESTRICTED_UNLOCK_AUDIT_LOG", filepath.Join(tmp, name+"-audit.log"))
		return core.NewVault(name, config.Load("", env), p)
	}
	return twoVaults{mk("labs", labs, schema.Labs), mk("edu", edu, schema.Education)}
}

func TestFindRoutesToTheNamedVault(t *testing.T) {
	v := newTwoVaults(t)
	labs := find(v.labs, "proxy host")
	if labs.Str("mode") != "relevance" || tk.Get(labs, "match_count") != 1 {
		t.Fatalf("labs find: %v", jsonx.Compact(labs))
	}
	if got := tk.IDs(tk.Hits(labs, "hits")); !slices.Equal(got, []string{"rb-add-proxy-host"}) {
		t.Fatal(got)
	}
	if len(tk.Hits(find(v.edu, "proxy host"), "hits")) != 0 {
		t.Fatal("edu should not see labs docs")
	}
	if got := tk.IDs(tk.Hits(find(v.edu, "networks"), "hits")); !slices.Equal(got, []string{"course-cs6250"}) {
		t.Fatal(got)
	}
}

func findWith(v *core.Vault, q string, a core.FindArgs) *jsonx.Obj {
	if a.By == "" {
		a.By = "relevance"
	}
	a.Limit, a.ContextLines = 10, 1
	return core.Find(v, q, a)
}

func TestFindFiltersNarrowEitherModeAndKeepTheRanking(t *testing.T) {
	v := newTwoVaults(t)
	labs := v.labs.Config.VaultPath
	tk.Doc(t, filepath.Join(labs, "03 Runbooks", "Proxy Logs.md"), `
doc_id: rb-proxy-logs
title: Proxy Logs
doc_type: runbook
system: Caddy
environment: homelab
status: active
sensitivity: internal
last_reviewed: 2026-01-01
related_projects: [edge-dns]
`, "## Goal\n\nRead the proxy logs.\n")
	tk.Doc(t, filepath.Join(labs, "03 Runbooks", "Rotate Certs.md"), `
doc_id: rb-rotate-certs
title: Rotate Certs
doc_type: runbook
system: Nginx Proxy Manager
environment: homelab
status: active
sensitivity: internal
last_reviewed: 2026-01-01
related_projects: [homelab-apps]
`, "## Goal\n\nRenew the certificate the proxy serves.\n")

	if got := tk.IDs(tk.Hits(find(v.labs, "proxy"), "hits")); !slices.Contains(got, "rb-proxy-logs") {
		t.Fatalf("unfiltered find should see every proxy doc: %v", got)
	}
	r := findWith(v.labs, "proxy", core.FindArgs{Project: "homelab-apps"})
	if got := tk.IDs(tk.Hits(r, "hits")); !slices.Equal(got, []string{"rb-add-proxy-host", "rb-rotate-certs"}) {
		t.Fatalf("project filter, ranked by relevance: %v", got)
	}
	if tk.Get(r, "filters.project") != "homelab-apps" || r.Has("quick_index_matches") {
		t.Fatal(jsonx.Compact(r))
	}
	if got := tk.IDs(tk.Hits(findWith(v.labs, "proxy", core.FindArgs{System: "nginx"}), "hits")); !slices.Equal(got, []string{"rb-add-proxy-host", "rb-rotate-certs"}) {
		t.Fatalf("system filter is a case-insensitive substring: %v", got)
	}
	if got := tk.IDs(tk.Hits(findWith(v.labs, "proxy", core.FindArgs{System: "caddy", Project: "EDGE"}), "hits")); !slices.Equal(got, []string{"rb-proxy-logs"}) {
		t.Fatalf("both filters apply together: %v", got)
	}
	if n := tk.Get(findWith(v.labs, "proxy", core.FindArgs{System: "caddy", Project: "homelab-apps"}), "match_count"); n != 0 {
		t.Fatalf("filters must all hold: %v", n)
	}
	if n := tk.Get(findWith(v.edu, "proxy", core.FindArgs{Project: "homelab-apps"}), "match_count"); n != 0 {
		t.Fatal("edu project filter crossed vaults")
	}
}

func TestFindTextModeHonorsTheFilters(t *testing.T) {
	requireRG(t)
	root := tk.FakeVault(t)
	v := tk.Vault(root)
	const target = "rb-add-nginx-proxy-host"
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "NPM Backup.md"), `
doc_id: rb-npm-backup
title: NPM Backup
doc_type: runbook
system: Nginx Proxy Manager
environment: homelab
status: active
sensitivity: internal
last_reviewed: 2026-01-01
`, "## Steps\n\nBack up NPM before enabling https.\n")
	tk.Doc(t, filepath.Join(root, "01 Projects", "client-edge-dns", "index.md"), `doc_id: project-client-edge-dns
title: Client Edge DNS
doc_type: architecture_note
system: Client Edge DNS
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-01-01
`, "# Client Edge DNS\n")
	if r := core.SetFrontmatter(v, "03 Runbooks/Add Nginx Proxy Host.md", write.With().List("related_projects", write.ListOp{Add: []string{"client-edge-dns"}})); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	// One query takes the all-words path, the other the ripgrep path.
	for _, q := range []string{"npm https", "NPM"} {
		if got := tk.IDs(tk.Hits(findBy(v, q, "text"), "hits")); !slices.Contains(got, "rb-npm-backup") || !slices.Contains(got, target) {
			t.Fatalf("%s unfiltered: %v", q, got)
		}
		r := findWith(v, q, core.FindArgs{By: "text", Project: "client-edge"})
		if got := tk.IDs(tk.Hits(r, "hits")); r.Has("fallback") || !slices.Equal(got, []string{target}) {
			t.Fatalf("%s filtered: %s", q, jsonx.Compact(r))
		}
	}
}

func requireRG(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep not installed")
	}
}

func TestFindTextNeverSearchesRestrictedBodies(t *testing.T) {
	requireRG(t)
	v := newTwoVaults(t)
	if tk.Get(findBy(v.edu, "secret body", "text"), "match_count") != 0 {
		t.Fatal("restricted body searched")
	}
	hits := findWith(v.edu, "routing and bgp", core.FindArgs{By: "text", Fields: []string{"doc_id", "snippets"}})
	if tk.Get(hits, "match_count") != 1 || tk.Get(hits, "hits.0.doc_id") != "course-cs6250" {
		t.Fatal(jsonx.Compact(hits))
	}
	if snips, _ := tk.Get(hits, "hits.0.snippets").([]*jsonx.Obj); len(snips) == 0 {
		t.Fatal("no snippets")
	}
}

func TestReadDocIsScopedToItsVault(t *testing.T) {
	v := newTwoVaults(t)
	found := core.ReadDoc(v.labs, "rb-add-proxy-host", core.ReadArgs{})
	if !found.Bool("found") || !found.Bool("body_released") || !strings.Contains(found.Str("body"), "Expose a service") {
		t.Fatal(jsonx.Compact(found))
	}
	if core.ReadDoc(v.edu, "rb-add-proxy-host", core.ReadArgs{}).Bool("found") {
		t.Fatal("edu found a labs doc")
	}
}

func TestRestrictedBodyStaysGatedPerVault(t *testing.T) {
	v := newTwoVaults(t)
	withheld := core.ReadDoc(v.edu, "res-exam-answers", core.ReadArgs{})
	if withheld.Bool("body_released") || withheld.Has("body") || tk.Get(withheld, "unlock.result") != "not_requested" {
		t.Fatal(jsonx.Compact(withheld))
	}
	requested := core.ReadDoc(v.edu, "res-exam-answers", core.ReadArgs{IncludeRestricted: true})
	if requested.Bool("body_released") || requested.Has("body") || tk.Get(requested, "unlock.result") != "unconfigured" {
		t.Fatal(jsonx.Compact(requested))
	}
}

func TestResourcesRenderPerVault(t *testing.T) {
	v := newTwoVaults(t)
	if !strings.Contains(core.RenderDoc(v.edu, "course-cs6250"), "Routing and BGP") {
		t.Fatal("edu resource")
	}
	if !strings.Contains(core.RenderDoc(v.labs, "course-cs6250"), "Not Found") {
		t.Fatal("labs resource found an edu doc")
	}
	if strings.Contains(core.RenderDoc(v.edu, "res-exam-answers"), "secret body") {
		t.Fatal("restricted resource leaked")
	}
}

func TestSetFrontmatterValidatesAgainstEachVaultsProfile(t *testing.T) {
	v := newTwoVaults(t)
	fields := write.With("doc_id", "course-cs6200", "title", "Lecture", "doc_type", "course", "system", "Georgia Tech", "environment", "gatech")
	rejected := core.SetFrontmatter(v.labs, "03 Runbooks/Untagged.md", fields)
	if rejected.Bool("ok") || !strings.Contains(rejected.Str("error"), "doc_type") {
		t.Fatal(jsonx.Compact(rejected))
	}
	created := core.SetFrontmatter(v.edu, "03 Runbooks/Lecture.md", fields)
	if !created.Bool("ok") {
		t.Fatal(jsonx.Compact(created))
	}
	if !core.ReadDoc(v.edu, "course-cs6200", core.ReadArgs{}).Bool("found") {
		t.Fatal("created doc not found")
	}
}

func TestSetFrontmatterCreateNeedsIdentityFields(t *testing.T) {
	v := newTwoVaults(t)
	r := core.SetFrontmatter(v.labs, "03 Runbooks/Untagged.md", write.With("title", "Untagged"))
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "doc_id") || !strings.Contains(r.Str("error"), "doc_type") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestSetFrontmatterCreateMergesAddLists(t *testing.T) {
	v := newTwoVaults(t)
	r := core.SetFrontmatter(v.labs, "03 Runbooks/Untagged.md", write.With("doc_id", "rb-untagged", "title", "Untagged", "doc_type", "runbook", "system", "misc").List("tags", write.ListOp{Set: []string{"one"}, HasSet: true, Add: []string{"two"}}))
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	hit := tk.Hits(findWith(v.labs, "untagged", core.FindArgs{Fields: []string{"tags"}}), "hits")[0]
	if tags, _ := hit.Get("tags"); !slices.Equal(tags.([]string), []string{"one", "two"}) {
		t.Fatal(tags)
	}
}

func TestSetFrontmatterUpdatesInPlaceAndKeepsDocID(t *testing.T) {
	v := newTwoVaults(t)
	renamed := core.SetFrontmatter(v.labs, "03 Runbooks/Add Proxy Host.md", write.With("doc_id", "rb-other"))
	if renamed.Bool("ok") || !strings.Contains(renamed.Str("error"), "immutable") {
		t.Fatal(jsonx.Compact(renamed))
	}
	updated := core.SetFrontmatter(v.labs, "03 Runbooks/Add Proxy Host.md", write.With("status", "deprecated").List("tags", write.ListOp{Add: []string{"proxy"}}))
	if !updated.Bool("ok") {
		t.Fatal(jsonx.Compact(updated))
	}
	if cf, _ := updated.Get("changed_fields"); !slices.Equal(cf.([]string), []string{"status", "tags"}) {
		t.Fatal(cf)
	}
}

// ----- the fake_vault cases from test_search ------------------------------------

func TestDuplicateDocIDIsExcludedAndReportedAtRuntime(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Duplicate.md"), `
doc_id: rb-add-nginx-proxy-host
title: Duplicate Nginx Runbook
doc_type: runbook
system: Duplicate
environment: other
status: active
sensitivity: internal
`, "# Duplicate\n")
	v := tk.Vault(root)
	r := core.ReadDoc(v, "rb-add-nginx-proxy-host", core.ReadArgs{})
	paths, _ := r.Get("paths")
	sorted := slices.Sorted(slices.Values(paths.([]string)))
	if r.Bool("found") || !r.Bool("ambiguous") || !slices.Equal(sorted, []string{"03 Runbooks/Add Nginx Proxy Host.md", "03 Runbooks/Duplicate.md"}) {
		t.Fatal(jsonx.Compact(r))
	}
	for _, h := range tk.Hits(find(v, "nginx proxy"), "hits") {
		if h.Str("doc_id") == "rb-add-nginx-proxy-host" {
			t.Fatal("duplicate ranked")
		}
	}
	res := core.RenderDoc(v, "rb-add-nginx-proxy-host")
	if !strings.Contains(res, "# Duplicate Vault Doc ID") || !strings.Contains(res, "03 Runbooks/Duplicate.md") {
		t.Fatal(res)
	}
}

func TestFindRanksNginxQuery(t *testing.T) {
	r := find(tk.Vault(tk.FakeVault(t)), "nginx proxy")
	if tk.Get(r, "hits.0.doc_id") != "rb-add-nginx-proxy-host" {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindMatchesBodyOnlyTerm(t *testing.T) {
	r := find(tk.Vault(tk.FakeVault(t)), "expose a service")
	if tk.Get(r, "hits.0.doc_id") != "rb-add-nginx-proxy-host" {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindBodySignalDoesNotOutrankADirectTagHit(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Doc(t, filepath.Join(root, "02 Infrastructure", "Mentions HTTPS.md"), `
doc_id: infra-mentions-https
title: Edge Notes
doc_type: architecture_note
system: Misc
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
tags: [notes]
`, "We terminate HTTPS at the edge. HTTPS HTTPS HTTPS everywhere, lots of HTTPS.\n")
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "HTTPS Runbook.md"), `
doc_id: rb-https-setup
title: HTTPS Setup
doc_type: runbook
system: TLS
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
tags: [https, tls]
`, "Steps.\n")
	if r := find(tk.Vault(root), "https"); tk.Get(r, "hits.0.doc_id") != "rb-https-setup" {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindIgnoresPureStopwordQuery(t *testing.T) {
	if r := find(tk.Vault(tk.FakeVault(t)), "a the of and to"); len(tk.Hits(r, "hits")) != 0 {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindRanksNormalSSHAboveRecovery(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "SSH Into VPS.md"), `
doc_id: rb-ssh-into-vps
title: SSH Into VPS
doc_type: runbook
system: sl-cloud-edge-01
environment: vps
status: active
sensitivity: internal
last_reviewed: 2026-05-17
tags: [vps, ssh, access, cloud-edge]
`, "## Connect\n\n```bash\nssh edge\n```\n")
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Recover SSH Access.md"), `
doc_id: rb-recover-ssh-cloud-edge
title: Recover SSH Access
doc_type: recovery_procedure
system: sl-cloud-edge-01
environment: vps
status: active
sensitivity: internal
last_reviewed: 2026-05-16
tags: [vps]
`, "Use only when `ssh edge` is refused or times out.\n")
	if r := find(tk.Vault(root), "how do i ssh into the VPS"); tk.Get(r, "hits.0.doc_id") != "rb-ssh-into-vps" {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindIncludesQuickIndexRecommendation(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Doc(t, filepath.Join(root, "02 Infrastructure", "AdGuard Home Setup.md"), `
doc_id: infra-adguard-home
title: AdGuard Home Setup
doc_type: architecture_note
system: AdGuard Home
environment: homelab
status: active
sensitivity: internal
last_reviewed: 2026-05-17
tags: [homelab, adguard, home]
`, "# AdGuard Home Setup\n\nAdGuard Home runs as a Docker container.\n")
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Quick Index.md"), `
doc_id: report-playbook-mcp-index
title: Example Operations Vault Quick Index
doc_type: public_article_draft
system: Vault MCP
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
tags: [index, mcp, navigation]
`, "# Example Operations Vault Quick Index\n\n| Intent | Command | Doc |\n|---|---|---|\n"+
		"| Check AdGuard Home container status | `ssh docker.internal.example 'cd /opt/apps/adguard && docker compose ps'` | [[AdGuard Home Setup]] |\n")
	r := find(tk.Vault(root), "how do i check the status of the adguard home container?")
	if tk.Get(r, "hits.0.doc_id") != "infra-adguard-home" || tk.Get(r, "recommended.target_doc_id") != "infra-adguard-home" || !strings.Contains(tk.Get(r, "recommended.command").(string), "docker compose ps") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindDoesNotRecommendConflictingQuickIndexDoc(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Doc(t, filepath.Join(root, "03 Runbooks", "Quick Index.md"), `
doc_id: report-playbook-mcp-index
title: Example Operations Vault Quick Index
doc_type: public_article_draft
system: Vault MCP
environment: other
status: active
sensitivity: internal
last_reviewed: 2026-05-01
tags: [index, mcp, navigation]
`, "# Example Operations Vault Quick Index\n\n| Intent | Command | Doc |\n|---|---|---|\n"+
		"| Run Vault MCP tests | `cd repo && scripts/check.sh` | [[Generate Internal Service Certificate]] |\n"+
		"| Check Vault MCP config index | `severino-vault-mcp doctor` | [[Generate Internal Service Certificate]] |\n")
	r := findFull(tk.Vault(root), "restart vault mcp", "relevance")
	if tk.Get(r, "hits.0.doc_id") == "rb-generate-internal-cert" || !r.Has("quick_index_matches") || r.Has("recommended") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestReadDocWithholdsRestrictedBody(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	if tk.Get(find(v, "local pki"), "hits.0.doc_id") != "infra-local-pki" {
		t.Fatal("hit")
	}
	r := core.ReadDoc(v, "infra-local-pki", core.ReadArgs{})
	if !r.Bool("found") || r.Bool("body_released") || r.Has("body") || !strings.Contains(strings.ToLower(r.Str("advisory")), "restricted") {
		t.Fatal(jsonx.Compact(r))
	}
}

const unlockRef = "op://Private-Vault/Unlock-Item/password"

// withApprove replaces the 1Password read with one that answers err, clears
// any service-account token this process carries, and counts the calls.
func withApprove(t *testing.T, err error) *int {
	t.Helper()
	t.Setenv(gate.ServiceAccountToken, "")
	if e := os.Unsetenv(gate.ServiceAccountToken); e != nil {
		t.Fatal(e)
	}
	calls := 0
	prev := gate.Approve
	gate.Approve = func(ref string) error {
		calls++
		if ref != unlockRef {
			t.Errorf("approve asked for %q", ref)
		}
		return err
	}
	t.Cleanup(func() { gate.Approve = prev })
	return &calls
}

func unlockVault(t *testing.T, ref string) (*core.Vault, string) {
	t.Helper()
	root := tk.FakeVault(t)
	audit := filepath.Join(root, "audit.log")
	return tk.Vault(root, config.UnlockRefVar, ref, "SVMC_RESTRICTED_UNLOCK_AUDIT_LOG", audit), audit
}

func TestReadDocRestrictedNeedsAnUnlockRef(t *testing.T) {
	calls := withApprove(t, nil)
	v, audit := unlockVault(t, "")
	r := core.ReadDoc(v, "infra-local-pki", core.ReadArgs{IncludeRestricted: true})
	if r.Bool("body_released") || r.Has("body") || tk.Get(r, "unlock.result") != "unconfigured" ||
		!strings.Contains(tk.Get(r, "unlock.message").(string), "set restricted.unlock_ref") || *calls != 0 {
		t.Fatal(jsonx.Compact(r), *calls)
	}
	if log := tk.Read(t, audit); !strings.Contains(log, "doc_id=infra-local-pki result=unconfigured") {
		t.Fatal(log)
	}
}

func TestReadDocReleasesRestrictedAfterApproval(t *testing.T) {
	calls := withApprove(t, nil)
	v, audit := unlockVault(t, unlockRef)
	r := core.ReadDoc(v, "infra-local-pki", core.ReadArgs{IncludeRestricted: true})
	if !r.Bool("body_released") || !strings.Contains(r.Str("body"), "CA private key") || !r.Bool("override_used") ||
		tk.Get(r, "unlock.result") != "approved" || *calls != 1 {
		t.Fatal(jsonx.Compact(r))
	}
	if log := tk.Read(t, audit); !strings.Contains(log, "doc_id=infra-local-pki result=approved") {
		t.Fatal(log)
	}
}

func TestReadDocKeepsRestrictedLockedWhenApprovalFails(t *testing.T) {
	withApprove(t, errors.New("op read failed: exit status 1"))
	v, audit := unlockVault(t, unlockRef)
	r := core.ReadDoc(v, "infra-local-pki", core.ReadArgs{IncludeRestricted: true})
	if r.Bool("body_released") || r.Has("body") || tk.Get(r, "unlock.result") != "withheld" ||
		!strings.Contains(tk.Get(r, "unlock.message").(string), "exit status 1") {
		t.Fatal(jsonx.Compact(r))
	}
	if log := tk.Read(t, audit); !strings.Contains(log, "result=withheld") {
		t.Fatal(log)
	}
}

func TestReadDocRefusesUnlockUnderAServiceAccount(t *testing.T) {
	calls := withApprove(t, nil)
	t.Setenv(gate.ServiceAccountToken, "ops_x")
	v, audit := unlockVault(t, unlockRef)
	r := core.ReadDoc(v, "infra-local-pki", core.ReadArgs{IncludeRestricted: true})
	if r.Bool("body_released") || r.Has("body") || tk.Get(r, "unlock.result") != "service-account-refused" || *calls != 0 {
		t.Fatal(jsonx.Compact(r), *calls)
	}
	if log := tk.Read(t, audit); !strings.Contains(log, "result=service-account-refused") || strings.Contains(log, "ops_x") {
		t.Fatal(log)
	}
}

func TestReadDocReturnsBodyForInternal(t *testing.T) {
	r := core.ReadDoc(tk.Vault(tk.FakeVault(t)), "rb-add-nginx-proxy-host", core.ReadArgs{})
	if !r.Bool("body_released") || !strings.Contains(r.Str("body"), "## Goal") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestReadDocResolvesLocalAliases(t *testing.T) {
	r := core.ReadDoc(tk.Vault(tk.FakeVault(t)), "https proxy", core.ReadArgs{})
	if !r.Bool("found") || r.Str("doc_id") != "rb-add-nginx-proxy-host" || tk.Get(r, "resolved_from_alias.matched_alias") != "https proxy" || !r.Bool("body_released") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestReadDocAliasPreservesRestrictedGate(t *testing.T) {
	r := core.ReadDoc(tk.Vault(tk.FakeVault(t)), "offline ca", core.ReadArgs{})
	if !r.Bool("found") || r.Str("doc_id") != "infra-local-pki" || r.Bool("body_released") || r.Has("body") ||
		tk.Get(r, "resolved_from_alias.target_doc_id") != "infra-local-pki" {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestReadDocMissingDocGuidesDiscovery(t *testing.T) {
	r := core.ReadDoc(tk.Vault(tk.FakeVault(t)), "not a doc", core.ReadArgs{})
	steps, _ := r.Get("next_steps")
	if r.Bool("found") || len(steps.([]string)) != 1 || !strings.HasPrefix(steps.([]string)[0], `find(query="not a doc")`) {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestQuickIndexAndDocResources(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	if qi := core.RenderDoc(v, core.QuickIndexDocID); !strings.Contains(qi, "# Example Operations Vault Quick Index") || !strings.Contains(qi, "rb-add-nginx-proxy-host") {
		t.Fatal(qi)
	}
	if d := core.RenderDoc(v, "rb-add-nginx-proxy-host"); !strings.Contains(d, "## Goal") || !strings.Contains(d, "Expose an internal service") {
		t.Fatal(d)
	}
	if d := core.RenderDoc(v, "infra-local-pki"); !strings.Contains(d, "restricted") || !strings.Contains(d, "infra-local-pki") || strings.Contains(d, "CA private key lives offline") {
		t.Fatal(d)
	}
	if d := core.RenderDoc(v, "rb-does-not-exist"); !strings.Contains(d, "# Vault Doc Not Found") || !strings.Contains(d, "rb-does-not-exist") {
		t.Fatal(d)
	}
}

func TestReadDocReleasesSensitiveWithAdvisory(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	core.SetFrontmatter(v, "03 Runbooks/Add Nginx Proxy Host.md", write.With("sensitivity", "sensitive"))
	r := core.ReadDoc(v, "rb-add-nginx-proxy-host", core.ReadArgs{})
	if !r.Bool("body_released") || !strings.Contains(r.Str("body"), "## Goal") || !strings.Contains(strings.ToLower(r.Str("advisory")), "sensitive") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestSetFrontmatterValidatesEnums(t *testing.T) {
	r := core.SetFrontmatter(tk.Vault(tk.FakeVault(t)), "01 Projects/untagged.md",
		write.With("doc_id", "bad-prefix-foo", "title", "Foo", "doc_type", "runbook", "system", "Foo"))
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "doc_id") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestSetFrontmatterAcceptsHomelabEnvironmentAndCreates(t *testing.T) {
	root := tk.FakeVault(t)
	r := core.SetFrontmatter(tk.Vault(root), "01 Projects/untagged.md", write.With("doc_id", "project-homelab-untagged", "title", "Homelab Untagged", "doc_type", "architecture_note", "system", "Homelab", "environment", "homelab"))
	if !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	body := tk.Read(t, filepath.Join(root, "01 Projects", "untagged.md"))
	if !strings.HasPrefix(body, "---") || !strings.Contains(body, "environment: homelab") || !strings.Contains(body, "doc_id: project-homelab-untagged") {
		t.Fatal(body)
	}
}

func TestSetFrontmatterRefusesDocIDChange(t *testing.T) {
	r := core.SetFrontmatter(tk.Vault(tk.FakeVault(t)), "03 Runbooks/Add Nginx Proxy Host.md",
		write.With("doc_id", "rb-something-else", "title", "X", "doc_type", "runbook", "system", "X"))
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "immutable") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestSetFrontmatterRegistersABlockWithoutDocID(t *testing.T) {
	root := tk.FakeVault(t)
	path := filepath.Join(root, "01 Projects", "stub.md")
	tk.Write(t, path, "---\ntags: [ci]\ncreated: 2026-06-01\n---\n# Stub\n")
	set := write.With("doc_id", "note-stub", "title", "Stub", "doc_type", "architecture_note", "system", "Stub", "environment", "other", "status", "active", "sensitivity", "internal")
	if r := core.SetFrontmatter(tk.Vault(root), "01 Projects/stub.md", set); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	if body := tk.Read(t, path); !strings.HasPrefix(body, "---\ndoc_id: note-stub\n") || !strings.Contains(body, "created: 2026-06-01") {
		t.Fatal(body)
	}
	if r := core.SetFrontmatter(tk.Vault(root), "01 Projects/stub.md", write.With("doc_id", "note-other")); r.Bool("ok") || !strings.Contains(r.Str("error"), "immutable") {
		t.Fatal(jsonx.Compact(r))
	}
	tk.Write(t, filepath.Join(root, "01 Projects", "stub2.md"), "---\ntags: [ci]\n---\n# Stub 2\n")
	if r := core.SetFrontmatter(tk.Vault(root), "01 Projects/stub2.md", write.With("doc_id", "note-stub")); r.Bool("ok") || !strings.Contains(r.Str("error"), "already exists") {
		t.Fatal(jsonx.Compact(r))
	}
}

// Without relative_path, doc_id names the doc as every tool names one, and
// is no change to it; with relative_path naming a file without frontmatter,
// doc_id is still the id it registers under.
func TestSetFrontmatterNamesTheDocByDocIDAlone(t *testing.T) {
	root := tk.FakeVault(t)
	v := tk.Vault(root)
	rel := "03 Runbooks/Add Nginx Proxy Host.md"
	for ref, status := range map[string]string{"rb-add-nginx-proxy-host": "deprecated", "Add Nginx Proxy Host": "draft", rel: "active"} {
		r := core.SetFrontmatter(v, "", write.With("doc_id", ref, "status", status))
		if !r.Bool("ok") {
			t.Fatalf("%s: %s", ref, jsonx.Compact(r))
		}
		fm := frontmatter.NewNote(tk.Read(t, filepath.Join(root, rel))).FM
		if fm.Str("status") != status || fm.Str("doc_id") != "rb-add-nginx-proxy-host" {
			t.Fatalf("%s: status %q doc_id %q", ref, fm.Str("status"), fm.Str("doc_id"))
		}
	}
	missing := core.SetFrontmatter(v, "", write.With("doc_id", "note-nowhere", "status", "draft"))
	if missing.Bool("ok") || !strings.Contains(jsonx.Compact(missing), `relative_path`) {
		t.Fatal(jsonx.Compact(missing))
	}
	if r := core.SetFrontmatter(v, "", write.With("status", "draft")); r.Bool("ok") || !strings.Contains(r.Str("error"), "doc_id or relative_path") {
		t.Fatal(jsonx.Compact(r))
	}
	tk.Write(t, filepath.Join(root, "01 Projects", "stub.md"), "# Stub\n")
	set := write.With("doc_id", "note-stub", "title", "Stub", "doc_type", "architecture_note", "system", "Stub")
	if r := core.SetFrontmatter(v, "01 Projects/stub.md", set); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	if fm := frontmatter.NewNote(tk.Read(t, filepath.Join(root, "01 Projects", "stub.md"))).FM; fm.Str("doc_id") != "note-stub" {
		t.Fatal("stub not registered under note-stub")
	}
}

func TestSetFrontmatterTouchesLastReviewed(t *testing.T) {
	root := tk.FakeVault(t)
	r := core.SetFrontmatter(tk.Vault(root), "03 Runbooks/Add Nginx Proxy Host.md",
		write.With().List("tags", write.ListOp{Add: []string{"proxy"}}).Touched("last_reviewed"))
	cf, _ := r.Get("changed_fields")
	if !r.Bool("ok") || !slices.Contains(cf.([]string), "last_reviewed") || !slices.Contains(cf.([]string), "tags") {
		t.Fatal(jsonx.Compact(r))
	}
	body := tk.Read(t, filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md"))
	if !strings.Contains(body, "proxy") || !strings.Contains(body, "doc_id: rb-add-nginx-proxy-host") {
		t.Fatal(body)
	}
}

func TestSetFrontmatterPreservesMultilineScalar(t *testing.T) {
	root := tk.FakeVault(t)
	p := filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md")
	text := tk.Read(t, p)
	tk.Write(t, p, strings.Replace(text, "tags:\n  - nginx\n  - network-operations\n",
		"tags:\n  - nginx\n  - network-operations\nnotes: >-\n  First line of context.\n  Second line of context.\n", 1))
	if r := core.SetFrontmatter(tk.Vault(root), "03 Runbooks/Add Nginx Proxy Host.md", write.With("title", "Add an Nginx Proxy Host")); !r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
	if !strings.Contains(tk.Read(t, p), "notes: First line of context. Second line of context.") {
		t.Fatal(tk.Read(t, p))
	}
}

func TestSetFrontmatterKeepsOriginalOnAtomicWriteFailure(t *testing.T) {
	root := tk.FakeVault(t)
	p := filepath.Join(root, "03 Runbooks", "Add Nginx Proxy Host.md")
	original := tk.Read(t, p)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := filepath.Dir(p)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	r := core.SetFrontmatter(tk.Vault(root), "03 Runbooks/Add Nginx Proxy Host.md", write.With("title", "Should Not Persist"))
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "write failed") || tk.Read(t, p) != original {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestSetFrontmatterCreateNeedsTheRequiredFields(t *testing.T) {
	r := core.SetFrontmatter(tk.Vault(tk.FakeVault(t)), "01 Projects/untagged.md", write.With("status", "active"))
	if r.Bool("ok") || !strings.Contains(r.Str("error"), "creating one needs") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindTextFindsTextInBody(t *testing.T) {
	requireRG(t)
	r := findBy(tk.Vault(tk.FakeVault(t)), "HTTPS via NPM", "text")
	if !slices.Contains(tk.IDs(tk.Hits(r, "hits")), "rb-add-nginx-proxy-host") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindTextAlwaysExcludesRestricted(t *testing.T) {
	requireRG(t)
	v := tk.Vault(tk.FakeVault(t))
	// Words, a ripgrep pattern, and a word only the restricted body holds.
	for _, q := range []string{"CA private key", "private.key", "offline"} {
		r := findFull(v, q, "text")
		if tk.Get(r, "excluded.restricted_skipped").(int) < 1 {
			t.Fatal(jsonx.Compact(r))
		}
		for _, h := range tk.Hits(r, "hits") {
			if h.Str("doc_id") == "infra-local-pki" && (h.Has("snippets") || h.Has("section_summary") || h.Has("heading")) {
				t.Fatalf("%q surfaced the restricted body: %s", q, jsonx.Compact(h))
			}
		}
		if q == "offline" && tk.Get(r, "match_count") != 0 {
			t.Fatalf("a body-only word found the restricted doc: %s", jsonx.Compact(r))
		}
	}
}

func TestFindTextMatchesEveryWordInAnyOrder(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	r := findFull(v, "npm https", "text")
	if tk.Get(r, "fallback") != nil || !slices.Contains(tk.IDs(tk.Hits(r, "hits")), "rb-add-nginx-proxy-host") {
		t.Fatal(jsonx.Compact(r))
	}
	h := tk.Hits(r, "hits")[0]
	if snips, _ := h.Get("snippets"); h.Str("section") == "" || len(snips.([]*jsonx.Obj)) == 0 {
		t.Fatal(jsonx.Compact(h))
	}
}

func TestFindServesReferenceAndReadOnlyFoldersAndValidateSkipsReadOnly(t *testing.T) {
	root := tk.FakeVault(t)
	tk.Write(t, filepath.Join(root, "04 Reference", "Example Toolchain Primer.md"), "---\ndoc_id: note-example-toolchain-primer\n"+
		"title: Example Toolchain Primer\ndoc_type: architecture_note\nsystem: example\nenvironment: other\nstatus: active\n"+
		"sensitivity: internal\n---\n\n# Example Toolchain Primer\n\nbody\n")
	tk.Write(t, filepath.Join(root, "00 Inbox", "capture.md"),
		"---\ndoc_id: inbox-20260101-120000\ncreated: 2026-01-01 12:00:00\n---\n\nA zanzibar capture.\n")
	v := tk.Vault(root)
	if r := findBy(v, "example toolchain primer", "relevance"); tk.Get(r, "hits.0.doc_id") != "note-example-toolchain-primer" {
		t.Fatal(jsonx.Compact(r))
	}
	if r := findBy(v, "zanzibar capture", "text"); tk.Get(r, "hits.0.doc_id") != "inbox-20260101-120000" {
		t.Fatal(jsonx.Compact(r))
	}
	if _, _, ok := core.CheckDoc(v, "00 Inbox/capture.md"); ok {
		t.Fatal("validate checked a read-only folder")
	}
	if _, problems, ok := core.CheckDoc(v, "04 Reference/Example Toolchain Primer.md"); !ok || len(problems) != 0 {
		t.Fatal(ok, problems)
	}
}

func TestFindTextFallsBackToRelevanceOnZeroHits(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	r := findBy(v, "network-operations zzzunmatched", "text")
	if tk.Get(r, "mode") != "text" || tk.Get(r, "fallback") != "relevance" ||
		!slices.Contains(tk.IDs(tk.Hits(r, "hits")), "rb-add-nginx-proxy-host") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindTextSkipsFrontmatterHits(t *testing.T) {
	requireRG(t)
	r := findFull(tk.Vault(tk.FakeVault(t)), "NPM", "text")
	for _, h := range tk.Hits(r, "hits") {
		if h.Str("doc_id") != "rb-add-nginx-proxy-host" {
			continue
		}
		snips, _ := h.Get("snippets")
		for _, s := range snips.([]*jsonx.Obj) {
			if n, _ := s.Get("line_number"); n.(int) < 17 {
				t.Fatal(jsonx.Compact(s))
			}
		}
		return
	}
	t.Fatal("nginx hit missing")
}

func repoRoot(t *testing.T) string {
	wd, _ := os.Getwd()
	return filepath.Join(wd, "..", "..")
}

func TestSampleVaultIsReproducible(t *testing.T) {
	v := tk.Vault(filepath.Join(repoRoot(t), "examples", "sample-vault"))
	if qi := core.RenderDoc(v, core.QuickIndexDocID); !strings.Contains(qi, "Example Operations Vault Quick Index") || !strings.Contains(qi, "rb-generate-internal-cert") {
		t.Fatal(qi)
	}
	if d := core.RenderDoc(v, "rb-generate-internal-cert"); !strings.Contains(d, "## Commands") || !strings.Contains(d, "./cert-gen <service>.internal.example") {
		t.Fatal(d)
	}
	if tk.Get(find(v, "generate internal certificate"), "hits.0.doc_id") != "rb-generate-internal-cert" {
		t.Fatal("cert search")
	}
	for _, id := range []string{"infra-offline-ca", "Offline CA", "offline ca"} {
		r := core.ReadDoc(v, id, core.ReadArgs{})
		if !r.Bool("found") || r.Str("doc_id") != "infra-offline-ca" || r.Bool("body_released") || r.Has("body") {
			t.Fatalf("%s: %s", id, jsonx.Compact(r))
		}
	}
	if !slices.Contains(tk.IDs(tk.Hits(findWith(v, "offline ca", core.FindArgs{System: "local pki"}), "hits")), "infra-offline-ca") {
		t.Fatal("system filter")
	}
}

func TestReadDocDefaultReturnsWholeBodyUnchanged(t *testing.T) {
	r := core.ReadDoc(tk.Vault(tk.FakeVault(t)), "rb-add-nginx-proxy-host", core.ReadArgs{})
	if r.Has("body_scope") || r.Has("section") || !strings.HasPrefix(r.Str("body"), "## Goal") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestReadDocSectionReturnsOnlyThatSpan(t *testing.T) {
	root := tk.FakeVault(t)
	tk.MultisectionDoc(t, root)
	r := core.ReadDoc(tk.Vault(root), "rb-backup-ops", core.ReadArgs{Sections: []string{"troubleshooting"}})
	body, _ := tk.Get(r, "sections.0.body").(string)
	if r.Has("body") || tk.Get(r, "sections.0.section") != "troubleshooting" || !strings.Contains(body, "resolver logs") ||
		strings.Contains(body, "Routine operations") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestReadDocUnknownSectionListsAvailable(t *testing.T) {
	root := tk.FakeVault(t)
	tk.MultisectionDoc(t, root)
	r := core.ReadDoc(tk.Vault(root), "rb-backup-ops", core.ReadArgs{Sections: []string{"nope"}})
	var slugs []string
	for _, s := range tk.Hits(r, "available_sections") {
		slugs = append(slugs, s.Str("section"))
	}
	if r.Bool("body_released") || r.Has("body") || !slices.Contains(slugs, "routine-operations") || !slices.Contains(slugs, "troubleshooting") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindHitCarriesSectionMenuAndReadReturnsIt(t *testing.T) {
	root := tk.FakeVault(t)
	tk.MultisectionDoc(t, root)
	v := tk.Vault(root)
	top := tk.Hits(find(v, "resolver latency troubleshooting"), "hits")[0]
	if top.Str("doc_id") != "rb-backup-ops" || top.Str("section") != "troubleshooting" || top.Has("body") || top.Str("section_summary") == "" {
		t.Fatal(jsonx.Compact(top))
	}
	hit := tk.Hits(find(v, "resolver latency"), "hits")[0]
	r := core.ReadDoc(v, hit.Str("doc_id"), core.ReadArgs{Sections: []string{hit.Str("section")}})
	if body, _ := tk.Get(r, "sections.0.body").(string); !strings.Contains(body, "resolver logs") || strings.Contains(body, "Routine operations") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindSectionsMatchesTheFindTool(t *testing.T) {
	root := tk.FakeVault(t)
	tk.MultisectionDoc(t, root)
	v := tk.Vault(root)
	q := "resolver latency troubleshooting"
	service := query.FindSections(v.Loader, q, 10, nil)
	tool := findFull(v, q, "relevance")
	sh, _ := service.Get("hits")
	th, _ := tool.Get("hits")
	if jsonx.Compact(sh) != jsonx.Compact(th) || tk.Get(service, "indexed_doc_count") != tk.Get(tool, "indexed_doc_count") {
		t.Fatal("service and tool disagree")
	}
}

func TestUnknownModeIsRefused(t *testing.T) {
	if r := findBy(tk.Vault(tk.FakeVault(t)), "x", "fuzzy"); !strings.Contains(r.Str("error"), "unknown mode") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestSetFrontmatterUnsetsAFieldAndItsListItems(t *testing.T) {
	root := tk.FakeVault(t)
	path := filepath.Join(root, "03 Runbooks", "Leftover.md")
	tk.Doc(t, path, `
doc_id: rb-leftover
title: Leftover
doc_type: runbook
system: misc
environment: homelab
status: active
sensitivity: internal
last_reviewed: 2026-01-01
stray_key:
  - one
  - two
tags: [keep]
`, "## Goal\n\nBody.\n")
	v := tk.Vault(root)
	rel := "03 Runbooks/Leftover.md"

	if r := core.SetFrontmatter(v, rel, write.Changes{}.Unsetting("title")); r.Bool("ok") || !strings.Contains(r.Str("error"), "title is required") {
		t.Fatal(jsonx.Compact(r))
	}
	if r := core.SetFrontmatter(v, rel, write.With("tags", []string{"x"}).Unsetting("tags")); r.Bool("ok") || !strings.Contains(r.Str("error"), "both set and unset") {
		t.Fatal(jsonx.Compact(r))
	}
	r := mustOK(t, core.SetFrontmatter(v, rel, write.Changes{}.Unsetting("stray_key")))
	if cf, _ := r.Get("changed_fields"); !slices.Equal(cf.([]string), []string{"stray_key"}) {
		t.Fatal(jsonx.Compact(r))
	}
	note := tk.Read(t, path)
	if strings.Contains(note, "stray_key") || strings.Contains(note, "- two") || !strings.Contains(note, "tags:") || !strings.Contains(note, "Body.") {
		t.Fatal(note)
	}
	if r := mustOK(t, core.SetFrontmatter(v, rel, write.Changes{}.Unsetting("stray_key"))); !r.Bool("no_op") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestTouchReviewedTakesADocIDATitleOrAPath(t *testing.T) {
	const rel = "03 Runbooks/Add Nginx Proxy Host.md"
	for _, ref := range []string{"rb-add-nginx-proxy-host", "Add Nginx Proxy Host", rel} {
		root := tk.FakeVault(t)
		r := core.TouchReviewed(tk.Vault(root), ref)
		if !r.Bool("ok") || r.Str("relative_path") != rel || r.Str("doc_id") != "rb-add-nginx-proxy-host" {
			t.Fatalf("%q: %s", ref, jsonx.Compact(r))
		}
		if body := tk.Read(t, filepath.Join(root, rel)); strings.Contains(body, "last_reviewed: 2025-01-01") || !strings.Contains(body, "last_reviewed: "+clock.TodayISO()) {
			t.Fatalf("%q: %s", ref, body)
		}
	}
	if r := core.TouchReviewed(tk.Vault(tk.FakeVault(t)), "No Such Doc"); r.Bool("ok") {
		t.Fatal(jsonx.Compact(r))
	}
}

func TestFindAQueryShapedLikeAnItemIDLeadsWithTheQueueRead(t *testing.T) {
	v := tk.Vault(tk.FakeVault(t))
	for _, by := range []string{"relevance", "text"} {
		r := findBy(v, " vmcp-104 ", by)
		steps, _ := tk.Get(r, "next_steps").([]string)
		if len(steps) == 0 || !strings.HasPrefix(steps[0], `queue(action="list", id="vmcp-104")`) {
			t.Fatalf("%s: %s", by, jsonx.Compact(r))
		}
	}
	for _, q := range []string{"nginx proxy", "vmcp", "daily-20260619"} {
		if steps := jsonx.Compact(tk.Get(find(v, q), "next_steps")); strings.Contains(steps, "queue(") {
			t.Fatalf("%q is no item id, or names a doc: %s", q, steps)
		}
	}
}
