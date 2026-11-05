package mcpserver

import (
	"slices"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/write"
)

// setArgs and createArgs are set_frontmatter's and write_doc's frontmatter
// arguments for fields: the union of every vault's in the schema, one
// vault's in what a call to it takes.
func setArgs(fields []schema.Field) []write.Arg { return write.Args(fields, "", false) }

func createArgs(fields []schema.Field) []write.Arg {
	return write.Args(slices.DeleteFunc(slices.Clone(fields), func(f schema.Field) bool { return f.Name == "doc_id" }), "", true)
}

func (h *handlers) setFrontmatter(fields []schema.Field) coreTool {
	fargs := setArgs(fields)
	props := frontmatterProps(fargs)
	if props.Has("doc_id") {
		props.Set("doc_id", optStr(core.SetDocIDHelp))
	}
	input := object(jsonx.New(
		"relative_path", optStr(core.DocRefHelp("The doc")+" A file without frontmatter yet goes by its vault path. Omit to name the doc by doc_id."),
		"vault", h.vaultProp("Which vault."),
		write.UnsetKey, strList(write.UnsetHelp),
	).Merge(props), nil)
	return coreTool{"set_frontmatter", descSet, input, func(p *params) (*jsonx.Obj, error) {
		v := h.vault(p)
		rel := p.str("relative_path")
		c := readChanges(p, fargs)
		if p.err != nil {
			return nil, p.err
		}
		return core.SetFrontmatter(v, rel, c), nil
	}}
}

func (h *handlers) writeDoc(fields []schema.Field) coreTool {
	fargs := createArgs(fields)
	input := object(jsonx.New(
		"action", enum(core.WriteDocActions, "create", "See the tool description."),
		"body", optStr("Markdown without frontmatter: the whole doc, or the section's content. Omit for delete_section and replace_text."),
		"vault", h.vaultProp("Which vault."),
		"relative_path", optStr("Path from the vault root: required to create, or the doc to edit instead of doc_id."),
		"doc_id", optStr(core.DocRefHelp("On create, the new doc's id; otherwise the doc to edit")),
		"heading", optStr(`The section to edit: a heading_path or section slug from read_doc's outline, or a unique heading text without the #s; "" for the text before the first heading. Section actions, and replace_text to search only that section.`),
		"old_text", optStr("replace_text: the exact text to replace, copied from read_doc; it must occur exactly once in the body, or in the section heading names."),
		"new_text", optStr(`replace_text: what old_text becomes; "" removes it.`),
		"include_restricted", boolean("Edit a restricted doc."),
	).Merge(frontmatterProps(fargs)), nil)
	return coreTool{"write_doc", descWriteDoc, input, func(p *params) (*jsonx.Obj, error) {
		v, w := writeDocArgs(h, p, fargs)
		if p.err != nil {
			return nil, p.err
		}
		return core.WriteDoc(v, w), nil
	}}
}

// writeDocArgs reads write_doc's arguments. A create's missing body is one
// of the problems its refusal lists, so only the section actions refuse it here.
func writeDocArgs(h *handlers, p *params, fargs []write.Arg) (*core.Vault, core.WriteDocArgs) {
	v := h.vault(p)
	action := p.choice("action", core.WriteDocActions, "create")
	body := p.str("body")
	if action != "create" && action != "delete_section" && action != "replace_text" {
		body = p.required("body")
	}
	return v, core.WriteDocArgs{
		Action:            action,
		Body:              body,
		NoBody:            action == "create" && !p.given("body"),
		RelativePath:      p.str("relative_path"),
		DocID:             p.str("doc_id"),
		Heading:           p.opt("heading"),
		OldText:           p.str("old_text"),
		NewText:           p.opt("new_text"),
		New:               readChanges(p, fargs),
		IncludeRestricted: p.boolean("include_restricted"),
	}
}

// createRefusal is the refusal a write_doc create of args, a call with its
// unknown arguments renamed or left out, would get; nil for another action, a
// call whose arguments are refused, or a create that would go through.
func (h *handlers) createRefusal(args *jsonx.Obj) *jsonx.Obj {
	p := &params{o: args}
	v, w := writeDocArgs(h, p, createArgs(h.fields()))
	if p.err != nil || w.Action != "create" {
		return nil
	}
	return core.CreateRefusal(v, w)
}

