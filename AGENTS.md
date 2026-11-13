# AGENTS.md: house rules for severino-vault-mcp

`CLAUDE.md` is a symlink to this file.

One Go binary: a stdio MCP server for every vault (labs, edu, and any vault a
provider adds) plus a CLI over the labs vault. Go 1.27, the official MCP SDK, and one
TOML parser; nothing else.

## Principles

- Use what exists before building: a platform built-in (Claude Code, MCP, Go's
  standard library, mise), a proven tool, or a primitive already in this repo.
  Build only what nothing proven does, and say what was checked.
- Prefer an open standard over a house format wherever one fits: MCP, JSON
  Schema, AIP-161 field masks, Agent Skills, Obsidian Tasks and Dataview fields,
  POSIX locks, ISO 8601. A house format needs a reason no standard covers.
- Decide formats before data exists: changing a shape after notes carry it is a
  migration.
- Emit once, derive everywhere: each fact, rule or shape has one source here
  (`schema` for field rules and the settable frontmatter fields, `fsx.Vault.Update` for writes, `core/fields.go` for
  masks, `core/next.go` for next steps, the command table for CLI surfaces) and
  everything else derives from it. A second copy is a defect; remove it and add
  the guard that stops a third. Source guards live in `internal/archtest`
  (`sections.Slugify` is the one slug function: `TestOneSlugFunction`;
  `sections.Body` splits a body and finds and edits its sections:
  `TestOneBodySplitter`; `fsx.Vault.ReadNote`/`frontmatter.ReadFile` read and
  split a note: `TestOneNoteReader`; field and value coercions live on
  `jsonx.Obj`, `jsonx.Strings`, `vault.CoerceList`, `fsx.IsDir` and `fsx.IsFile`:
  `TestOneCoercion`; `vault.ProjectFolders` lists the projects folder:
  `TestOneProjectLister`; `config.Under` tests a path inside a folder:
  `TestOneUnderCheck`; `core.resolveDoc` turns the doc reference every tool
  takes (doc_id, title or vault path) into a doc: `TestOneDocResolver`;
  `pystr.Quoted` writes a list into a message, and no fmt call formats a
  slice: `TestListsReachTextThroughQuoted`; an enum's "must be one of"
  wording is spelled only in `schema`, and every other message calls
  `schema.NotIn` or `Profile.FieldError`: `TestEnumWordingHasOneHome`;
  `core.Concepts` names each idea the tools share by one word, and no tool
  argument, result key or CLI argument is one of its synonyms:
  `TestOneNamePerConcept`; `sections.SplitResolution` and `sections.Resolve`
  read and write a log entry's resolution at its last mark:
  `TestOneResolutionMark`; `core.lineParses` parses a queue line once per
  call, so internal/core never changes a queue item's map or slice in
  place: `TestParsedItemsAreNeverChangedInPlace`).

## Shape

```
cmd/severino-vault-mcp   main: cli.Main
sources.go               embeds the Go sources --fingerprint hashes
internal/cli             command table -> parsing, --help, describe; one runner per subcommand
internal/mcpserver       the server: core tools, provider passthrough
internal/vaults          composes vaults: labs, edu (config present), providers
internal/provider        connects a provider: profile resource, tools, instructions
internal/core            the 8 shared tools, transport-free (the MCP adapter and tests both call these)
internal/{vault,sections,links,search,query,frontmatter,schema,gate,write,queue,daily,brief,doctor,education,hqmanifest}
                         the governance engine
internal/{config,fsx,jsonx,pystr,clock,tabular}  shared plumbing
internal/evals           the retrieval eval behind `mise run evals`
internal/testkit         throwaway vaults for tests; internal/fuzzseed: sample-vault fuzz seeds
internal/archtest        source guards (tests only): one home per fact
examples/sample-vault    the demo vault CI validates and replays
mise.toml                the tools and the gate's tasks; .golangci.yml its lint rules
docs/                    architecture, safety model, tool contract, testing and CI, releases
```

- HQ, the site, resume-engine and editor and agent hooks parse this output as JSON;
  the golden files pin its bytes. `jsonx.Obj` keeps insertion order on top of
  `encoding/json`, so a payload's key order is the order it was built in. The
  frontmatter parser is a constrained YAML subset (numbers and dates stay
  strings); don't swap in a YAML library for it.
