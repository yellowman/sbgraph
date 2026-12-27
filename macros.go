package main

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
)

// A macro origin is a location in the input, or file -1 for a build flag.
// Preserve the original spelling even when a use resolves to an alias.
type macroRef struct {
	Name, Status string
	File, Line   int
}

type header struct {
	file, line  int
	conditional bool
}

// Generated headers can repeat millions of register names. Intern the exact
// spelling across files, and retain just the line for a single unconditional
// definition without an alias. It still shadows aliases from earlier includes.
// Compact only after preprocessing and cache serialization are complete.
func (g *graph) appendUnit(u unit) {
	if len(u.Macros) >= 1024 {
		if g.macroIDs == nil {
			g.macroIDs = make(map[string]uint32)
		}
		var rest map[string][]macroDef
		for name, defs := range u.Macros {
			if len(defs) == 1 && defs[0].Line > 0 && defs[0] == (macroDef{Line: defs[0].Line}) {
				if u.literals == nil {
					u.literals = make(map[uint32]int)
				}
				u.literals[g.macroID(name)] = defs[0].Line
			} else {
				if rest == nil {
					rest = make(map[string][]macroDef)
				}
				rest[name] = defs
			}
		}
		u.Macros = rest
	}
	g.units = append(g.units, u)
}

func (g *graph) macroID(name string) uint32 {
	if id := g.macroIDs[name]; id != 0 {
		return id
	}
	id := uint32(len(g.macroIDs) + 1)
	g.macroIDs[name] = id
	return id
}

type macroIndex struct {
	units []unit
	names map[string]uint32
	req   request
}

func (g *graph) macroIndex(r request, index map[string][]int) macroIndex {
	if g.macroIDs == nil {
		g.macroIDs = make(map[string]uint32)
	}
	m := macroIndex{g.units, g.macroIDs, r}
	for i, u := range g.units {
		for k := range u.Macros {
			g.macroID(k)
		}
		for _, inc := range u.Includes {
			files := map[int]bool{}
			g.dependency(index, i, inc.Path, r.IncludePaths, files)
			for j := range files {
				g.units[i].headers = append(g.units[i].headers, header{j, inc.Line, inc.Conditional || len(files) > 1})
			}
		}
	}
	return m
}

// Search in inclusion order, bounded independently of input size. A
// conditional or conflicting header is not enough to choose a target.
func (m macroIndex) find(file, line int, name string, path []int, budget *int) (macroDef, int) {
	u := m.units[file]
	d, _ := u.localMacro(name, line)
	// An unresolved condition with multiple preceding definitions cannot
	// be attributed to the last spelling alone.
	if d.Conditional && u.Macros[name][0].Line != d.Line {
		return macroDef{Conditional: true}, file
	}
	if u.literals != nil {
		if at := u.literals[m.names[name]]; at > 0 && at < line {
			d.Line = at
		}
	}
	owner := file
	if len(u.headers) == 0 {
		return d, owner
	}
	if len(path) >= 32 {
		return macroDef{Conditional: true}, file
	}
	for _, p := range path {
		if p == file {
			return macroDef{}, file
		}
	}
	path = append(path, file)
	for _, h := range u.headers {
		if h.line >= line {
			break
		}
		if h.line <= d.Line && owner == file {
			continue
		}
		*budget--
		if *budget < 0 {
			return macroDef{Conditional: true}, file
		}
		next, j := m.find(h.file, math.MaxInt, name, path, budget)
		if next.Conditional && next.Line == 0 {
			return next, j
		}
		if next.Line == 0 {
			continue
		}
		// Preserve the unique definition through conditional includes. A second
		// unconditional path to that same directive establishes visibility.
		next.Conditional = next.Conditional || h.conditional
		if owner == j && d.Line == next.Line {
			d.Conditional = d.Conditional && next.Conditional
			continue
		}
		if d.Line != 0 && (d.Conditional || next.Conditional || !d.Undef && !next.Undef && (d.Target != next.Target || d.Function != next.Function)) {
			return macroDef{Conditional: true}, file
		}
		d, owner = next, j
	}
	return d, owner
}