// frontmatterProps are the input properties of frontmatter arguments.
func frontmatterProps(fargs []write.Arg) *jsonx.Obj {
	o := jsonx.New()
	for _, a := range fargs {
		switch {
		case a.Op == write.OpTouch:
			o.Set(a.Key, boolean(a.Help()))
		case a.Op != write.OpSet:
			o.Set(a.Key, strList(a.Help()))
		case a.Field.Kind == schema.KindInteger:
			o.Set(a.Key, jsonx.New("type", []string{"integer", "null"}, "description", a.Help()))
		case a.Field.Kind == schema.KindBoolean:
			o.Set(a.Key, jsonx.New("type", []string{"boolean", "null"}, "description", a.Help()))
		default:
			o.Set(a.Key, optStr(a.Help()))
		}
	}
	return o
}

// readChanges reads the frontmatter arguments a call gives.
func readChanges(p *params, fargs []write.Arg) write.Changes {
	var c write.Changes
	for _, fa := range fargs {
		if !p.given(fa.Key) {
			continue
		}
		var value any
		switch {
		case fa.Op == write.OpTouch, fa.Field.Kind == schema.KindBoolean:
			value = p.boolean(fa.Key)
		case fa.Op != write.OpSet:
			value = p.list(fa.Key)
		case fa.Field.Kind == schema.KindInteger:
			value = p.integer(fa.Key, 0)
		default:
			value = p.str(fa.Key)
		}
		if p.err != nil {
			return c
		}
		c.Apply(fa, value)
	}
	if unset := p.list(write.UnsetKey); len(unset) > 0 {
		c = c.Unsetting(unset...)
	}
	return c
}

const descSet = `Create or update a doc's frontmatter, validated against the vault's schema.

Name a registered doc by doc_id alone (its doc_id, title or vault path) or by
relative_path. A file without frontmatter goes by relative_path, and a doc_id
given with it is the new block's id. The new block needs doc_id, title,
doc_type and system; environment, status and sensitivity default to other,
active, internal. doc_id starts with one of the vault's doc_id prefixes; a
refused create names those and every other problem at once. With frontmatter, omitted fields stay and doc_id never
changes once set. A list field is replaced whole, or edited with add_<field>
and remove_<field>. unset removes fields from the block by name, with any
list items, even a leftover key the profile no longer declares; a field the
doc requires is refused. Every field the vault's profile declares is an argument.`

const descWriteDoc = `Create a registered doc, or edit a section or a passage of its body, validated against the vault's schema.

create (default): write relative_path with body and a new frontmatter block
    (doc_id, title, doc_type and system required; environment, status and
    sensitivity default to other, active, internal). doc_id starts with
    one of the vault's doc_id prefixes. Refuses an existing file and a body
    that carries its own frontmatter; adds ` + "`# <title>`" + ` when the body
    has no H1. A refused create names every problem at once, with the
    prefixes and the one this vault's docs of the doc_type use.
replace_section: replace the section heading names (doc_id or
    relative_path names the doc). A heading, by its text, heading_path or
    section slug, names its whole block: everything up to the next heading
    of its level or higher, subsections included, which is what read_doc
    returns for it; a part slug (-part-N) names just that part. The heading
    line stays. Refuses a body that drops a subsection heading the block
    has; keep them in the body or target the subsection. "" is the text
    before the first heading.
append_section: add body at the end of that whole block.
delete_section: remove that whole block, heading line and subsections
    included; takes no body. Refuses "", a part slug, and a section that is
    the doc's last heading.
replace_text: replace old_text with new_text ("" removes it) where it
    occurs exactly once in the body, or in the section heading names when
    given; zero or several matches is an error with the count. Use it to
    change a sentence or a bullet. Include the line break in old_text to
    remove a whole line. Frontmatter is never searched; set_frontmatter
    changes it.
Section actions and replace_text keep the frontmatter as it is except last_reviewed, which
becomes today. Restricted docs need include_restricted and Touch ID.`
