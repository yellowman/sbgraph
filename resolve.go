package main

import (
	"path/filepath"
	"strings"
)

// Traverse incoming edges only to the requested depth. IDs mark first discovery.
type request struct {
	selected       bool
	Limit, Offset  int
	Program        string
	pageBytes      int
	manifests      []string
	profileFlags   []string
	Action, Symbol string
	Top            string
	Primitive      string
	Defines        map[string]bool
	Values         map[string]string
	Depth          int
	IncludePaths   []string
}

func (g *graph) project(r request) {
	if r.Action == "context" || r.Action == "search" || r.Action == "explore" {
		g.discover(r)
		return
	}
	if r.Action == "" || r.Action == "outline" {
		return
	}
	ids := make([]int, len(g.Nodes))
	for i, n := range g.Nodes {
		if key(n.lang, n.Name) == key(n.lang, r.Symbol) || n.lang == python && n.Name == "__init__" && n.Owner == r.Symbol {
			ids[i] = 1
		}
	}
	depth := 1
	if r.Action == "impact" {
		depth = r.Depth
		if depth < 1 {
			depth = 5
		}
		depth = min(depth, 12)
	}
	for level := 1; level <= depth; level++ {
		for _, e := range g.Edges {
			if r.Action == "callees" && ids[e[0]] == 1 && ids[e[1]] == 0 {
				ids[e[1]] = 2
			}
			if r.Action != "callees" && ids[e[1]] == level && ids[e[0]] == 0 {
				ids[e[0]] = level + 1
			}
		}
	}
	keep := g.Edges[:0]
	hints := map[int]string{}
	for i, e := range g.Edges {
		if (r.Action == "callees" && ids[e[0]] == 1) || (r.Action != "callees" && ids[e[1]] == 1) || (r.Action == "impact" && ids[e[1]] > 0 && ids[e[1]] <= depth) {
			if !g.take(r, len(keep), 0) {
				continue
			}
			if ids[e[0]] == 0 {
				ids[e[0]] = 3
			}
			why := g.Hints[i]
			if r.Action == "impact" && ids[e[1]] > 1 {
				if why == "" {
					why = "call"
				}
				why = "transitive " + why
			}
			if why != "" {
				hints[len(keep)] = why
			}
			keep = append(keep, e)
		}
	}
	nodes := g.Nodes[:0]
	for i, n := range g.Nodes {
		if ids[i] != 0 || (len(nodes) < 30 && strings.Contains(n.Name, r.Symbol)) {
			ids[i] = len(nodes)
			nodes = append(nodes, n)
		}
	}
	for i, e := range keep {
		keep[i][0] = ids[e[0]]
		keep[i][1] = ids[e[1]]
	}
	g.Nodes, g.Edges, g.Hints = nodes, keep, hints
}

type ref struct {
	signature          string
	owner, module, why string
	arity              int
}

func (g *graph) annotated(from, line int, name string, h ref) {
	if name == "" || g.namesOnly || len(g.calls) > g.callLimit() {
		return
	}
	g.addCall(from, line, name)
	g.calls[len(g.calls)-1].setHint(h)
}

func module(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path))
}

func (g *graph) matchesModule(from, to int, mod string) bool {
	if relativeModule(mod) {
		return g.relativeTarget(from, to, mod)
	}
	candidate := g.modules[to]
	if strings.HasSuffix(candidate, "/__init__") && strings.HasPrefix(filepath.Ext(g.paths[to]), ".py") {
		pkg := strings.TrimSuffix(candidate, "/__init__")
		if pkg == mod || strings.HasSuffix(pkg, "/"+mod) {
			return true
		}
	}
	return g.modules[to] == mod || strings.HasSuffix(g.modules[to], "/"+mod) ||
		filepath.Join(filepath.Dir(g.paths[from]), mod) == g.modules[to]
}

