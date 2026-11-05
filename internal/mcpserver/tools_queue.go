package mcpserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/queue"
)

// queueLimit is the queue list's default cap.
const queueLimit = 50

func (h *handlers) queue() coreTool {
	linkProps := jsonx.New()
	for _, k := range queue.LinkKeys {
		linkProps.Set(k, jsonx.New("type", []string{"string", "null"}))
	}
	input := object(jsonx.New(
		"action", enum(core.QueueActions, core.QueueActions[0], "list, add, set, close, merge or move."),
		"vault", h.vaultProp("Which vault."),
		"project", optStr("The queue's project folder under 01 Projects, its queue_prefix (hq for hq-12) or a repo its index.md lists, or backlog. move: the queue that takes the item (or repo or cwd)."),
		"repo", optStr("A repository directory name, resolved through index.md repos."),
		"cwd", optStr("A working directory, resolved to its repository's project."),
		"all", boolean("list: every queue."),
		"id", optStr("set, close, move: the item's id, e.g. example-3. merge: the duplicate that closes. list: one id or several, comma-separated, read whole "+
			"from any queue with every status unless status is given; missing names the ids no queue holds."),
		"body", optStr("add, set: a doc_id, of the doc holding the item's detail; it must exist (\"\" removes it on set). Never the detail itself: write that with write_doc and pass the new doc's doc_id."),
		"agent", optStr("add: the worker's agent id. list: only that agent's items. set, close: the item by agent instead of id; set with id writes the agent onto that item."),
		"origin", optStr("add: the sending session's repo or working directory. list: only items from it."),
		"include_origin", boolean("list: also delegated items anywhere whose origin is this repo."),
		"kind", optStr("add: "+strings.Join(queue.Kinds, ", ")+". list: only this kind. set: any other kind, keeping its id and links; leaving delegated empties agent and owner and sets open, as release does, and a decision becomes delegated only with claim."),
		"text", optStr("add: one line saying what the work is. set: replace it. Escaped in the note, never by you."),
		"owner", optStr("add, set: who holds the item (one word; \"\" or \"-\" for nobody). list: only that owner's items."),
		"links", jsonx.New("type", []string{"object", "null"}, "properties", linkProps, "additionalProperties", false,
			"description", "add, set, close: typed links, each one word; on set, \"\" removes one. list: only items whose links equal these, e.g. {\"branch\": \"pass/x\"}."),
		"blocked_by", strList("add, set: item ids that must close before this one is ready."),
		"repos", strList("add, set: the repos one worker's item spans."),
		"base", optStr("add, set: the branch the item's work lands on (\"\" removes it on set)."),
		"transcript", optStr("add, set: the absolute path of the worker transcript holding the item's brief and report (\"\" removes it on set)."),
		"owns", strList("add, set: the paths the item's worker owns ([] clears them on set)."),
		"priority", optStr("add, set: "+strings.Join(queue.Priorities, ", ")+" (\"\" removes it on set). list: only items with this priority (\"\" for none)."),
		"status", optStr("set: open or returned. close: closed (default) or dropped. list: comma-separated statuses or all; default open,returned."),
		"ready", boolean("list: only open next and follow-up items whose blocked_by are all closed or dropped, by priority "+
			"(no priority between medium and low) and then the order they are filed in."),
		"contains", optStr("list: only items whose id or text contains this (case-insensitive): \"163\" finds hq-163; an id (hq-1) matches only "+
			"that item and texts naming it, never hq-10. With no project, repo, cwd or all it reads the session's project's queue. Read one item with id instead."),
		"limit", integer(queueLimit, "list: most items to return; 0 for all; `count` is all that matched and `counts` those by kind and by status."),
		"claim", boolean("set: take the item for owner (and agent) only if no other owner or agent holds it and it is not done; it becomes open."),
		"release", boolean("set: hand the item back to the queue: no agent or owner, kind next (from delegated), status open. With id, agent names the holder it must have."),
		"resolution", optStr("close: one line: repo@sha (comma-separated for repos), a PR, a doc id, or why it was dropped."),
		"into", optStr("merge: the id of the item that stays and takes the duplicate's text, blocked_by, repos, missing links and higher priority."),
		"partial", boolean("close: record these repo@sha landings, closing once every repo has one."),
		"items", jsonx.New("type", []string{"array", "null"}, "items", jsonx.New("type", "object", "properties", jsonx.New(
			"id", str("The item's id."),
			"resolution", optStr("Its resolution; default the call's resolution."),
			"status", optStr("closed or dropped; default the call's status, else closed."),
		), "required", []string{"id"}, "additionalProperties", false),
			"description", "close: several items in one call instead of id, each with its own resolution and status; "+
				"each queue is rewritten once, and each item gets its own entry in results, so a refused one leaves the rest closed."),
		"fields", strList("list: item fields to return. Default: id, kind, status, owner, text, priority (and project, origin "+
			"on include_origin), with a long text cut to its first clause or about 300 characters and ending in …; "+
			"name text here, or list by id, for it whole. Also links (or links.pr), blocked_by (with blocked_by_status, each blocker's id and status), body, agent, repos, base, owns, transcript, created, resolution."),
	), nil)
	return coreTool{"queue", descQueue, input, func(p *params) (*jsonx.Obj, error) {
		v := h.vault(p)
		q := queueArgs(p)
		if p.err != nil {
			return nil, p.err
		}
		return core.Queue(v, q), nil
	}}
}

