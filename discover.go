package main

import (
	"slices"
	"strings"
	"unicode"
)

type hop struct {
	From, To node
	Line     int
	Evidence string
}
type match struct {
	Definition         node
	Score              int
	Incoming, Outgoing [][]hop `json:",omitempty"`
	Source             string  `json:",omitempty"`
}

func words(s string) string {
	var b strings.Builder
	lower := false
	for _, c := range s {
		if !unicode.IsLetter(c) && !unicode.IsNumber(c) {
			b.WriteByte(' ')
			lower = false
			continue
		}
		if lower && unicode.IsUpper(c) {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(c))
		lower = unicode.IsLower(c)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
func score(n node, path, query string, tokens []string) int {
	name := n.Name
	qualified := name
	if n.Owner != "" {
		qualified = n.Owner + "." + name
	}
	switch {
	case name == query || qualified == query:
		return 100
	case strings.EqualFold(name, query) || strings.EqualFold(qualified, query):
		return 95
	}
	if len(tokens) == 0 {
		return 0
	}
	simple := words(name)
	phrase := strings.Join(tokens, " ")
	if simple == phrase || words(qualified) == phrase {
		return 90
	}
	if strings.HasPrefix(simple, phrase) {
		return 82
	}
	if strings.Contains(simple, phrase) {
		return 72
	}
	context := words(n.Owner + " " + path)
	value := 0
	for _, t := range tokens {
		if strings.Contains(simple, t) {
			value += 5
		} else if strings.Contains(context, t) {
			value += 2
		} else {
			return 0
		}
	}
	return 30 + value*6/len(tokens)
}

func partialTokens(r request, query string) []string {
	if r.Action == "search" && len(strings.Fields(query)) > 1 {
		return taskTokens(query)
	}
	return nil
}
func rank(n node, path, query string, tokens, partial []string) int {
	v := score(n, path, query, tokens)
	// Partial task matches stay below all-term results.
	if v == 0 && len(partial) > 0 {
		return min(29, contextScore(n, path, partial))
	}
	return v
}

// Keep the best matches, then walk incoming and outgoing edges separately.
// Each direction gets a bounded breadth-first traversal with cycle detection.
func (g *graph) discover(r request) {
	query := strings.ReplaceAll(strings.TrimSpace(r.Symbol), "::", ".")
	tokens := strings.Fields(words(query))
	partial := partialTokens(r, query)
	if r.Action == "context" {
		tokens = taskTokens(query)
	}
	limit := r.Limit
	if limit < 1 {
		limit = 10
		if r.Action == "explore" || r.Action == "context" {
			limit = 3
		}
	}
	limit = min(50, limit)
	type hit struct{ id, score int }
	var hits []hit
	for i, n := range g.Nodes {
		if n.Name == "<module>" {
			continue
		}
		v := rank(n, g.paths[n.File], query, tokens, partial)
		if r.Action == "context" && len(tokens) > 0 {
			v = max(v, contextScore(n, g.paths[n.File], tokens))
		}
		if v > 0 {
			hits = append(hits, hit{i, v})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.score != b.score {
			return b.score - a.score
		}
		x, y := g.Nodes[a.id], g.Nodes[b.id]
		if d := strings.Compare(g.paths[x.File], g.paths[y.File]); d != 0 {
			return d
		}
		return x.Line - y.Line
	})
	g.Total = len(hits)
	hits = hits[min(len(hits), r.Offset):]
	if len(hits) > limit {
		g.NextOffset = r.Offset + limit
	}
	var incoming, outgoing [][]int
	if r.Action == "explore" || r.Action == "context" {
		incoming = make([][]int, len(g.Nodes))
		outgoing = make([][]int, len(g.Nodes))
		for i, e := range g.Edges {
			incoming[e[1]] = append(incoming[e[1]], i)
			outgoing[e[0]] = append(outgoing[e[0]], i)
		}
	}
	for _, h := range hits[:min(limit, len(hits))] {
		m := match{Definition: g.Nodes[h.id], Score: h.score}
		if r.Action == "explore" || r.Action == "context" {
			depth := r.Depth
			if depth < 1 {
				depth = 2
			}
			m.Incoming = g.routes(h.id, incoming, 0, min(depth, 4))
			m.Outgoing = g.routes(h.id, outgoing, 1, min(depth, 4))
		}
		g.Matches = append(g.Matches, m)
	}
	g.Nodes = nil
	g.Edges = nil
	g.Hints = nil
}
func (g *graph) routes(start int, index [][]int, direction, depth int) [][]hop {
	type step struct {
		id   int
		path []hop
	}
	queue := []step{{id: start}}
	seen := map[int]bool{start: true}
	var result [][]hop
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if len(cur.path) >= depth {
			continue
		}
		for _, i := range index[cur.id] {
			e := g.Edges[i]
			next := e[direction]
			if seen[next] {
				continue
			}
			if len(result) == 8 {
				g.Clipped = true
				return result
			}
			seen[next] = true
			why := g.Hints[i]
			if why == "" {
				why = "by name"
			}
			edge := hop{g.Nodes[e[0]], g.Nodes[e[1]], e[2], why}
			var chain []hop
			if direction == 0 {
				chain = append([]hop{edge}, cur.path...)
			} else {
				chain = append(slices.Clone(cur.path), edge)
			}
			queue = append(queue, step{next, chain})
			result = append(result, chain)
		}
	}
	return result
}