func (g *graph) link(r request) error {
	uses := r.Action == "callers" || r.Action == "callees" || r.Action == "impact"
	if uses {
		if err := g.constants(); err != nil {
			return err
		}
	}
	if r.Action == "impact" {
		if err := g.impactSites(); err != nil {
			return err
		}
	}
	pkg, interfaces, concrete := g.methodSets()
	// Follow an unambiguous base across files, preferring local declarations.
	parents := map[string]string{}
	for i, u := range g.units {
		if ext := filepath.Ext(g.paths[i]); ext != ".py" && ext != ".pyi" && ext != ".pyw" {
			continue
		}
		for child, base := range u.Parents {
			if old, seen := parents[child]; seen && old != base {
				parents[child] = ""
			} else {
				parents[child] = base
			}
		}
	}
	constructors := map[string][]int{}
	byName := make(map[string][]int, len(g.Nodes))
	for id, n := range g.Nodes {
		if n.lang == python && n.Name == "__init__" {
			constructors[n.Owner] = append(constructors[n.Owner], id)
		}
		k := key(n.lang, n.Name)
		byName[k] = append(byName[k], id)
	}
	budget := g.edgeLimit() * 8
	for _, c := range g.calls {
		from := g.Nodes[c.from]
		info := c.hint()
		// Passing a callable is useful evidence for incoming lookups.
		// Never turn it into an invocation in the default call graph.
		value := info.why == "value reference"
		argument := info.why == "argument reference"
		if value && !uses || argument && !uses && r.Action != "affected" && r.Action != "dependencies" && r.Action != "cycles" {
			continue
		}
		ids := byName[key(from.lang, c.name)]
		// A class in an unrelated module must never rewrite a function call.
		// Keep the original spelling for callers and restrict __init__ to
		// the same module or the one named by an explicit import.
		if from.lang == python && info.owner == "" && info.why != "member" && !value && !argument && info.why != "import" && info.why != "reference" {
			candidates := constructors[c.name]
			budget -= len(candidates)
			if budget < 0 {
				return exceeded("link_comparisons", g.edgeLimit()*8-budget, g.edgeLimit()*8).at(g.paths[from.File], c.line)
			}
			for _, id := range candidates {
				file := g.Nodes[id].File
				if info.module == "" && file == from.File || info.module != "" && g.matchesModule(from.File, file, info.module) {
					ids = candidates
					info.owner, info.why = c.name, "constructor"
					break
				}
			}
		}
		if r.Action == "callers" && !(info.why == "constructor" && r.Symbol == "__init__") && key(from.lang, c.name) != key(from.lang, r.Symbol) {
			continue
		}
		if r.Action == "callees" && !(from.lang == python && from.Name == "__init__" && from.Owner == r.Symbol) && key(from.lang, from.Name) != key(from.lang, r.Symbol) {
			continue
		}

		budget -= len(ids)
		if budget < 0 {
			return exceeded("link_comparisons", g.edgeLimit()*8-budget, g.edgeLimit()*8).at(g.paths[from.File], c.line)
		}
		var required map[string]string
		if from.lang == golang && info.owner != "" {
			required = interfaces[ownerKey{pkg[from.File], info.owner}]
		}
		best, count := -1, 0
		scopeRank := func(n node) int {
			if from.lang == native {
				if mask, known := g.programs.common(from.File, n.File); known && mask == 0 {
					return -1
				}
			}
			if n.lang == native && from.File != n.File && info.why != "pointer" && strings.HasSuffix(g.paths[n.File], ".h") && len(g.units[from.File].visible) > 0 && !g.units[from.File].visible[n.File] {
				return -1
			}
			if n.lang != from.lang || (n.local && n.File != from.File && info.why != "pointer") {
				return -1
			}
			if from.lang == verilogLang && strings.HasPrefix(info.why, "instance") != (n.Kind == "module_declaration") {
				return -1
			}
			if n.Kind == "constant" && !value && !argument && info.why != "import" && info.why != "reference" {
				return -1
			}
			if (value || argument && r.Action == "callees") && n.Kind != "constant" && n.Kind != "class" {
				return -1
			}
			if (value || argument || info.why == "jsx recovered" || info.why == "reference" || info.why == "jsx" || n.Kind == "class") && (n.Owner != "" || info.module == "" && n.File != from.File) {
				return -1
			}
			if info.why == "import" && n.Owner != "" {
				return -1
			}
			if info.why == "constructor" && info.module == "" && n.File != from.File {
				return -1
			}
			// An untyped Python receiver may denote an instance method,
			// but shadowing an import must not link a free function.
			if from.lang == python && info.why == "member" && n.Owner == "" {
				return -1
			}
			if from.lang == javascript && info.why == "" && n.Kind == "method" {
				return -1
			}
			if from.lang == javascript && info.why == "member" {
				// A property lookup cannot dispatch to a free function by name.
				if n.Kind != "method" {
					return -1
				}
				return 10
			}
			if from.lang != native && info.arity > 0 && n.arity > 0 && info.arity != n.arity {
				return -1
			}
			if required != nil {
				if n.Owner == "" || required[c.name] == "" || !implements(required, concrete[ownerKey{pkg[n.File], n.Owner}]) {
					return -1
				}
				return 6
			}
			bonus := 0
			if info.signature != "" && info.signature == n.Signature {
				bonus = 1
			}
			if info.owner != "" && info.owner != n.Owner {
				if n.Owner == "" {
					return -1
				}
				parent := info.owner
				for dist := 1; dist <= 32; dist++ {
					next := g.units[from.File].Parents[parent]
					if next == "" && from.lang == python {
						next = parents[parent]
					}
					parent = next
					if parent == "" {
						break
					}
					if parent == n.Owner {
						return 80 - dist*2 + bonus
					}
				}
				return -1
			}
			// A from-import can name a class instead of a module.
			// Accept its methods only with an exact owner and module.
			if from.lang == python && info.why == "alias" && info.module != "" && n.Owner != "" {
				dir, owner := filepath.Split(info.module)
				if dir != "" && owner == n.Owner && g.matchesModule(from.File, n.File, strings.TrimSuffix(dir, "/")) {
					return 45
				}
				return -1
			}
			if info.module != "" && !g.matchesModule(from.File, n.File, info.module) {
				return -1
			}
			if info.owner != "" && info.owner == n.Owner {
				return 82 + bonus
			}
			if info.module != "" && filepath.Join(filepath.Dir(g.paths[from.File]), info.module) == g.modules[n.File] {
				return 50 + bonus
			}
			if n.local && n.File == from.File {
				return 40 + bonus
			}
			if g.units[from.File].visible[n.File] && n.File != from.File && from.lang == native {
				return 30 + bonus
			}
			if from.Owner != "" && from.Owner == n.Owner && info.why != "member" {
				return 30 + bonus
			}
			if from.File == n.File && n.Owner == "" {
				return 20 + bonus
			}
			return 10 + bonus
		}
		// A separate C++ declaration can supply defaults. Prefer an
		// arity-compatible overload within a scope without throwing away
		// a sole definition whose declaration we may not have seen.
		rank := func(n node) int {
			score := scopeRank(n)
			if score < 0 || from.lang != native {
				return score
			}
			score *= 2
			if info.arity > 0 && n.arity > 0 && info.arity != n.arity {
				score--
			}
			return score
		}
		for _, id := range ids {
			score := rank(g.Nodes[id])
			if score > best {
				best = score
				count = 0
			}
			if score == best {
				count++
			}
		}
		if best < 0 {
			continue
		}
		// Unknown receiver and several plausible classes: leave it unresolved.
		if info.why == "member" && info.owner == "" && count > 1 {
			g.unresolvedSite(c, "ambiguous receiver")
			continue
		}
		for _, id := range ids {
			if rank(g.Nodes[id]) != best {
				continue
			}
			if len(g.Edges) >= g.edgeLimit() {
				return exceeded("edges", len(g.Edges)+1, g.edgeLimit()).at(g.paths[from.File], c.line)
			}
			why := info.why
			if g.Nodes[id].Kind == "class" && why != "reference" && !value && !argument && why != "import" {
				why = "constructor"
			}
			if required != nil {
				why = "interface"
			} else if info.signature != "" && info.signature == g.Nodes[id].Signature && count == 1 {
				why = "signature"
			} else if count > 1 {
				why = "ambiguous"
			} else if why == "" && from.File != g.Nodes[id].File && g.units[from.File].visible[g.Nodes[id].File] {
				why = "include"
			}
			if why == "" && info.arity > 0 && g.Nodes[id].arity == info.arity {
				why = "arity"
			}
			if why == "" && from.File == g.Nodes[id].File && g.Nodes[id].local {
				why = "local"
			}
			if why == "" && from.lang == native && strings.HasSuffix(g.paths[g.Nodes[id].File], ".h") && from.File != g.Nodes[id].File {
				why = "header"
			}
			if why == "" && from.lang == native && (from.File != g.Nodes[id].File || r.Program != "") {
				why = g.programs.evidence(from.File, g.Nodes[id].File)
			}
			if why == "member" {
				why = "uncertain"
			}
			if why != "" {
				if g.Hints == nil {
					g.Hints = map[int]string{}
				}
				g.Hints[len(g.Edges)] = why
			}
			g.Edges = append(g.Edges, [3]int{c.from, id, c.line})
		}
	}
	return nil
}

