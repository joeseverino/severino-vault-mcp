// Package queue is the work queue's line grammar: one item per line in a
// project's Queue.md, an Obsidian task whose body is a wikilink, whose kind
// and owner are tags and whose other fields are Dataview inline fields, so
// Obsidian, the Tasks plugin and Dataview read it natively.
// Parse(Format(it)) == it. The grammar is documented in
// docs/ai-tool-contract.md; the store and the tool that write it live in
// internal/core.
//
//   - [<status char>] <text> ([[<body note>|notes]]) #queue/<kind> #owner/<owner>  [agent:: …] …  [id:: …]  [dependsOn:: …]  [created:: …]  [priority:: …]
//
// The Tasks plugin hides only the fields it owns, so everything a reader
// needs to see reads as text: the body as a short link, kind and owner as
// tags, which a Tasks query filters (tags include #queue/decision) and hides
// (hide tags). The tags follow the text because Tasks keeps tags there when
// it rewrites a line, and moves any it finds among its fields to that spot.
// Tasks reads its fields from the end of the line and stops at the first one
// it does not know, so id and dependsOn come after the queue's own fields, in
// the order Tasks writes them, then the created date and the priority, and
// the done and cancelled dates Tasks or Dataview append when a box is ticked
// follow them.
package queue

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kinds are an item's kinds; Statuses its statuses; Priorities its
// priorities, highest first, the Tasks plugin's levels.
var (
	Kinds      = []string{"next", "delegated", "decision", "follow-up"}
	Statuses   = []string{"open", "returned", "closed", "dropped"}
	Priorities = []string{"highest", "high", "medium", "low", "lowest"}
)

// priorityEmoji are the Tasks emoji signifiers of Priorities, in that order.
// A line may carry one in place of the priority field; it reads as the field.
var priorityEmoji = []rune{'🔺', '⏫', '🔼', '🔽', '⏬'}

// Rank orders a priority for sorting, lowest rank first: an item with none
// sits between medium and low, as the Tasks plugin sorts it.
func Rank(priority string) int {
	if i := slices.Index(Priorities, priority); i >= 0 {
		if i > slices.Index(Priorities, "medium") {
			return i + 1
		}
		return i
	}
	return slices.Index(Priorities, "low")
}

// marks are the checkbox characters of the statuses, as the Tasks plugin
// types them: TODO, IN_PROGRESS, DONE and CANCELLED.
var marks = map[string]rune{"open": ' ', "returned": '/', "closed": 'x', "dropped": '-'}

// Done reports whether status ends an item: it sits under ## Closed, may carry
// a resolution, and no longer blocks another (as Tasks treats DONE and
// CANCELLED).
func Done(status string) bool { return status == "closed" || status == "dropped" }

// LinkKeys are the typed links a hook can match an item by. Format writes the
// body link and the kind and owner tags after the text, then agent, origin,
// repos, the links, base, transcript and resolution in this order, then id,
// dependsOn, created and priority.
var LinkKeys = []string{"pr", "branch", "commit", "slug"}

// Unowned is the owner argument meaning nobody; the line omits owner.
const Unowned = "-"

// TokenRule says what a one-word value (owner, agent, link, body) may
// hold.
const TokenRule = "one word without spaces, brackets, parentheses or a backslash"

// OwnerRule says what an owner may hold: it is written as the tag
// #owner/<owner>, which any other character would end.
const OwnerRule = "one word of letters, digits, _ or -"

// PathRule says what a transcript may hold: a path inside the field's
// brackets.
const PathRule = "a path without a comma, brackets, a backslash or a line break"

// BodyLinkRule says what a body link may name: an Obsidian link target.
const BodyLinkRule = "a note name without [ ] | # ^ or a line break"

// Field keys of the line; idKey and dependsOnKey are the Tasks plugin's.
const (
	idKey        = "id"
	dependsOnKey = "dependsOn"
	createdKey   = "created"
	priorityKey  = "priority"
	// createdEmoji starts the Tasks emoji form of the created date, which a
	// person may type; it reads as the created field.
	createdEmoji = "➕"
	sep          = "  " // Tasks' own separator before an inline field
	// bodyLabel is the text the body link shows.
	bodyLabel = "notes"
)

