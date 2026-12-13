package core

import "slices"

// Concept is one idea several tools share, named by one word in every
// tool's arguments and results, so a name learned from one tool works in
// the next. archtest.TestOneNamePerConcept holds every registered tool to
// these, and an unknown argument that is a synonym is answered with the
// concept's name.
type Concept struct {
	Name string
	// Synonyms are the words agents reach for in Name's place; no tool's
	// argument or result key is one.
	Synonyms []string
}

// Concepts are the ideas the tools share.
var Concepts = []Concept{
	// What a call does: a list, a close, a section replace.
	{"action", []string{"mode", "operation", "op", "verb", "command", "cmd"}},
	// The doc a call names, by doc_id, title or vault path.
	{"doc_id", []string{"doc", "document", "doc_ref", "docid", "note", "note_id", "id_doc"}},
	// A note's path from the vault root.
	{"relative_path", []string{"obsidian_path", "vault_path", "file_path", "filepath", "rel_path", "relpath", "note_path", "doc_path"}},
	// The most records a list returns.
	{"limit", []string{"max", "max_results", "max_hits", "max_items", "top", "top_k", "page_size"}},
	// A case-insensitive text filter over a list.
	{"contains", []string{"filter", "substring", "grep", "search"}},
	// The record fields a call returns.
	{"fields", []string{"select", "columns", "projection", "field_mask", "mask"}},
	// A preview that writes nothing.
	{"dry_run", []string{"preview", "dryrun", "simulate", "plan"}},
	// The opt-in that reads or edits a restricted note.
	{"include_restricted", []string{"allow_restricted", "restricted_ok"}},
}

// ConceptOf is the concept a synonym names, or "".
func ConceptOf(word string) string {
	for _, c := range Concepts {
		if slices.Contains(c.Synonyms, word) {
			return c.Name
		}
	}
	return ""
}