func queueArgs(p *params) core.QueueArgs {
	q := core.QueueArgs{
		Action:        p.choice("action", core.QueueActions, core.QueueActions[0]),
		Project:       p.str("project"),
		Repo:          p.str("repo"),
		Cwd:           p.str("cwd"),
		ID:            p.str("id"),
		Agent:         p.str("agent"),
		Origin:        p.str("origin"),
		Kind:          p.str("kind"),
		Status:        p.str("status"),
		Contains:      p.str("contains"),
		Here:          sessionDir(),
		Resolution:    p.str("resolution"),
		Into:          p.str("into"),
		Text:          p.opt("text"),
		Owner:         p.opt("owner"),
		Body:          p.opt("body"),
		Base:          p.opt("base"),
		All:           p.boolean("all"),
		Ready:         p.boolean("ready"),
		Claim:         p.boolean("claim"),
		Release:       p.boolean("release"),
		IncludeOrigin: p.boolean("include_origin"),
		Partial:       p.boolean("partial"),
		Limit:         p.integer("limit", queueLimit),
	}
	q.BlockedBy, q.HasBlockedBy = p.listGiven("blocked_by")
	q.Repos, q.HasRepos = p.listGiven("repos")
	q.Transcript = p.opt("transcript")
	q.Priority = p.opt("priority")
	q.Owns, q.HasOwns = p.listGiven("owns")
	q.Fields = p.list("fields")
	q.Links = queueLinks(p)
	q.Items = queueItems(p)
	return q
}

// queueItems reads items, the close of several; nil when not given.
func queueItems(p *params) []core.QueueClose {
	raw, ok := p.value("items")
	if !ok {
		return nil
	}
	arr, isArr := raw.([]any)
	if !isArr {
		p.refuse("items", "a list of objects")
		return nil
	}
	out := []core.QueueClose{}
	for i, v := range arr {
		o, isObj := v.(*jsonx.Obj)
		if !isObj {
			p.fail(argError{msg: fmt.Sprintf("items[%d]: input should be an object with id, resolution and status", i), arg: "items"})
			return nil
		}
		var c core.QueueClose
		for _, k := range o.Keys() {
			val, _ := o.Get(k)
			s, isStr := val.(string)
			if val != nil && !isStr {
				p.fail(argError{msg: fmt.Sprintf("items[%d].%s: input should be a valid string", i, k), arg: "items"})
				return nil
			}
			switch k {
			case "id":
				c.ID = s
			case "resolution":
				c.Resolution = s
			case "status":
				c.Status = s
			default:
				p.fail(argError{msg: fmt.Sprintf("items[%d]: an item takes only id, resolution and status", i), arg: "items"})
				return nil
			}
		}
		if c.ID == "" {
			p.fail(argError{msg: fmt.Sprintf("items[%d].id: field required", i), arg: "items", missing: true})
			return nil
		}
		out = append(out, c)
	}
	return out
}