// tagKeys are the tag namespaces the queue owns, each with the field it
// carries: #queue/<kind> and #owner/<owner>. A tag in the text in either
// namespace is escaped, so it never reads as the item's kind or owner nor
// matches a query for them.
var tagKeys = map[string]string{"queue": "kind", "owner": "owner"}

// tasksKeys are the Tasks plugin's own Dataview-format fields besides id,
// dependsOn, created and priority. An extra field with one of these keys (or
// an emoji date) goes after id, where Tasks reads it; any other extra goes
// before id, so it never stops Tasks' parse short of the id.
var tasksKeys = []string{"start", "scheduled", "due", "completion", "cancelled", "repeat", "onCompletion"}

// Item is one queue line. Owner "" is unowned; Links holds only the keys
// given. Created is the date the item was filed (YYYY-MM-DD) and Priority
// one of Priorities, or "" for none. Base is the
// branch its work lands on and Transcript
// the absolute path of the worker transcript holding its brief and report.
// Origin is the repository the session that filed the item ran in;
// Repos are the repositories one item's work spans. Resolution is set on a
// done item, and on an open one with Repos as the repo@sha landings so far.
// Extra holds the fields the queue does not own (a done date Tasks appended,
// say), each as written. Body is the doc_id of the note holding the detail
// and BodyLink that note as the line links it (its file name); the line
// carries the link when BodyLink is set and a body field otherwise, and the
// store resolves one from the other.
type Item struct {
	ID, Kind, Status, Owner, Text string
	Links                         map[string]string
	BlockedBy                     []string
	Body, BodyLink                string
	Agent, Origin                 string
	Repos                         []string
	Base                          string
	Transcript                    string
	Created                       string
	Priority                      string
	Resolution                    string
	Extra                         []string
}

// IDPattern is an item id, prefix-n, unanchored: the prefix is group 1 and n
// group 2.
const IDPattern = `([a-z0-9]+(?:-[a-z0-9]+)*)-([0-9]+)`

var (
	idRe     = regexp.MustCompile(`^` + IDPattern + `$`)
	prefixRe = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	tokenRe  = regexp.MustCompile(`^[^\s\[\]()\\]+$`)
	keyRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	ownerRe  = regexp.MustCompile(`^[\p{L}\p{N}_-]+$`)
	linkRe   = regexp.MustCompile(`^[^\[\]|#^\r\n]+$`)
	pathRe   = regexp.MustCompile(`^[^,\[\]\\\r\n]+$`)
	dateRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	// bodyLinkTail is the body link after its opening parenthesis, as Escape
	// sees it.
	bodyLinkTail = regexp.MustCompile(`^\[\[[^\[\]|#^\r\n]+\|` + bodyLabel + `\]\]\)$`)
)

// The fields at the end of a line are read by scanning back from its end:
// Go's regexp has no end anchor it can start from, so a pattern ending in $
// tries every position of a long line, once for each field it ends in.

// spaceBytes are the bytes of RE2's \s, which the line grammar's
// separators are.
const spaceBytes = "\t\n\f\r "

func isSpace(c byte) bool { return strings.IndexByte(spaceBytes, c) >= 0 }

// startsToken reports whether s[i] starts the line or follows whitespace.
func startsToken(s string, i int) bool { return i == 0 || isSpace(s[i-1]) }