// Resolve a small chain at the use site. Do not reinterpret an ordinary
// Verilog identifier as a macro or turn a failed expansion into a call.
func (m macroIndex) resolve(file, line int, word string, hdl, call bool) (string, *macroRef) {
	var origin *macroRef
	budget := 512
	var visited [12]string
	for i := range visited {
		name := word
		if hdl {
			if !strings.HasPrefix(name, "`") {
				return word, origin
			}
			name = name[1:]
		}
		d, owner := macroDef{}, -1
		if m.names[name] != 0 {
			d, owner = m.find(file, line, name, nil, &budget)
		}
		if !d.Conditional && d.Line == 0 {
			if !m.req.Defines[name] {
				if !hdl {
					return word, origin
				}
				return "", &macroRef{word, "unresolved", -1, 0}
			}
			owner = -1
			if v := m.req.Values[name]; simpleName(v) {
				d.Target = v
			}
		}
		if d.Conditional {
			if d.Line > 0 {
				return "", &macroRef{word, "conditional", owner, d.Line}
			}
			return "", &macroRef{word, "ambiguous", -1, 0}
		}
		if d.Undef || d.Function && !call {
			if !hdl {
				return word, origin
			}
			return "", &macroRef{word, "undefined", owner, d.Line}
		}
		if origin == nil {
			origin = &macroRef{word, "resolved", owner, d.Line}
		}
		if d.Target == "" {
			origin.Status = "unexpanded"
			return "", origin
		}
		for _, prev := range visited[:i] {
			if prev == word {
				origin.Status = "cycle"
				return "", origin
			}
		}
		visited[i], word = word, d.Target
	}
	origin.Status = "limit"
	return "", origin
}

func (g *graph) resolveMacros(r request, index map[string][]int) macroIndex {
	m := g.macroIndex(r, index)
	for i, n := range g.Nodes {
		if n.lang != verilogLang && n.lang != native {
			continue
		}
		if directiveMark(strings.ToLower(filepath.Ext(g.paths[n.File]))) == 0 {
			continue
		}
		target, origin := m.resolve(n.File, n.Line, n.Name, n.lang == verilogLang, false)
		if origin != nil {
			g.Nodes[i].Macro = origin
			if target != "" {
				g.Nodes[i].Name = target
			}
		}
	}
	for i, c := range g.calls {
		from := g.Nodes[c.from]
		info := c.hint()
		hdl := from.lang == verilogLang
		if !hdl && (from.lang != native || info.why != "") {
			continue
		}
		target, origin := m.resolve(from.File, c.line, c.name, hdl, true)
		if origin == nil {
			continue
		}
		g.calls[i].name = target
		if target == "" {
			g.unexpanded++
			if g.diagnostics != nil && origin.File >= 0 && origin.Line > 0 {
				c.name += fmt.Sprintf(" (see %s:%d)", g.paths[origin.File], origin.Line)
			}
			g.unresolvedSite(c, "macro "+origin.Status)
			continue
		}

		if info.why != "" {
			info.why += " "
		}
		info.why += "macro:" + c.name
		g.calls[i].setHint(info)
	}
	return m
}

// A named macro lookup scans current tokens. It works for value macros
// and unresolved references without making either into graph edges.
type macroSite struct {
	File, Line, Column int
	Kind, Name         string
	Body, Target       string    `json:",omitempty"`
	Conditional        bool      `json:",omitempty"`
	Origin             *macroRef `json:",omitempty"`
}

func (g *graph) macroSites(i int, f file, r request) {
	var u unit
	ext := strings.ToLower(filepath.Ext(f.Path))
	u.scanDirectives(ext, f.Text, r, func(s macroSite) {
		if !g.take(r, len(g.Macros), 1000) {
			return
		}
		s.File = i
		g.Macros = append(g.Macros, s)
	})
	g.appendUnit(u)
}

func (g *graph) resolveSites(r request) {
	m := g.macroIndex(r, g.fileIndex())
	for i, s := range g.Macros {
		if s.Kind != "use" {
			continue
		}
		t, o := m.resolve(s.File, s.Line, s.Name, strings.HasPrefix(s.Name, "`"), true)
		if o == nil {
			t, o = "", &macroRef{s.Name, "unbound", -1, 0}
		}
		g.Macros[i].Target, g.Macros[i].Origin = t, o
	}
}