// queueLinks reads links, one string (or null, for "") per link key.
func queueLinks(p *params) map[string]string {
	raw, ok := p.value("links")
	if !ok {
		return nil
	}
	o, isObj := raw.(*jsonx.Obj)
	if !isObj {
		p.fail(argError{msg: "links: input should be an object", arg: "links"})
		return nil
	}
	links := map[string]string{}
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		switch x := v.(type) {
		case nil:
			links[k] = ""
		case string:
			links[k] = x
		default:
			p.fail(argError{msg: "links." + k + ": input should be a valid string", arg: "links"})
			return nil
		}
	}
	return links
}

const descQueue = `Track work in a project's queue: one Obsidian task per item in
01 Projects/<project>/Queue.md (cross-cutting work in 07 Backlog/Queue.md).
Kinds: next, delegated (a worker holds it), decision (the user must
answer), follow-up. Status: open, returned (delegated only), closed,
dropped; a box ticked in Obsidian reads as closed. Each item carries the
date it was filed (created); a worker's item may carry base (the branch
it lands on), owns (the paths its worker owns) and transcript (the
absolute path of the worker transcript holding its brief and report),
and any item a priority (highest, high, medium, low, lowest).

Name the queue by project, repo or cwd (through the projects' index.md
repos). A write from a repo no project lists is refused with the call that
maps it (the backlog takes writes only as project=backlog); a list there
reads the backlog under a warning.
list (default): open and returned items; all=true every queue;
    ready=true the open next and follow-up items whose blockers are all
    done, highest priority first: what comes next; include_origin adds
    the workers this repo sent to other queues; id (comma-separated) reads
    those items whole from any queue, closed too: read one item by
    id, never by contains, which also finds the texts that name it.
    count and counts (by kind and status) cover every match before limit.
add: kind and text; returns the new id. An open item of the kind whose
    text is the same work (the same words but one in five, no number
    different) answers instead, as no_op; with agent, only that agent's
    own. body names its detail doc.
set: id (or agent, when it holds one item) and what changes; claim=true
    with owner takes an item no other owner or agent holds, atomically.
    With an id, agent, kind=delegated (from next or follow-up) and
    links.branch ride in the same locked edit. release=true hands an item
    back as unowned next work. A change to an item another agent holds
    goes through with a warning naming it.
close: id (or agent) and resolution; status=dropped for work not done. An
    item with repos closes once each has a repo@sha; partial=true adds some.
    items closes several in one call, each with its own result. A done
    item closed again with its status answers no_op and its resolution.
    A resolution handing the work to an open item ("folded into <id>",
    "duplicate of <id>") is refused: merge carries work there. warning
    lists the other items whose resolution names the one closed.
merge: id, the duplicate, and into, the item that stays; into gains
    "(from <id>) <text>", both items' blocked_by and repos, the duplicate's
    links where it has none and the higher priority, and keeps its owner,
    agent, kind and body. The duplicate closes "merged into <into>".
move: id and the project (or repo or cwd) whose queue takes the item; it
    is refiled there with every field under that queue's next id, and the
    old item closes "moved to <new id>".
    Both point every blocked_by naming the old id, in any queue, at the
    item that carries the work. The note that gains the work is written
    first, so a failure part way leaves a duplicate, never a lost item,
    and names failed_step; the same call again finishes it.`

// linkArgStep moves a link key given at the top level of a queue call into
// links, the form the tool takes it in. It reports whether name was one.
func linkArgStep(given *jsonx.Obj, name string, v any) bool {
	if !slices.Contains(queue.LinkKeys, name) {
		return false
	}
	links, _ := given.Get("links")
	o, ok := links.(*jsonx.Obj)
	if !ok {
		o = jsonx.New()
		given.Set("links", o)
	}
	o.Set(name, v)
	return true
}
