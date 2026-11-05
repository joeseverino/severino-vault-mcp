package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/pystr"
)

// The tools register through the SDK's raw Server.AddTool, which hands the
// arguments over unparsed and leaves checking them against the schema to the
// handler. So an argument the schema refuses fails here, in the house shape
// every other failure takes: {ok: false, error, next_steps}. The published
// schema stays as strict as the check.

// argFailure is a refused call's result. It stays a tool error, so a client
// doesn't hold it to the tool's output schema, and carries the failure as
// structured content too. refusal, when set, is the tool's own refusal of a
// call with its unknown arguments renamed or left out: an unknown argument's
// refusal names that one's problems and fixes too, so one retry fixes both.
func argFailure(tool *mcp.Tool, raw json.RawMessage, err error, refusal func(*jsonx.Obj) *jsonx.Obj) *mcp.CallToolResult {
	o := jsonx.Fail(err.Error())
	ae, ok := errors.AsType[argError](err)
	if !ok {
		return result(o)
	}
	if len(ae.unknown) > 0 && refusal != nil {
		fixed := givenArgs(raw)
		notes := fixUnknown(tool, fixed, ae)
		if r := refusal(fixed); r != nil && r.Failed() {
			steps, _ := r.Get("next_steps")
			list, _ := steps.([]string)
			list = slices.Clone(list)
			if len(list) > 0 {
				list[0] += "; " + notes
			}
			return result(jsonx.Fail(err.Error()+"; "+r.Str("error")).Set("next_steps", list))
		}
	}
	if steps := argSteps(tool, raw, ae); len(steps) > 0 {
		o.Set("next_steps", steps)
	}
	return result(o)
}

// givenArgs is a copy of the arguments a call gives, empty when they are no
// JSON object.
func givenArgs(raw json.RawMessage) *jsonx.Obj {
	if v, err := jsonx.Decode(raw); err == nil {
		if o, ok := v.(*jsonx.Obj); ok {
			return o.Clone()
		}
	}
	return jsonx.New()
}

// prop is the part of an argument's schema a step needs.
type prop struct {
	Type        any    `json:"type"`
	Enum        []any  `json:"enum"`
	Const       any    `json:"const"`
	Description string `json:"description"`
}

func (p prop) takes(t string) bool {
	switch x := p.Type.(type) {
	case string:
		return x == t
	case []any:
		return slices.Contains(x, any(t))
	}
	return false
}

// inputSchema is the part of a tool's input schema the argument checks read.
type inputSchema struct {
	Properties           map[string]prop  `json:"properties"`
	Required             []string         `json:"required"`
	AdditionalProperties *json.RawMessage `json:"additionalProperties"`
}

// readSchema is the one reader of a tool's input schema, which the SDK holds
// as raw JSON or as a value; an unreadable schema reads as empty.
func readSchema(schema any) inputSchema {
	raw, isRaw := schema.(json.RawMessage)
	if !isRaw {
		raw, _ = json.Marshal(schema)
	}
	var s inputSchema
	_ = json.Unmarshal(raw, &s)
	return s
}

// argSteps is the call to make instead: the same call with the argument at
// fault renamed, replaced or left out.
func argSteps(tool *mcp.Tool, raw json.RawMessage, e argError) []string {
	in := readSchema(tool.InputSchema)
	props, required := in.Properties, in.Required
	given := givenArgs(raw)
	render := func(o *jsonx.Obj) string {
		kv := make([]any, 0, 2*o.Len())
		for _, k := range o.Keys() {
			v, _ := o.Get(k)
			kv = append(kv, k, v)
		}
		return core.Call(tool.Name, kv...)
	}
	switch {
	case len(e.unknown) > 0:
		notes := fixUnknown(tool, given, e)
		return []string{render(given) + ": " + notes}
	case e.arg == "":
		return []string{tool.Name + "(...) with the arguments as one JSON object"}
	case e.arg == "items":
		return []string{tool.Name + "(items=[...]) with each change's fields inside its own item, fixed as the error says"}
	case e.missing:
		given.Set(e.arg, "...")
		step := render(given) + " with " + e.arg + " set"
		if d := props[e.arg].Description; d != "" {
			step += ": " + strings.ToLower(d[:1]) + d[1:]
		}
		return []string{step}
	}
	bad, _ := given.Get(e.arg)
	given.Delete(e.arg)
	// find's filters are arguments of their own, not ways to match.
	if tool.Name == "find" && e.arg == "by" {
		s, _ := bad.(string)
		if slices.Contains(findFilters, s) {
			q := given.Str("query")
			if q == "" {
				q = "..."
			}
			given.Set(s, q)
			return []string{render(given) + " to keep docs whose " + s + " matches; by is how query matches, " +
				strconv.Quote(core.FindModes[0]) + " or " + strconv.Quote(core.FindModes[1])}
		}
		return []string{render(given) + " with by one of " + jsonx.Compact(props[e.arg].Enum) + " (how query matches), or without it for the default",
			render(given.Set("system", "...")) + " to keep docs by a field instead: system=, project= or doc_type=, each its own argument"}
	}
	step := render(given) + " with " + e.arg + " " + want(props[e.arg], e.msg)
	if !slices.Contains(required, e.arg) {
		step += ", or without it for the default"
	}
	return []string{step}
}

