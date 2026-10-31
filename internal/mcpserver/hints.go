package mcpserver

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
)

// Every core tool works inside the vault on disk, never the open world.
var closedWorld = new(false)

// annotations are the core tools' behavior hints. set_frontmatter and
// write_doc are destructive: they overwrite values and sections. A tool is
// idempotent when repeating the same call leaves the vault as the first call
// did.
var annotations = map[string]*mcp.ToolAnnotations{
	"find":            {ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: closedWorld},
	"read_doc":        {ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: closedWorld},
	"set_frontmatter": {DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: closedWorld},
	"write_doc":       {DestructiveHint: new(true), OpenWorldHint: closedWorld},
	// A move keeps every byte and never replaces a file; repeating it finds
	// the doc already there.
	"move_doc": {DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: closedWorld},
	// A folder move rewrites links and related_projects in other notes;
	// repeating it finds the folder already gone.
	"move_folder": {DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: closedWorld},
	// Closing an entry appends to its line and never removes text.
	"log_entries": {DestructiveHint: new(false), OpenWorldHint: closedWorld},
	// set replaces an item's text, owner and links.
	"queue": {DestructiveHint: new(true), OpenWorldHint: closedWorld},
}

// toolMeta are the _meta keys Claude Code reads on a tools/list entry
// (code.claude.com/docs/en/mcp). anthropic/alwaysLoad keeps a tool out of
// tool search, so the two every vault question starts with need no search
// step. No tool raises anthropic/maxResultSizeChars past its 50,000-character
// default: read_doc bounds its own default answer (core.BoundedBodyChars), so
// only a whole body asked for by fields=["body"] can pass it, and that one
// is better saved to a file than read into context.
var toolMeta = map[string]mcp.Meta{
	"find":     {"anthropic/alwaysLoad": true},
	"read_doc": {"anthropic/alwaysLoad": true},
}

// outputSchemas describe each core tool's structuredContent: the envelope
// every result shares, then the tool's own keys. Every key is optional, since
// a failure is {"ok": false, "error": ...} in the same object; the record
// fields come from the same declarations the field masks check against.
// warning is in the envelope because the server sets it on any tool's answer
// once its binary has been replaced.
var outputSchemas = map[string]json.RawMessage{
	"find": outSchema(jsonx.New(
		"mode", ty("string"), "filters", ty("object"),
		"fallback", ty("string"), "match_count", ty("integer"), "words", textList(), "ranking", ty("string"),
		"exact_match", jsonx.New("type", "object", "properties", jsonx.New("doc_id", ty("string"), "matched", ty("string"))),
		"recommended", ty("object"), "hits", records(core.HitFields),
		"truncated", jsonx.New("type", "object", "properties", jsonx.New(
			"budget_chars", ty("integer"), "snippets_trimmed", ty("boolean"), "hits_dropped", ty("integer"))),
	)),
	"read_doc": outSchema(fieldProps(core.DocFields).Merge(jsonx.New(
		"found", ty("boolean"), "resolved_from_alias", ty("object"), "body_released", ty("boolean"),
		"advisory", ty("string"), "unlock", ty("object"), "override_used", ty("boolean"),
		"sections", jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties", jsonx.New(
			"section", ty("string"), "heading_path", ty("string"), "body", ty("string")))),
		"truncated", ty("boolean"), "lead", ty("string"),
		// candidates are the section names a missed section is close to, or
		// the docs an ambiguous reference names.
		"section_error", ty("string"), "candidates", jsonx.New("type", "array", "items", jsonx.New("anyOf", []any{ty("string"),
			jsonx.New("type", "object", "properties", jsonx.New("doc_id", ty("string"), "title", ty("string"), "relative_path", ty("string")))})),
		"available_sections", jsonx.New("type", "array", "items", ty("object")),
		"ambiguous", ty("boolean"), "paths", textList(),
		"alias_hint", ty("string"),
	))),
	"log_entries": outSchema(jsonx.New(
		"vault", ty("string"), "doc_id", ty("string"),
		"count", ty("integer"), "entries", records(core.EntryFields),
		"candidates", jsonx.New("type", "array", "items", ty("object")),
		"relative_path", ty("string"), "action", ty("string"), "line", ty("integer"), "text", ty("string"),
		"no_op", ty("boolean"), "wrote_bytes", ty("integer"), "next_step", ty("string"),
		// results answers items: each entry closed, or why it was not.
		"results", jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties", jsonx.New(
			"ok", ty("boolean"), "line", ty("integer"), "text", ty("string"), "match", ty("string"),
			"error", ty("string"), "next_steps", textList(), "candidates", jsonx.New("type", "array", "items", ty("object"))))),
	)),
	"queue": outSchema(jsonx.New(
		"id", ty("string"), "project", ty("string"), "doc_id", ty("string"),
		"relative_path", ty("string"), "exists", ty("boolean"), "created_queue", ty("boolean"), "fallback", ty("string"),
		// item is one of items; the reference keeps the item shape out of tools/list twice.
		"item", jsonx.New("$ref", "#/properties/items/items"), "no_op", ty("boolean"),
		// agent and owner name who holds an item a claim was refused.
		"agent", ty("string"), "owner", ty("string"),
		"count", ty("integer"), "counts", jsonx.New("type", "object", "properties", jsonx.New("kind", tally(), "status", tally())),
		"items", records(core.QueueItemFields), "missing", textList(),
		"skipped_restricted", textList(), "unparsed_lines", ty("integer"),
		// A merge or a move: the old item as it closed, the items whose
		// blocked_by now name the one that carries the work, and, for one
		// that failed part way, the step that failed and what came before it.
		"merged", closedItem(), "moved", closedItem(), "dependents", textList(),
		"failed_step", ty("string"), "written", textList(),
		"results", jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties", jsonx.New(
			"ok", ty("boolean"), "id", ty("string"), "project", ty("string"), "status", ty("string"), "resolution", ty("string"),
			"no_op", ty("boolean"), "warning", ty("string"), "error", ty("string"), "next_steps", textList()))),
	)),
	"set_frontmatter": outSchema(writeProps().Merge(jsonx.New("changed_fields", textList(), "message", ty("string")))),
	// candidates are the heading paths an ambiguous heading matches,
	// subsections the ones a replaced section would drop, and count and
	// sections how often and where an ambiguous old_text occurs.
	"write_doc": outSchema(writeProps().Merge(jsonx.New(
		"mode", ty("string"), "heading", ty("string"),
		"candidates", textList(), "subsections", textList(), "count", ty("integer"), "sections", textList()))),
	"move_doc": outSchema(jsonx.New(
		"doc_id", ty("string"),
		"folder", jsonx.New("type", "object", "properties", jsonx.New("from", ty("string"), "to", ty("string"))),
	).Merge(moveProps())),
	"move_folder": outSchema(moveProps()),
}

