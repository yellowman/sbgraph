package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Rows use the same file numbers as definitions. Bound both item count and
// display bytes even if a query touches every file in a large checkout.
type finding struct {
	File, Line   int
	Kind, Detail string
}

func (g *graph) report(r request, file, line int, kind, detail string) {
	if !g.take(r, len(g.Findings), 50) {
		return
	}
	if len(detail) > 1024 {
		detail = fmt.Sprintf("%.250s…", detail)
		g.Clipped = true
	}
	g.Findings = append(g.Findings, finding{file, line, kind, detail})
}

// Return components with a real cycle, and show their internal dependency
// edges. Sorted membership does not imply a path through the component.
func (g *graph) cycles(r request, out, in [][]int) {
	type frame struct{ v, next int }
	seen := make([]bool, len(out))
	var order []int
	for start := range out {
		if seen[start] {
			continue
		}
		stack := []frame{{start, 0}}
		seen[start] = true
		for len(stack) > 0 {
			last := &stack[len(stack)-1]
			v := last.v
			if last.next == len(out[v]) {
				order = append(order, v)
				stack = stack[:len(stack)-1]
				continue
			}
			w := out[v][last.next]
			last.next++
			if !seen[w] {
				seen[w] = true
				stack = append(stack, frame{w, 0})
			}
		}
	}
	group := make([]int, len(out))
	id, cycle := 0, 0
	for _, start := range slices.Backward(order) {
		if group[start] != 0 {
			continue
		}
		id++
		members := []int{start}
		group[start] = id
		for j := 0; j < len(members); j++ {
			for _, w := range in[members[j]] {
				if group[w] == 0 {
					group[w] = id
					members = append(members, w)
				}
			}
		}
		if len(members) < 2 {
			continue
		}
		cycle++
		slices.Sort(members)
		for _, v := range members {
			for _, w := range out[v] {
				if group[w] == id {
					g.report(r, v, 0, fmt.Sprintf("cycle group %d", cycle), "-> "+g.paths[w])
				}
			}
		}
	}
}

func (g *graph) fileReport(r request) error {
	out, in := make([][]int, len(g.paths)), make([][]int, len(g.paths))
	for _, d := range g.Dependencies {
		out[d[0]] = append(out[d[0]], d[1])
		in[d[1]] = append(in[d[1]], d[0])
	}
	g.Dependencies = nil
	if r.Action == "cycles" {
		g.cycles(r, out, in)
		return nil
	}
	// Only indexed labels are accepted. Never open a path supplied in a query.
	var queue []int
	depth := make([]int, len(g.paths))
	seeds := strings.Split(r.Symbol, ",")
	if len(seeds) > 64 {
		return fmt.Errorf("give at most 64 changed files")
	}
	for _, s := range seeds {
		s = strings.TrimPrefix(strings.TrimSpace(s), "./")
		match := -1
		for i, path := range g.paths {
			if path == s {
				match = i
				break
			}
			if strings.HasSuffix(path, "/"+s) {
				if match != -1 {
					match = -2
				} else {
					match = i
				}
			}
		}
		if match < 0 || g.units[match].Excluded || s == "" {
			g.report(r, -1, 0, "unmatched or ambiguous changed file", s)
			continue
		}
		if depth[match] == 0 {
			depth[match] = 1
			queue = append(queue, match)
			g.report(r, match, 0, "changed", "")
		}
	}
	hops := r.Depth
	if hops < 1 {
		hops = 5
	}
	for j := 0; j < len(queue); j++ {
		v := queue[j]
		if depth[v] > min(hops, 12) {
			continue
		}
		for _, w := range in[v] {
			if depth[w] != 0 {
				continue
			}
			depth[w] = depth[v] + 1
			queue = append(queue, w)
			g.report(r, w, 0, fmt.Sprintf("dependent hop %d", depth[v]), "via "+g.paths[v])
		}
	}
	return nil
}

func (g *graph) implementations(r request) {
	// The C reader records function bodies only. A prototype alone is not
	// evidence of an implementation.
	for _, n := range g.Nodes {
		if n.lang == native && n.Name == r.Symbol && n.End >= n.Line && (strings.HasSuffix(g.paths[n.File], ".c") || strings.HasSuffix(g.paths[n.File], ".h")) && n.stop > n.begin {
			g.report(r, n.File, n.Line, "C function definition", n.Name)
		}
	}
	pkg, interfaces, concrete := g.methodSets()
	// Match the complete known method set, including signatures. Report
	// structural matches as candidates because embedding may add constraints.
	var required []map[string]string
	for k, m := range interfaces {
		if k.owner == r.Symbol && len(m) > 0 {
			required = append(required, m)
		}
	}
	seen := map[ownerKey]bool{}
	budget := g.edgeLimit()
	for _, n := range g.Nodes {
		if n.lang != golang || n.Owner == "" {
			continue
		}
		k := ownerKey{pkg[n.File], n.Owner}
		if seen[k] {
			continue
		}
		seen[k] = true
		for _, m := range required {
			budget -= len(m)
			if budget < 0 {
				g.Clipped = true
				return
			}
			if implements(m, concrete[k]) {
				g.report(r, n.File, n.Line, "Go method set candidate", n.Owner+" implements "+r.Symbol)
				break
			}
		}
	}
	// Follow explicit base declarations within the same language. Do not
	// infer inheritance solely from identical method names.
	type relation struct {
		file int
		baseSite
	}
	children := map[string][]relation{}
	for i, u := range g.units {
		for _, b := range u.Bases {
			children[b.Parent] = append(children[b.Parent], relation{i, b})
		}
	}
	queue := slices.Clone(children[r.Symbol])
	visited := map[relation]bool{}
	expanded := map[struct {
		lang family
		name string
	}]bool{}
	for j := 0; j < len(queue); j++ {
		edge := queue[j]
		if visited[edge] {
			continue
		}
		visited[edge] = true
		g.report(r, edge.file, edge.Line, "declared base", edge.Child+" -> "+edge.Parent)
		key := struct {
			lang family
			name string
		}{edge.Lang, edge.Child}
		if expanded[key] {
			continue
		}
		expanded[key] = true
		for _, sub := range children[edge.Child] {
			if sub.Lang == edge.Lang {
				queue = append(queue, sub)
			}
		}
	}
}

type baseSite struct {
	Child, Parent string
	Line          int
	Lang          family
}

func contextScore(n node, path string, tokens []string) int {
	name := words(n.Name + " " + n.Owner)
	file := words(filepath.ToSlash(path))
	hits := 0
	for _, t := range tokens {
		if strings.Contains(name, t) {
			hits += 8
		} else if strings.Contains(file, t) {
			hits += 2
		}
	}
	return min(89, hits)
}
func taskTokens(q string) []string {
	var tokens []string
	for _, t := range strings.Fields(words(q)) {
		switch t {
		case "the", "and", "for", "with", "from", "how", "why", "what", "where", "does", "this", "that", "into", "are", "can", "should", "find", "please", "which", "when", "use", "used", "change", "fix":
			continue
		}
		if len(t) > 1 && !slices.Contains(tokens, t) {
			tokens = append(tokens, t)
		}
		if len(tokens) >= 24 {
			break
		}
	}
	return tokens
}
