package search

import (
	"cmp"
	"maps"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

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

// tally is what a ranking keeps of a scored stretch of a doc, one part or a
// hard-wrapped heading's parts together: its count of each query term in
// each field, and each field's length. A ranking counts only the query's
// terms, so its memory follows the parts that hold them, never the vault's
// vocabulary or its size.
type tally struct {
	sec *sections.Section
	tf  []int // by field, then by query term
	len [nFields]int
}

// unit is one section of a doc, or every part of a heading too long for one
// section, which the index hard-wraps into parts: the parts that hold a
// query term and, for more than one part, whole, every part together.
type unit struct {
	parts []tally
	whole *tally
}

// corpus is the collection statistics of the parts one worker counted.
type corpus struct {
	parts int
	len   [nFields]int
	df    []int
}

// ranking counts one query's terms over docs.
type ranking struct {
	q     []string // the query's terms, sorted
	whole bool
}

// add counts text's terms into field f of t. A run is matched against the
// query's terms in place, which keeps a ranking from building a string for
// each word it reads.
func (r *ranking) add(t *tally, f int, text string) {
	tf := t.tf[f*len(r.q):][:len(r.q)]
	for run := range runs(text) {
		t.len[f]++
		for i, q := range r.q {
			if len(q) == len(run) && equalLower(run, q) {
				tf[i]++
				break
			}
		}
	}
}

// equalLower reports whether run, lowercased, is the lowercase term t of the
// same length.
func equalLower(run, t string) bool {
	for i := range len(t) {
		if lower(run[i]) != t[i] {
			return false
		}
	}
	return true
}

// scratch is a worker's tallies, reused across the docs it counts.
type scratch struct{ head, part, whole tally }

func (r *ranking) scratch() *scratch {
	n := nFields * len(r.q)
	return &scratch{tally{tf: make([]int, n)}, tally{tf: make([]int, n)}, tally{tf: make([]int, n)}}
}

func (t *tally) clone() tally { return tally{t.sec, slices.Clone(t.tf), t.len} }

// units counts d's parts into c and returns the units of d that hold a
// query term. A restricted body feeds nothing, so such a doc is one part of
// title and metadata. With whole, the parts of a hard-wrapped heading make
// one unit, except in a work queue note, whose parts are lists of items that
// each answer a query on their own.
func (r *ranking) units(d *vault.Doc, c *corpus, s *scratch) []unit {
	nq := len(r.q)
	head, p, w := &s.head, &s.part, &s.whole
	// Every part shares the doc's title and metadata, counted once.
	clear(head.tf)
	head.len = [nFields]int{}
	r.add(head, fTitle, d.Title)
	for _, t := range d.Tags {
		r.add(head, fMeta, t)
	}
	r.add(head, fMeta, d.System)
	r.add(head, fMeta, d.DocID)
	secs := d.Sections
	if !Searchable(d) || len(secs) == 0 {
		secs = []sections.Section{{}}
	}
	var out []unit
	var u unit
	n := 0
	flush := func() {
		if n > 1 {
			whole := w.clone()
			u.whole = &whole
		}
		if len(u.parts) > 0 {
			out = append(out, u)
		}
		u, n = unit{}, 0
	}
	for i := range secs {
		copy(p.tf, head.tf)
		clear(p.tf[fHeading*nq:])
		p.len = head.len
		p.sec = nil
		if Searchable(d) && len(d.Sections) > 0 {
			sec := &secs[i]
			p.sec = sec
			r.add(p, fHeading, sec.HeadingPath)
			body := sec.Body
			if sec.Heading != "" && sec.Part <= 1 {
				// The body opens with its heading line, which the heading field
				// holds; a hard-wrapped heading's later parts do not repeat it.
				_, body, _ = strings.Cut(body, "\n")
			}
			r.add(p, fBody, body)
		} else if Searchable(d) {
			r.add(p, fBody, d.Body)
		}
		c.parts++
		hit := false
		for f := range nFields {
			c.len[f] += p.len[f]
		}
		for j := range nq {
			for f := range nFields {
				if p.tf[f*nq+j] > 0 {
					c.df[j]++
					hit = true
					break
				}
			}
		}
		if r.whole && i > 0 && p.sec != nil && p.sec.Part > 1 && d.DocType != schema.QueueDocType {
			// The unit's title, metadata and heading are its first part's.
			for j := range nq {
				w.tf[fBody*nq+j] += p.tf[fBody*nq+j]
			}
			w.len[fBody] += p.len[fBody]
		} else {
			flush()
			copy(w.tf, p.tf)
			w.len, w.sec = p.len, p.sec
		}
		n++
		if hit {
			u.parts = append(u.parts, p.clone())
		}
	}
	flush()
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
	if len(q) == 0 || len(docs) == 0 {
		return nil
	}
	r := &ranking{slices.Sorted(maps.Keys(q)), whole}
	nq := len(r.q)
	// The docs are counted in parallel, each worker taking the next doc not
	// yet counted; the statistics are integer sums, the same in any order.
	found := make([][]unit, len(docs))
	corpora := make([]corpus, min(runtime.GOMAXPROCS(0), len(docs)))
	var next atomic.Int64
	var wg sync.WaitGroup
	for k := range corpora {
		c := &corpora[k]
		c.df = make([]int, nq)
		wg.Go(func() {
			s := r.scratch()
			for i := int(next.Add(1) - 1); i < len(docs); i = int(next.Add(1) - 1) {
				found[i] = r.units(docs[i], c, s)
			}
		})
	}
	wg.Wait()
	var all corpus
	all.df = make([]int, nq)
	for _, c := range corpora {
		all.parts += c.parts
		for f := range nFields {
			all.len[f] += c.len[f]
		}
		for i := range nq {
			all.df[i] += c.df[i]
		}
	}
	n := float64(all.parts)
	var avg [nFields]float64
	for f := range avg {
		avg[f] = float64(all.len[f]) / n
	}
	idf := make([]float64, nq)
	for i, df := range all.df {
		idf[i] = math.Log(1 + (n-float64(df)+0.5)/(float64(df)+0.5))
	}
	score := func(t *tally) float64 {
		s := 0.0
		for i := range nq {
			w := 0.0
			for f := range nFields {
				c := t.tf[f*nq+i]
				if c == 0 {
					continue
				}
				norm := 1.0
				if avg[f] > 0 {
					norm = 1 - b + b*float64(t.len[f])/avg[f]
				}
				w += weight[f] * float64(c) / norm
			}
			if w > 0 {
				s += idf[i] * w / (k1 + w)
			}
		}
		return s
	}
	var hits []Hit
	for k, units := range found {
		at := -1 // this doc's hit
		for _, u := range units {
			var sec *sections.Section
			top := 0.0
			for i := range u.parts {
				if s := score(&u.parts[i]); s > top {
					sec, top = u.parts[i].sec, s
				}
			}
			s := top
			if u.whole != nil {
				s = score(u.whole)
			}
			if s <= 0 {
				continue
			}
			if at >= 0 {
				if s > hits[at].Score {
					hits[at].Score, hits[at].Section = s, sec
				}
				continue
			}
			at = len(hits)
			hits = append(hits, Hit{docs[k], sec, s})
		}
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