// declaredKeys are the top-level keys each core tool's output schema declares.
var declaredKeys = func() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for name, raw := range outputSchemas {
		var s struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			panic(err)
		}
		out[name] = map[string]bool{}
		for k := range s.Properties {
			out[name][k] = true
		}
	}
	return out
}()

// undeclaredLine starts the log line naming the keys a result carries that
// its tool's output schema leaves out. The schemas stay open on the wire: a
// client validates structuredContent against them and refuses the whole
// answer over one missed key, so the server names the key on its log and the
// tests fail on that line.
const undeclaredLine = "severino-vault-mcp: result keys missing from the output schema of "

// undeclared lists the top-level keys of a tool's result that its output
// schema does not declare.
func undeclared(tool string, o *jsonx.Obj) []string {
	var keys []string
	for _, k := range o.Keys() {
		if !declaredKeys[tool][k] {
			keys = append(keys, k)
		}
	}
	return keys
}

// writeProps are what a set_frontmatter or write_doc write reports.
func writeProps() *jsonx.Obj {
	return jsonx.New("no_op", ty("boolean"), "doc_id", ty("string"), "relative_path", ty("string"),
		"wrote_bytes", ty("integer"), "next_step", ty("string"))
}

// moveProps are what move_doc and move_folder share: the move, the links it
// rewrote, the writes that failed with the calls that repair them, and the
// plan a dry run reports. A doc moved with its folder moves a project as a
// folder move does.
func moveProps() *jsonx.Obj {
	return jsonx.New("dry_run", ty("boolean"), "from", ty("string"), "to", ty("string"),
		"files", ty("integer"), "docs", ty("integer"),
		"moves", jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties", jsonx.New(
			"from", ty("string"), "to", ty("string")))),
		"links", jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties",
			jsonx.New("relative_path", ty("string"), "count", ty("integer")))),
		"archive_updates", textList(), "skipped_restricted", textList(),
		"project", jsonx.New("type", "object", "properties", jsonx.New(
			"from", ty("string"), "to", ty("string"), "related_projects", textList(), "related_projects_skipped", textList(),
			"queue", jsonx.New("type", "object", "properties", jsonx.New("doc_id", ty("string"), "relative_path", ty("string"), "title", ty("string"))),
			"queue_prefix", ty("string"))),
		"failed", textList(),
		"repairs", jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties", jsonx.New(
			"tool", jsonx.New("enum", []string{"set_frontmatter", "write_doc"}), "arguments", ty("object")))))
}

// closedItem is an item as a close, merge or move left it.
func closedItem() *jsonx.Obj {
	return jsonx.New("type", "object", "properties", jsonx.New(
		"id", ty("string"), "project", ty("string"), "status", ty("string"), "resolution", ty("string")))
}

// tally counts items by one field's value.
func tally() *jsonx.Obj { return jsonx.New("type", "object", "additionalProperties", ty("integer")) }

func ty(t any) *jsonx.Obj { return jsonx.New("type", t) }

func textList() *jsonx.Obj { return jsonx.New("type", "array", "items", ty("string")) }

func records(fs []core.Field) *jsonx.Obj {
	return jsonx.New("type", "array", "items", jsonx.New("type", "object", "properties", fieldProps(fs)))
}

func fieldProps(fs []core.Field) *jsonx.Obj {
	props := jsonx.New()
	for _, f := range fs {
		switch {
		case f.Type == "object":
			props.Set(f.Name, jsonx.New("type", "object", "properties", fieldProps(f.Inner)))
		case f.Inner != nil:
			props.Set(f.Name, records(f.Inner))
		case f.Type == "array":
			props.Set(f.Name, textList())
		default:
			props.Set(f.Name, ty(f.Type))
		}
	}
	return props
}

func outSchema(props *jsonx.Obj) json.RawMessage {
	envelope := jsonx.New("ok", ty("boolean"), "error", ty("string"), "next_steps", textList(), "warning", ty("string")).Merge(props)
	return json.RawMessage(jsonx.Compact(jsonx.New("type", "object", "properties", envelope)))
}