// fixUnknown renames each unknown argument e names in given to the one it
// meant, or leaves it out, and says what it did.
func fixUnknown(tool *mcp.Tool, given *jsonx.Obj, e argError) string {
	props := readSchema(tool.InputSchema).Properties
	valid := e.valid
	if valid == nil {
		valid = slices.Sorted(maps.Keys(props))
	}
	var renamed, dropped []string
	for _, u := range e.unknown {
		v := given.Pop(u)
		if tool.Name == "queue" && linkArgStep(given, u, v) {
			renamed = append(renamed, strconv.Quote(u)+" goes inside links")
			continue
		}
		if u == "by" && slices.Contains(valid, "doc_id") {
			renamed = append(renamed, `"by" is not needed: doc_id takes a doc_id, title or vault path as it is`)
			continue
		}
		if to := meantArg(u, valid, given.Has); to != "" {
			if s, isStr := v.(string); isStr && props[to].takes("array") && !props[to].takes("string") {
				v = []any{s}
			}
			given.Set(to, v)
			renamed = append(renamed, strconv.Quote(u)+" is "+strconv.Quote(to))
			continue
		}
		dropped = append(dropped, u)
	}
	var notes []string
	if len(renamed) > 0 {
		notes = append(notes, strings.Join(renamed, ", "))
	}
	if len(dropped) > 0 {
		notes = append(notes, fmt.Sprintf("without %s", pystr.Quoted(dropped)))
	}
	return strings.Join(notes, "; ")
}

// findFilters are find's arguments that narrow by a doc field, which agents
// pass as a by value.
var findFilters = []string{"system", "project"}

// want says what an argument takes.
func want(p prop, msg string) string {
	switch {
	case len(p.Enum) > 0:
		return "one of " + jsonx.Compact(p.Enum)
	case p.Const != nil:
		return "set to " + jsonx.Compact(p.Const)
	}
	if _, should, ok := strings.Cut(msg, "input should be "); ok {
		return "as " + should
	}
	return "fixed as the error says"
}

// meantArg is the argument of valid, not yet taken by the call, that an
// unknown name most plausibly meant: its singular or plural, the concept a
// synonym names, a name agents reach for in its place, or the one name
// within two edits of it.
func meantArg(u string, valid []string, taken func(string) bool) string {
	free := func(v string) bool { return v != u && slices.Contains(valid, v) && !taken(v) }
	for _, v := range []string{u + "s", strings.TrimSuffix(u, "s")} {
		if free(v) {
			return v
		}
	}
	if c := core.ConceptOf(u); free(c) {
		return c
	}
	for _, v := range argSynonyms[u] {
		if free(v) {
			return v
		}
	}
	if to := closestArg(u, valid); to != "" && !taken(to) {
		return to
	}
	return ""
}

// argSynonyms are names agents pass for a declared argument that share no
// spelling with it, so no edit distance finds them, and that name another
// concept elsewhere (Concepts holds the ones that never do): each lists the
// arguments it may mean, in order, and the first the tool takes and the call
// leaves free is the one. A slug names a doc until doc_id is given, then a
// section.
var argSynonyms = map[string][]string{
	"content": {"body"},
	"text":    {"body", "query"},
	"slug":    {"doc_id", "sections", "heading"},
	"path":    {"relative_path", "doc_id"},
	"heading": {"sections"},
}

// closestArg is the one declared name within two edits of an unknown one.
func closestArg(u string, valid []string) string {
	if len(u) < 4 {
		return ""
	}
	best, bestDist, ties := "", 3, 0
	for _, v := range valid {
		switch d := pystr.EditDistance(u, v); {
		case d < bestDist:
			best, bestDist, ties = v, d, 1
		case d == bestDist:
			ties++
		}
	}
	if ties != 1 {
		return ""
	}
	return best
}