- Every service returns one `*jsonx.Obj`; failures are `{"ok": false, "error": "..."}`,
  built only by `jsonx.Fail`/`jsonx.Failure` (`archtest.TestOneFailureEnvelope`).
  CLI subcommands exit 0/1 on `ok`, 2 on argument errors.
- The labs profile is `schema.Labs`. `schema --json` is the frozen shape HQ
  commits (`docs_index/schema.json`); `tests/golden/schema.json` pins it.
- No private domain lives here, not even by name. Providers are declared only
  in the operator's config (`[[providers]]`); the vault name, profile, tools
  and instructions arrive at runtime. Tests use a fake provider fixture.

## Contracts

- Consumers run the installed binary. `--fingerprint` (checked by `tools doctor`)
  hashes the embedded Go sources; `go run ./cmd/severino-vault-mcp --fingerprint`
  is the source side.
- `export education` JSON is read by jseverino.com (`bin/content-sync`) and
  resume-engine (`lib/reconcile-coursework`). Changing its shape is a contract
  change for both.
- `validate <path>...` is meant for editor and agent hooks that check every
  edited path: `<relative_path>: <problem>` lines and exit 1, silent exit 0 for paths
  no local vault indexes, exit 2 on usage. Its problems are `schema.Profile.Check`,
  the rules set_frontmatter writes by.
- `skills/vault/SKILL.md` is how agents use the tools; the server's
  instructions only point to it. Adding or cutting a tool changes the skill
  too (`TestTheVaultSkillNamesEveryRegisteredTool`). The repo root is a Claude
  Code plugin (`.claude-plugin/plugin.json`, `.mcp.json`).
- `tests/golden/`: `schema.json`, `labs.schema.json` (`schema --json-schema`,
  the interface for off-the-shelf validators and editors), `cli-describe.json`,
  `mcp-tools.txt`, `mcp-prompts.txt`. A diff there is a deliberate contract
  change; regenerate with the binary. The JSON Schema derives from `Profile.Settable`; a test
  holds it to `Profile.Check`'s verdict on every fixture doc.
- README's tool table, between its `tools:begin`/`tools:end` markers, is
  generated from the registered tools (name and the description's first
  paragraph); `TestReadmeToolsTable` fails on drift, and `mise run readme`
  rewrites it. Never edit it by hand.
- The note lock (`fsx.LockFile`, documented for outside writers in
  `docs/ai-tool-contract.md`): any process that writes a vault note, such as
  an append-only hook, takes an exclusive `flock` on
  `<state dir>/locks/<id>/<vault-relative path, "/" as "%">.lock` for the whole
  write; the lock lives outside the vault, and `<id>` is 16 hex of the SHA-256
  of the vault's resolved root path (rule and example in the contract doc).
  Changing the path rule is a contract change for every such writer.
- The session handoff (`internal/mcpserver/binary.go`): a server whose binary
  was replaced, between messages with every call answered but the client's
  open `subscriptions/listen` streams, first runs the new binary with
  `SVMC_SESSION_HANDOFF=probe`, which must print exactly `handoffReady`
  (`severino-vault-mcp session handoff 2`) and exit 0. It then execs it with
  `SVMC_SESSION_HANDOFF` set to the JSON `handoff`:
  `{"state": <mcp.ServerSessionState>, "listens": [<each open listen request
  as the client sent it>], "next": <the first byte of the waiting message>}`.
  The new process replays the listens to its SDK and sends, in place of their
  acknowledgement, a list-changed notification on each for every list it
  honors. A build that changes that format either still accepts the
  previous one and keeps answering its ready line, or bumps the version in
  `handoffReady`, so an older process refuses the takeover and keeps serving.
- The work queue (`queue` tool and CLI, `docs/ai-tool-contract.md#work-queue`):
  the item line grammar in `internal/queue`, the `queue_prefix` and `repos`
  keys of a project's `index.md`, the queue note's `last_id` (the whole
  largest id its prefix reached), the CLI's flags and compact JSON, and the
  order of a `ready` list (by priority, then as filed), and the
  resolutions a merge and a move close the old item with (`merged into
  <id>`, `moved to <id>`) are read by editor and agent hooks and by HQ.
  Changing any of them is a contract change for those callers; keep
  `Parse(Format(item)) == item`. Every new item's id comes from
  `queueStore.allocator`, which counts every queue note's ids and
  `last_id`; `queueStore.change` raises `last_id` in the same locked write
  as the body that passes it, and is its only writer (`schema.Field.WrittenBy`
  keeps `set_frontmatter` off it). A write across queue notes goes one note at
  a time through `queueStore.change`, the note that gains the work first
  and the old item's close last, so a failure between them leaves a
  duplicate, never a lost item.