// isDate reports whether s is YYYY-MM-DD in ASCII digits.
func isDate(s string) bool {
	if len(s) != len("2006-01-02") {
		return false
	}
	for i := range len(s) {
		if i == 4 || i == 7 {
			if s[i] != '-' {
				return false
			}
		} else if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// tailEmojiDate is a Tasks emoji-format date that ends s (done, cancelled,
// due, scheduled, start or created: the emoji, a space and the date), after
// whitespace or at its start, or "".
func tailEmojiDate(s string) string {
	const n = len(" 2006-01-02")
	if len(s) <= n || s[len(s)-n] != ' ' || !isDate(s[len(s)-n+1:]) {
		return ""
	}
	r, size := utf8.DecodeLastRuneInString(s[:len(s)-n])
	start := len(s) - n - size
	if !strings.ContainsRune(dateEmoji, r) || !startsToken(s, start) {
		return ""
	}
	return s[start:]
}

// tailPriority is a Tasks priority emoji that ends s, with the optional
// variation selector Tasks also reads, after whitespace or at its start, and
// the emoji; "" when there is none.
func tailPriority(s string) (string, rune) {
	head := strings.TrimSuffix(s, "\uFE0F")
	r, size := utf8.DecodeLastRuneInString(head)
	start := len(head) - size
	if !slices.Contains(priorityEmoji, r) || !startsToken(s, start) {
		return "", 0
	}
	return s[start:], r
}

// tailTag is the tag in one of the queue's namespaces that ends s, after
// whitespace or at its start (#<namespace>/<rest>, the namespace in any
// case), its namespace in lower case and its rest; "" when there is none.
func tailTag(s string) (raw, ns, rest string) {
	raw = s[strings.LastIndexAny(s, spaceBytes)+1:]
	const n = len("#queue/")
	if len(raw) < n || raw[0] != '#' || raw[n-1] != '/' {
		return "", "", ""
	}
	for key := range tagKeys {
		if strings.EqualFold(raw[1:n-1], key) {
			return raw, key, raw[n:]
		}
	}
	return "", "", ""
}

// tailBodyLink is the body link that ends s, "([[<note>|notes]])" after
// whitespace or at its start, and its note; "" when there is none.
func tailBodyLink(s string) (raw, note string) {
	head, ok := strings.CutSuffix(s, "|"+bodyLabel+"]])")
	if !ok {
		return "", ""
	}
	i := strings.LastIndexAny(head, "[]|#^\r\n") + 1
	start := i - len("([[")
	if i == len(head) || start < 0 || head[start:i] != "([[" || !startsToken(s, start) {
		return "", ""
	}
	return s[start:], head[i:]
}

// ItemShaped reports whether line has an item's shape, a task checkbox at the
// start of the line ("- [<char>] ..."), whether or not it parses.
func ItemShaped(line string) bool {
	rest, ok := strings.CutPrefix(strings.TrimRight(line, " \t\r"), "- [")
	if !ok {
		return false
	}
	r, size := utf8.DecodeRuneInString(rest)
	if size == 0 || r == ']' {
		return false
	}
	rest = rest[size:]
	return rest == "]" || strings.HasPrefix(rest, "] ")
}

// RawIDPattern is an id written as a field, whatever surrounds it:
// [id:: x], (id:: x), or the Tasks emoji form 🆔 x; the id is group 1.
const RawIDPattern = `(?:[\[(]\s*id\s*::\s*|🆔\s*)([a-z0-9]+(?:-[a-z0-9]+)*-[0-9]+)`

// rawIDAt is RawIDPattern anchored where a match may start.
var rawIDAt = regexp.MustCompile(`^` + RawIDPattern)

// IDsIn are the ids text writes as an id field, in order, read from the
// text alone so a line no grammar parses still counts. They are the matches
// of RawIDPattern; a match starts only at [, ( or the emoji's first byte, so
// only those bytes are tried, which an unanchored search of a whole queue
// note would try at every byte.
func IDsIn(text string) []string {
	var out []string
	for s := 0; s < len(text); s++ {
		if c := text[s]; c != '[' && c != '(' && c != "🆔"[0] {
			continue
		}
		if m := rawIDAt.FindStringSubmatchIndex(text[s:]); m != nil {
			out = append(out, text[s+m[2]:s+m[3]])
			s += m[1] - 1
		}
	}
	return out
}

// Top is the largest n among the ids prefix-n that text writes as an id
// field, or 0.
func Top(text, prefix string) int {
	top := 0
	for _, id := range IDsIn(text) {
		if pre, n, ok := SplitID(id); ok && pre == prefix && n > top {
			top = n
		}
	}
	return top
}

// SplitID returns an id's prefix and number.
func SplitID(id string) (prefix string, n int, ok bool) {
	m := idRe.FindStringSubmatch(id)
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return "", 0, false
	}
	return m[1], n, true
}

// ValidPrefix reports whether p can start an id.
func ValidPrefix(p string) bool { return prefixRe.MatchString(p) }

// ValidToken reports whether s can stand as a one-word field value.
func ValidToken(s string) bool { return tokenRe.MatchString(s) }

// ValidOwner reports whether s can stand as an owner.
func ValidOwner(s string) bool { return ownerRe.MatchString(s) && s != Unowned }

// ValidBodyLink reports whether s can stand as a body link's target.
func ValidBodyLink(s string) bool { return linkRe.MatchString(s) && strings.TrimSpace(s) == s }

// ValidPath reports whether s can stand as a transcript path.
func ValidPath(s string) bool { return pathRe.MatchString(s) && strings.TrimSpace(s) == s }

// ValidRepo reports whether s can stand in a comma list of repositories.
func ValidRepo(s string) bool { return ValidToken(s) && !strings.ContainsAny(s, ",@") }

// Landing is one repo@sha entry of a multi-repo item's resolution.
type Landing struct{ Repo, Commit string }

// Landings reads s as comma-separated repo@sha entries; ok is false when any
// entry is something else.
func Landings(s string) (out []Landing, ok bool) {
	for _, e := range SplitList(s) {
		repo, commit, found := strings.Cut(e, "@")
		if !found || !ValidRepo(repo) || !ValidRepo(commit) {
			return nil, false
		}
		out = append(out, Landing{repo, commit})
	}
	return out, true
}

// SplitList reads a comma list, trimming each entry.
func SplitList(s string) []string {
	var out []string
	for e := range strings.SplitSeq(s, ",") {
		out = append(out, strings.TrimSpace(e))
	}
	return out
}

// escape puts a backslash before each rune in special: Markdown's own escape,
// so Obsidian shows the text as typed.
func escape(s, special string) string {
	var sb strings.Builder
	for _, r := range s {
		if r == '\\' || strings.ContainsRune(special, r) {
			sb.WriteByte('\\')
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// valueSpecial is escaped inside a [key:: value] field: only a ] ends it, so
// parentheses and [ stay as typed.
const valueSpecial = "]"

// dateEmoji are the Tasks emoji that start a date.
const dateEmoji = "✅❌📅⏳🛫➕"

var emojiDateTail = regexp.MustCompile(`^ *\d{4}-\d{2}-\d{2}`)

// Escape makes text safe as the task's description, escaping only what a
// parser would read as something other than text: a backslash; a [ or ( that
// opens a Dataview field (a "::" follows it before its own closing bracket);
// the "::" of a leading unbracketed "key:: value"; a Tasks date emoji
// followed by a date; a Tasks priority emoji that ends the text; the # of a tag in the queue's own namespaces (#queue,
// #owner and their children, in any case); and the ( of a trailing
// "([[note|notes]])" that would read as the body link. Ordinary brackets,
// parentheses, links and other tags stay as typed.
func Escape(text string) string {
	leading := strings.Index(text, "::")
	if leading <= 0 || strings.ContainsAny(text[:leading], "[]()") {
		leading = -1
	}
	var sb strings.Builder
	prev := ' '
	for i, r := range text {
		rest := text[i+utf8.RuneLen(r):]
		switch {
		case r == '\\',
			r == '[' && opensField(rest, ']'),
			r == '(' && opensField(rest, ')'),
			i == leading,
			strings.ContainsRune(dateEmoji, r) && emojiDateTail.MatchString(rest),
			slices.Contains(priorityEmoji, r) && unicode.IsSpace(prev) && (rest == "" || rest == "\uFE0F"),
			r == '#' && unicode.IsSpace(prev) && reservedTag(rest),
			r == '(' && unicode.IsSpace(prev) && bodyLinkTail.MatchString(rest):
			sb.WriteByte('\\')
		}
		sb.WriteRune(r)
		prev = r
	}
	return sb.String()
}

// reservedTag reports whether the tag rest begins (after its #) is in one of
// the queue's namespaces: the namespace word, then the tag's end or a /.
func reservedTag(rest string) bool {
	for ns := range tagKeys {
		if len(rest) < len(ns) || !strings.EqualFold(rest[:len(ns)], ns) {
			continue
		}
		next, size := utf8.DecodeRuneInString(rest[len(ns):])
		if size == 0 || !unicode.IsLetter(next) && !unicode.IsDigit(next) && next != '_' && next != '-' {
			return true
		}
	}
	return false
}

// opensField reports whether a "::" comes in rest before the closing bracket.
func opensField(rest string, closing byte) bool {
	before, _, found := strings.Cut(rest, "::")
	return found && strings.IndexByte(before, closing) < 0
}

// Unescape reverses Escape and the escaping of a resolution, whichever
// characters carry a backslash.
func Unescape(s string) string {
	var sb strings.Builder
	escaped := false
	for _, r := range s {
		if !escaped && r == '\\' {
			escaped = true
			continue
		}
		escaped = false
		sb.WriteRune(r)
	}
	if escaped {
		sb.WriteByte('\\')
	}
	return sb.String()
}

// Validate reports the first way it breaks the grammar or the lifecycle.
func (it Item) Validate() error {
	if _, _, ok := SplitID(it.ID); !ok {
		return fmt.Errorf("id %q is not <prefix>-<number>", it.ID)
	}
	if !slices.Contains(Kinds, it.Kind) {
		return fmt.Errorf("kind %q is not one of %s", it.Kind, strings.Join(Kinds, ", "))
	}
	if !slices.Contains(Statuses, it.Status) {
		return fmt.Errorf("status %q is not one of %s", it.Status, strings.Join(Statuses, ", "))
	}
	if it.Status == "returned" && it.Kind != "delegated" {
		return fmt.Errorf("only a delegated item is returned; %s is %s", it.ID, it.Kind)
	}
	if it.Owner != "" && !ValidOwner(it.Owner) {
		return fmt.Errorf("owner %q must be %s", it.Owner, OwnerRule)
	}
	if it.BodyLink != "" && !ValidBodyLink(it.BodyLink) {
		return fmt.Errorf("body link %q must be %s", it.BodyLink, BodyLinkRule)
	}
	if err := OneLine("text", it.Text); err != nil {
		return err
	}
	if it.Resolution != "" {
		if !Done(it.Status) && len(it.Repos) == 0 {
			return fmt.Errorf("only a closed or dropped item, or one with repos, carries a resolution; %s is %s", it.ID, it.Status)
		}
		if err := OneLine("resolution", it.Resolution); err != nil {
			return err
		}
	}
	for k, v := range it.Links {
		if !slices.Contains(LinkKeys, k) {
			return fmt.Errorf("link %q is not one of %s", k, strings.Join(LinkKeys, ", "))
		}
		if !ValidToken(v) {
			return fmt.Errorf("link %s %q must be %s", k, v, TokenRule)
		}
	}
	for _, b := range it.BlockedBy {
		if _, _, ok := SplitID(b); !ok {
			return fmt.Errorf("blocked_by %q is not an item id", b)
		}
	}
	for _, f := range [][2]string{{"body", it.Body}, {"agent", it.Agent}, {"origin", it.Origin}, {"base", it.Base}} {
		if f[1] != "" && !ValidToken(f[1]) {
			return fmt.Errorf("%s %q must be %s", f[0], f[1], TokenRule)
		}
	}
	if it.Transcript != "" && (!ValidPath(it.Transcript) || !strings.HasPrefix(it.Transcript, "/")) {
		return fmt.Errorf("transcript %q must be an absolute path, %s", it.Transcript, PathRule)
	}
	for _, r := range it.Repos {
		if !ValidRepo(r) {
			return fmt.Errorf("repos %q must each be %s, without a comma or @", r, TokenRule)
		}
	}
	if it.Created != "" && !dateRe.MatchString(it.Created) {
		return fmt.Errorf("created %q is not a YYYY-MM-DD date", it.Created)
	}
	if err := CheckPriority(it.Priority); err != nil {
		return err
	}
	for _, x := range it.Extra {
		if f, ok := lastField(x); !ok || f.raw != x || f.key != "" && (owned(f.key) || slices.Contains(retiredKeys, f.key)) || strings.HasPrefix(x, createdEmoji) {
			return fmt.Errorf("extra field %q is not one inline field the queue does not own", x)
		}
	}
	return nil
}

// CheckPriority refuses a priority that is neither "" nor one of Priorities.
func CheckPriority(p string) error {
	if p != "" && !slices.Contains(Priorities, p) {
		return fmt.Errorf("priority %q is not one of %s", p, strings.Join(Priorities, ", "))
	}
	return nil
}

// OneLine refuses an empty value, one with a line break, or one with
// surrounding space.
func OneLine(name, s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return fmt.Errorf("%s is empty", name)
	case strings.ContainsAny(s, "\r\n"):
		return fmt.Errorf("%s must be one line", name)
	case !utf8.ValidString(s):
		return fmt.Errorf("%s is not valid UTF-8", name)
	case strings.TrimSpace(s) != s:
		return fmt.Errorf("%s has surrounding space", name)
	}
	return nil
}

// retiredKeys are fields the queue once wrote and no longer models. Parse
// reads and drops them, so a line that carries one still parses and the
// item's next write leaves it out; an extra field may not use one, since
// Parse would drop it and break Parse(Format(it)) == it.
var retiredKeys = []string{"owns"}

// owned reports whether the queue owns field key.
func owned(key string) bool {
	switch key {
	case "agent", "origin", "repos", "base", "transcript", "body", "resolution", idKey, dependsOnKey, createdKey, priorityKey:
		return true
	}
	return slices.Contains(LinkKeys, key)
}

// Format renders it as its line, without a newline.
func Format(it Item) string {
	var sb strings.Builder
	field := func(k, v string) {
		if v != "" {
			sb.WriteString(sep + "[" + k + ":: " + v + "]")
		}
	}
	sb.WriteString("- [" + string(marks[it.Status]) + "] " + Escape(it.Text))
	if it.BodyLink != "" {
		sb.WriteString(" ([[" + it.BodyLink + "|" + bodyLabel + "]])")
	}
	sb.WriteString(" #queue/" + it.Kind)
	if it.Owner != "" {
		sb.WriteString(" #owner/" + it.Owner)
	}
	field("agent", it.Agent)
	field("origin", it.Origin)
	field("repos", strings.Join(it.Repos, ","))
	for _, k := range LinkKeys {
		field(k, it.Links[k])
	}
	field("base", it.Base)
	field("transcript", it.Transcript)
	if it.BodyLink == "" {
		field("body", it.Body)
	}
	field("resolution", escape(it.Resolution, valueSpecial))
	var after []string
	for _, x := range it.Extra {
		if f, _ := lastField(x); f.key == "" || slices.Contains(tasksKeys, f.key) {
			after = append(after, x)
		} else {
			sb.WriteString(sep + x)
		}
	}
	field(idKey, it.ID)
	field(dependsOnKey, strings.Join(it.BlockedBy, ","))
	field(createdKey, it.Created)
	field(priorityKey, it.Priority)
	for _, x := range after {
		sb.WriteString(sep + x)
	}
	return sb.String()
}

// Parse reads one line; ok is false for any line that is not an item.
func Parse(line string) (it Item, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimRight(line, " \t\r"), "- [")
	if !found {
		return Item{}, false
	}
	mark, size := utf8.DecodeRuneInString(rest)
	rest, found = strings.CutPrefix(rest[size:], "] ")
	if !found {
		return Item{}, false
	}
	for st, m := range marks {
		if m == mark {
			it.Status = st
		}
	}
	if it.Status == "" {
		return Item{}, false
	}
	var fields []inline
	for {
		f, ok := lastField(rest)
		if !ok {
			f, ok = lastTag(rest)
		}
		if !ok {
			break
		}
		fields = append(fields, f)
		rest = strings.TrimRight(rest[:len(rest)-len(f.raw)], " \t")
	}
	slices.Reverse(fields)
	seen := map[string]bool{}
	for _, f := range fields {
		if f.key == "" && strings.HasPrefix(f.raw, createdEmoji) {
			f.key, f.value = createdKey, strings.TrimSpace(strings.TrimPrefix(f.raw, createdEmoji))
		}
		if !f.tag && slices.Contains(retiredKeys, f.key) {
			continue
		}
		if f.key == "" || !f.tag && !owned(f.key) {
			it.Extra = append(it.Extra, f.raw)
			continue
		}
		if seen[f.key] || f.value == "" {
			return Item{}, false
		}
		seen[f.key] = true
		switch f.key {
		case "kind":
			it.Kind = f.value
		case "owner":
			it.Owner = f.value
		case "agent":
			it.Agent = f.value
		case "origin":
			it.Origin = f.value
		case "repos":
			it.Repos = SplitList(f.value)
		case "base":
			it.Base = f.value
		case "transcript":
			it.Transcript = f.value
		case createdKey:
			it.Created = f.value
		case priorityKey:
			it.Priority = f.value
		case "body":
			it.Body = f.value
		case "resolution":
			it.Resolution = Unescape(f.value)
		case idKey:
			it.ID = f.value
		case dependsOnKey:
			it.BlockedBy = SplitList(f.value)
		default:
			if it.Links == nil {
				it.Links = map[string]string{}
			}
			it.Links[f.key] = f.value
		}
	}
	if raw, note := tailBodyLink(rest); raw != "" {
		if seen["body"] {
			return Item{}, false
		}
		it.BodyLink = note
		rest = strings.TrimRight(rest[:len(rest)-len(raw)], " \t")
	}
	it.Text = Unescape(rest)
	if it.Validate() != nil {
		return Item{}, false
	}
	return it, true
}

// inline is one field at the end of a line: a Dataview inline field
// ([key:: value] or (key:: value)), a Tasks emoji date (key ""), a Tasks
// priority emoji (key priority, value its level), or a tag in
// one of the queue's namespaces (tag set, key the field it carries).
type inline struct {
	raw, key, value string
	tag             bool
}

// lastTag reads a tag in one of the queue's namespaces that ends s, as the
// field it carries: #queue/<kind> is kind and #owner/<owner> is owner.
func lastTag(s string) (inline, bool) {
	raw, ns, rest := tailTag(s)
	if raw == "" {
		return inline{}, false
	}
	return inline{raw: raw, key: tagKeys[ns], value: rest, tag: true}, true
}

// lastField reads the field that ends s, after whitespace or at its start.
func lastField(s string) (inline, bool) {
	if raw := tailEmojiDate(s); raw != "" && !escapedAt(s, len(s)-len(raw)) {
		return inline{raw: raw}, true
	}
	if raw, r := tailPriority(s); raw != "" {
		return inline{raw: raw, key: priorityKey, value: Priorities[slices.Index(priorityEmoji, r)]}, true
	}
	end := len(s) - 1
	if end < 0 || (s[end] != ']' && s[end] != ')') || escapedAt(s, end) {
		return inline{}, false
	}
	open := byte('[')
	if s[end] == ')' {
		open = '('
	}
	// Only the field's own closing bracket ends it, so its value may hold the
	// other kind, and its opening one, as typed. The field starts at the
	// leftmost opening bracket that reads as "key::" before the previous
	// field's close: any opening bracket further right is inside the value.
	var f inline
	found := false
	for i := end - 1; i >= 0; i-- {
		if escapedAt(s, i) {
			continue
		}
		if s[i] == s[end] {
			break
		}
		if s[i] != open || (i > 0 && s[i-1] != ' ' && s[i-1] != '\t') {
			continue
		}
		key, value, ok := strings.Cut(s[i+1:end], "::")
		if key = strings.TrimSpace(key); ok && keyRe.MatchString(key) {
			f, found = inline{raw: s[i:], key: key, value: strings.TrimSpace(value)}, true
		}
	}
	return f, found
}

// escapedAt reports whether an odd run of backslashes precedes s[i].
func escapedAt(s string, i int) bool {
	n := 0
	for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}
