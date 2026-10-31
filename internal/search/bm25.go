package search

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/joeseverino/severino-vault-mcp/v3/internal/schema"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/sections"
	"github.com/joeseverino/severino-vault-mcp/v3/internal/vault"
)

// The BM25 parameters: k1 at the top of the usual 1.2 to 2.0 range, the
// textbook b with a milder bLines for LineWeight, and the field weights (the boost a term gets in that field)
// with the title over metadata and heading, each over the body. They sit on
// the plateau of a grid over k1, b and the weights scored by internal/evals;
// change them only with those numbers.
const (
	k1     = 2.0
	b      = 0.75
	bLines = 0.3
)

var weight = [nFields]float64{fTitle: 5, fMeta: 2, fHeading: 2, fBody: 1}

const (
	fTitle = iota
	fMeta
	fHeading
	fBody
	nFields
)

// LineWeight is BM25's term frequency weight for a text search's count of
// matching lines in a body length bytes long, against an average body of avg
// bytes: it saturates in lines and falls as the body grows past the average.
// Its length normalization is milder than a term's: ripgrep caps the count,
// and the weight need only pull a body many times the average, such as a long
// log, below the shorter docs a token is about.
func LineWeight(lines, length int, avg float64) float64 {
	norm := 1.0
	if avg > 0 {
		norm = 1 - bLines + bLines*float64(length)/avg
	}
	c := float64(lines)
	return c / (k1*norm + c)
}

// Hit is a doc ranked by its best section: Section is the unit that scored
// (nil for a doc without sections or with a restricted body, whose one unit
// is its title and metadata alone).
type Hit struct {
	Doc     *vault.Doc
	Section *sections.Section
	Score   float64
}

// unit is one section of a doc, or every part of a heading too long for one
// section, which the index hard-wraps into parts.
type unit struct {
	doc   *vault.Doc
	parts []*part
}

// part is one indexed section and its terms by field.
type part struct {
	sec *sections.Section
	tf  [nFields]map[string]int
	len [nFields]int
}

func (p *part) add(f int, text string) {
	if p.tf[f] == nil {
		p.tf[f] = map[string]int{}
	}
	for t := range terms(text) {
		p.tf[f][t]++
		p.len[f]++
	}
}

// units splits docs into section units. A restricted body feeds nothing, so
// such a doc is one unit of title and metadata. With whole, the parts of a
// hard-wrapped heading make one unit, except in a work queue note, whose
// parts are lists of items that each answer a query on their own.
func units(docs []*vault.Doc, whole bool) []*unit {
	var out []*unit
	for _, d := range docs {
		meta := strings.Join(d.Tags, " ") + " " + d.System + " " + d.DocID
		base := func(sec *sections.Section) *part {
			p := &part{sec: sec}
			p.add(fTitle, d.Title)
			p.add(fMeta, meta)
			return p
		}
		if !Searchable(d) || len(d.Sections) == 0 {
			p := base(nil)
			if Searchable(d) {
				p.add(fBody, d.Body)
			}
			out = append(out, &unit{d, []*part{p}})
			continue
		}
		for i := range d.Sections {
			sec := &d.Sections[i]
			p := base(sec)
			p.add(fHeading, sec.HeadingPath)
			body := sec.Body
			if sec.Heading != "" && sec.Part <= 1 {
				// The body opens with its heading line, which the heading field
				// holds; a hard-wrapped heading's later parts do not repeat it.
				_, body, _ = strings.Cut(body, "\n")
			}
			p.add(fBody, body)
			if last := len(out) - 1; whole && sec.Part > 1 && d.DocType != schema.QueueDocType && last >= 0 && out[last].doc == d {
				out[last].parts = append(out[last].parts, p)
				continue
			}
			out = append(out, &unit{d, []*part{p}})
		}
	}
	return out
}

// Rank scores every section unit of docs for query and returns each doc
// with a positive score once, at its best section, best first: score, then
// most recently reviewed, then title, descending.
func Rank(docs []*vault.Doc, query string, limit int) []Hit {
	return rank(docs, QueryTokens(query), limit, false)
}

// RankTerms ranks docs for a text search, over terms already chosen, since
// there every word counts ("not" is part of the query). It differs from Rank
// in one way: a heading hard-wrapped into parts scores as the one section
// its author wrote, its parts' terms and lengths summed, so BM25's length
// normalization weighs a long log of short entries as the one long text it
// is, never as hundreds of short sections that each get a chance to look
// dense to a query that lists many common words. The hit points at the part
// that scores best alone, and the collection statistics (document frequency,
// average length) count every part, as Rank's do.
func RankTerms(docs []*vault.Doc, q Set, limit int) []Hit {
	return rank(docs, q, limit, true)
}

func rank(docs []*vault.Doc, q Set, limit int, whole bool) []Hit {
	if len(q) == 0 {
		return nil
	}
	us := units(docs, whole)
	if len(us) == 0 {
		return nil
	}
	var avg [nFields]float64
	df := map[string]int{}
	n := 0.0
	for _, u := range us {
		for _, p := range u.parts {
			n++
			for f := range nFields {
				avg[f] += float64(p.len[f])
			}
			for t := range q {
				for f := range nFields {
					if p.tf[f][t] > 0 {
						df[t]++
						break
					}
				}
			}
		}
	}
	for f := range avg {
		avg[f] /= n
	}
	idf := map[string]float64{}
	for t := range q {
		idf[t] = math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5))
	}
	score := func(tf func(f int, t string) int, length func(f int) int) float64 {
		s := 0.0
		for t := range q {
			w := 0.0
			for f := range nFields {
				c := tf(f, t)
				if c == 0 {
					continue
				}
				norm := 1.0
				if avg[f] > 0 {
					norm = 1 - b + b*float64(length(f))/avg[f]
				}
				w += weight[f] * float64(c) / norm
			}
			if w > 0 {
				s += idf[t] * w / (k1 + w)
			}
		}
		return s
	}
	best := map[*vault.Doc]int{}
	var hits []Hit
	for _, u := range us {
		at, top := u.parts[0], 0.0
		for _, p := range u.parts {
			if s := score(func(f int, t string) int { return p.tf[f][t] }, func(f int) int { return p.len[f] }); s > top {
				at, top = p, s
			}
		}
		s := top
		if len(u.parts) > 1 {
			first := u.parts[0]
			s = score(func(f int, t string) int {
				if f != fBody {
					return first.tf[f][t]
				}
				c := 0
				for _, p := range u.parts {
					c += p.tf[f][t]
				}
				return c
			}, func(f int) int {
				if f != fBody {
					return first.len[f]
				}
				l := 0
				for _, p := range u.parts {
					l += p.len[f]
				}
				return l
			})
		}
		if s <= 0 {
			continue
		}
		if i, ok := best[u.doc]; ok {
			if s > hits[i].Score {
				hits[i].Score, hits[i].Section = s, at.sec
			}
			continue
		}
		best[u.doc] = len(hits)
		hits = append(hits, Hit{u.doc, at.sec, s})
	}
	slices.SortStableFunc(hits, func(x, y Hit) int {
		if c := cmp.Compare(y.Score, x.Score); c != 0 {
			return c
		}
		if c := strings.Compare(y.Doc.LastReviewed, x.Doc.LastReviewed); c != 0 {
			return c
		}
		return strings.Compare(y.Doc.Title, x.Doc.Title)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}
