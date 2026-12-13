package mcpserver

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/core"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/jsonx"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vaults"
)

// The prompts are commands a person runs in the client, which lists each
// as a slash command: each reads one list from the labs vault through the
// tool that owns it, so the list costs the model no tool load or call.

// projectDirEnv is where Claude Code puts the session's project root in a
// server's environment. MCP roots would say it too, but SEP-2577 deprecates
// roots as of the 2026-07-28 protocol, the one Claude Code speaks.
const projectDirEnv = "CLAUDE_PROJECT_DIR"

// showIt ends every prompt's message. Claude Code sends the message to the
// model as a hidden user turn, so the list reaches the person only through
// the reply this asks for.
const showIt = "Show me the list above exactly as it is, and nothing else: no tools, no summary, no next steps."

// lessonsNote is the title of the log note the lessons prompt reads.
const lessonsNote = "Agent Lessons"

// prompts are the server's prompts.
func (h *handlers) prompts() []*prompt {
	return []*prompt{
		{&mcp.Prompt{Name: "queue", Title: "Open queue items",
			Description: "The open and returned items of the queue of the project the session is in, each text cut as queue list cuts it.",
			Arguments: []*mcp.PromptArgument{{Name: "project",
				Description: "Another queue: its project folder, queue_prefix, a repo its index.md lists, or backlog."}}},
			h.queueList},
		{&mcp.Prompt{Name: "lessons", Title: "Open agent lessons",
			Description: "The open entries of the " + lessonsNote + " log note that name the repository the session is in, each text cut as queue list cuts it.",
			Arguments: []*mcp.PromptArgument{{Name: "repo",
				Description: "Another repository's name to look for in the entries."}}},
			h.lessonsList},
	}
}

// prompt is one prompt and the text it answers with for its arguments.
type prompt struct {
	*mcp.Prompt
	text func(args map[string]string) string
}

func (h *handlers) registerPrompts(s *mcp.Server) {
	for _, p := range h.prompts() {
		s.AddPrompt(p.Prompt, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{Description: p.Title, Messages: []*mcp.PromptMessage{
				{Role: "user", Content: &mcp.TextContent{Text: p.text(req.Params.Arguments) + "\n\n" + showIt}}}}, nil
		})
	}
}

// sessionDir is the session's project root, or "" when the client did not
// say: the one lookup the prompts and the queue tool's default share.
func sessionDir() string { return os.Getenv(projectDirEnv) }

// projectDir is the session's project root, or the reason there is none.
func projectDir(arg string) (string, string) {
	if dir := sessionDir(); dir != "" {
		return dir, ""
	}
	return "", "The client did not say which project this session is in (" + projectDirEnv + " is unset); give one as the " + arg + " argument."
}

func (h *handlers) queueList(args map[string]string) string {
	v := h.reg.Lookup(vaults.DefaultVault)
	q := core.QueueArgs{Action: "list", Project: args["project"], Limit: queueLimit}
	what := q.Project
	if what == "" {
		dir, why := projectDir("project")
		if why != "" {
			return why
		}
		q.Cwd, what = dir, core.RepoName(dir)
	}
	o := core.Queue(v, q)
	if o.Failed() {
		return "The queue of " + what + " could not be listed: " + o.Str("error")
	}
	var b strings.Builder
	items := objs(o, "items")
	fmt.Fprintf(&b, "Open queue items of %s: %d", what, o.Int("count"))
	for _, it := range items {
		b.WriteString("\n- " + it.Str("id") + " " + it.Str("kind"))
		if s := it.Str("status"); s != "open" {
			b.WriteString(", " + s)
		}
		if p := it.Str("priority"); p != "" {
			b.WriteString(", " + p)
		}
		if owner := it.Str("owner"); owner != "" {
			b.WriteString(", held by " + owner)
		}
		b.WriteString(": " + it.Str("text"))
	}
	more(&b, o.Int("count"), len(items))
	if w := o.Str("warning"); w != "" {
		b.WriteString("\n\n" + w)
	}
	return b.String()
}

func (h *handlers) lessonsList(args map[string]string) string {
	v := h.reg.Lookup(vaults.DefaultVault)
	repo := args["repo"]
	if repo == "" {
		dir, why := projectDir("repo")
		if why != "" {
			return why
		}
		repo = core.RepoName(dir)
	}
	o := core.LogEntries(v, lessonsNote, core.LogArgs{Action: "list", OpenOnly: true, Contains: repo, Limit: logLimit})
	if o.Failed() {
		return "The " + lessonsNote + " entries could not be listed: " + o.Str("error")
	}
	var b strings.Builder
	entries := objs(o, "entries")
	fmt.Fprintf(&b, "Open %s entries naming %s: %d", lessonsNote, repo, o.Int("count"))
	for _, e := range entries {
		b.WriteString("\n- " + core.Gist(e.Str("text")) + " (line " + strconv.Itoa(e.Int("line")) + ")")
	}
	more(&b, o.Int("count"), len(entries))
	return b.String()
}

// more says how many matches a capped list left out.
func more(b *strings.Builder, count, shown int) {
	if count > shown {
		fmt.Fprintf(b, "\n- … and %d more", count-shown)
	}
}

// objs is the list of objects under key.
func objs(o *jsonx.Obj, key string) []*jsonx.Obj {
	raw, _ := o.Get(key)
	list, _ := raw.([]*jsonx.Obj)
	return list
}