// A field can be initialized to several functions in separate translation
// units. Keep every observed binding, and report these edges as inferred.
type callbackTarget struct {
	Name   string
	Module string `json:",omitempty"`
	// The importer may differ from the file invoking the callback.
	// Recompute its index during merge, including on cache hits.
	origin int
}

func (g *graph) bind(field, target string) { g.bindTarget(field, callbackTarget{Name: target}) }

const maxCallbackTargets = 64

func (g *graph) bindTarget(field string, target callbackTarget) {
	if field == "" || target.Name == "" || g.namesOnly {
		return
	}
	if g.pointers == nil {
		g.pointers = map[string][]callbackTarget{}
	}
	list := g.pointers[field]
	// Retain one extra distinct target as an overflow marker across cache merges.
	// Ordinary argument lists are only relevant if a callback uses this slot.
	if len(list) > maxCallbackTargets {
		return
	}
	if len(list) == 0 && len(g.pointers) >= g.callLimit() {
		g.Unresolved++
		return
	}
	for _, name := range list {
		if name == target {
			return
		}
	}
	g.pointers[field] = append(list, target)
}

func (g *graph) expandBindings() error {
	for _, c := range g.calls {
		hint := c.hint()
		if hint.why != "field" && hint.why != "parameter" {
			continue
		}
		targets := g.pointers[c.name]
		if hint.owner != "" && len(g.pointers[hint.owner+c.name]) > 0 {
			targets = g.pointers[hint.owner+c.name]
		}
		if len(targets) == 0 {
			g.missingBindings++
			g.unresolvedSite(c, "unbound callback")
			continue
		}
		if len(targets) > maxCallbackTargets {
			g.unresolvedSite(c, "callback target limit")
			targets = targets[:maxCallbackTargets]
		}
		for _, target := range targets {
			if len(g.calls) >= g.callLimit() {
				return exceeded("expanded_calls", len(g.calls)+1, g.callLimit()).at(g.paths[g.Nodes[c.from].File], c.line)
			}
			mod := target.Module
			if relativeModule(mod) {
				path := filepath.Join(filepath.Dir(g.paths[target.origin]), mod)
				rel, err := filepath.Rel(filepath.Dir(g.paths[g.Nodes[c.from].File]), path)
				if err != nil {
					g.unresolvedSite(c, "callback module unavailable")
					continue
				}
				mod = "./" + rel
			}
			g.annotated(c.from, c.line, target.Name, ref{why: "pointer", module: mod})
		}
	}
	return nil
}