## Safety

- `public`/`internal`/`sensitive` bodies are released; `restricted` is withheld
  unless the caller asks and the local unlock succeeds. Text search never reads
  restricted bodies.
- Writes are schema-specific: validate against the vault's profile, keep
  `doc_id` immutable, serialize with `frontmatter.Serialize`, and change an
  existing note only through `fsx.Vault.Update` (`AtomicCreate` for a new
  one, `Move` to relocate a note or a whole folder, under the lock of every
  note it moves at both paths). Update holds the note lock from read to rename and re-reads before
  the rename, re-running the edit if a writer that skipped the lock appended,
  so its edit function may run more than once. Everything is confined to the
  vault by `os.Root`. Never write vault files any other way:
  `archtest.TestOnlyFsxWritesFiles` fails on an `os` file write outside `fsx`.
- A doc's body is written through `write_doc` (`core.WriteDoc`, CLI
  `write-doc`): create checks the new block with `Profile.Check`, so a created
  doc passes `validate`; section edits change no frontmatter but `last_reviewed`.

## Verify

```bash
mise run check                  # the CI gate: every check:* task and golden, in parallel
mise run check:test             # one check alone (check:vet, check:lint, check:gofmt, ...), the fast inner loop
mise tasks                      # every task and what it checks
mise run golden                 # re-emit tests/golden and diff
mise run golden:update          # rewrite tests/golden from the binary (a deliberate contract change)
mise run evals --misses         # retrieval eval; SVMC_EVAL_VAULT=<vault> scores the real vault with evals/local/cases.json
mise run readme                 # regenerate README's tool table
mise run fuzz FuzzSplit         # one fuzz target, 20s (--time 1m for longer)
mise run bench IndexBuild       # benchmarks matching a pattern (all without one)
mise run install                # build into ~/.local/bin and print --fingerprint; main checkout only
```

- `go install` from a clone lands in mise's Go bin, off `PATH`; `mise run
  install` builds to `~/.local/bin` and refuses in a worktree.

- Run the eval before changing ranking, `find` output or tool descriptions,
  and raise `TestEvalFloors` when the numbers improve. Decide on the real-vault
  run: the fixture is a regression floor, too small to compare backends.
- `check:conflict-copies` refuses file names that look like sync conflict
  copies (ending in ` <number>.md`); name fixtures accordingly.

## Test idioms

- Hermetic: `internal/testkit` builds throwaway vaults (`FakeVault`,
  `MultisectionDoc`) and an env (`Env`) that points edu at a missing config
  and declares no providers, so no test reads this machine's real vaults.
- `mcpserver` tests drive the real server through an in-memory client; the
  provider seam is tested against the test binary re-executed as a provider.
- Seams: `gate.Approve` (the 1Password read behind the restricted unlock;
  no test runs the real `op`), `clock.Now`, `fsx.BeforeReplace` (the window
  between a rewrite's read and its rename; `testkit.AppendDuringWrite` lands
  an outside append there), `fsx.LockWait`. A failed atomic write is
  simulated with a read-only directory.
- Read a result by dotted path with `testkit.Get` and `testkit.Has`;
  `jsonx.Obj.Has` takes one key (`archtest.TestNoDottedPathReachesObjHas`).
- Compare a written body byte for byte as `text[frontmatter.BodyOffset(text):]`;
  `frontmatter.Split` trims the trailing newline.
- A fixture at a size edge ends without a newline, since the index trims a
  final one from a body, and a failure message prints sizes, never the body.
- A number decoded from CLI JSON is a float64, never equal to a Go int
  through `testkit.Get`; compare `jsonx.Compact` strings, as the CLI tests do.
- An end-to-end test of a client's protocol replays what that client
  sends (a wire log from the go-sdk's `mcp.LoggingTransport` around a real
  session), never the server's own idea of it.
