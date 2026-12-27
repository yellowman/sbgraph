package main

import (
	ts "github.com/alexaandru/go-tree-sitter-bare"
	"path/filepath"
	"slices"
	"strings"
)

// One leading dot denotes the current package, each further dot ascends once.
func pythonModule(s string) string {
	rest := strings.TrimLeft(s, ".")
	path := strings.ReplaceAll(rest, ".", "/")
	if n := len(s) - len(rest); n > 0 {
		if n == 1 {
			return "./" + path
		}
		return strings.Repeat("../", n-1) + path
	}
	return path
}
func relativeModule(s string) bool { return strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") }

type appSite struct {
	Name, Kind string
	Module     string `json:",omitempty"`
	Line, End  int
	Lang       family
}

// Keep non-call uses separate from calls. Only impact traverses these facts.
func (u *unit) appSite(n ts.Node, kind string, lang family, data []byte, env *scope) {
	var name, why, mod string
	switch kind {
	case "class_definition":
		if lang != python || n.Parent().Type() != "module" && n.Parent().Type() != "decorated_definition" {
			return
		}
		name, why = atom(n.ChildByFieldName("name"), data), "class"
	case "dotted_name", "aliased_import", "import_specifier":
		p := n.Parent()
		if lang == python && p.Type() == "import_from_statement" {
			if kind == "aliased_import" {
				name = atom(n.ChildByFieldName("name"), data)
			} else {
				name = atom(n, data)
			}
			m := atom(p.ChildByFieldName("module_name"), data)
			if base := p.ChildByFieldName("module_name"); base.IsNull() || base.StartByte() == n.StartByte() {
				return
			}
			mod = pythonModule(m)
		} else if lang == javascript && kind == "import_specifier" {
			name = atom(n.ChildByFieldName("name"), data)
			for i := 0; i < 3 && !p.IsNull(); i++ {
				if p.Type() == "import_statement" {
					mod = module(atom(p.ChildByFieldName("source"), data))
					break
				}
				p = p.Parent()
			}
		}
		if mod == "" {
			return
		}
		why = "import"
	case "attribute":
		if lang != python {
			return
		}
		p := n.Parent()
		if p.IsNull() || p.Type() != "pair" {
			return
		}
		if v := p.ChildByFieldName("value"); v.IsNull() || v.StartByte() != n.StartByte() {
			return
		}
		b := env.pythonMember(n, data)
		name, mod, why = b.name, b.module, "reference"
	case "identifier":
		p := n.Parent()
		if p.Type() != "pair" {
			return
		}
		if v := p.ChildByFieldName("value"); v.IsNull() || v.StartByte() != n.StartByte() {
			return
		}
		// A module-level registry can store functions for later dispatch.
		name = atom(n, data)
		if b := env.get(name); b.name != "" {
			name, mod = b.name, b.module
		}
		why = "reference"
	default:
		return
	}
	if name != "" {
		u.App = append(u.App, appSite{name, why, mod, int(n.StartPoint().Row) + 1, int(n.EndPoint().Row) + 1, lang})
	}
}

// Append class definitions after methods, preserving the explicit __init__
// target when one exists. Dataclasses often have no written initializer.
func (g *graph) implicitClasses(index int) error {
	u := &g.units[index]
	explicit := map[string]bool{}
	for _, n := range g.Nodes {
		if n.Name == "__init__" {
			explicit[n.Owner] = true
		}
	}
	uses := u.App[:0]
	for _, s := range u.App {
		if s.Kind != "class" {
			uses = append(uses, s)
			continue
		}
		if explicit[s.Name] {
			continue
		}
		if len(g.Nodes) >= maxSymbols {
			return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols)
		}
		g.Nodes = append(g.Nodes, node{File: index, Line: s.Line, End: s.End, Name: s.Name, Kind: "class", lang: python})
	}
	u.App = uses
	return nil
}

func (g *graph) impactSites() error {
	for i, u := range g.units {
		if len(u.App) == 0 {
			continue
		}
		if len(g.Nodes) >= g.symbolLimit() {
			return exceeded("definitions", len(g.Nodes)+1, g.symbolLimit()).at(g.paths[i], 1)
		}
		id := len(g.Nodes)
		g.Nodes = append(g.Nodes, node{File: i, Name: "<module>", Kind: "module", Line: 1, End: u.App[len(u.App)-1].End, lang: u.App[0].Lang})
		for _, s := range u.App {
			if len(g.calls) >= g.callLimit() {
				return exceeded("calls", len(g.calls)+1, g.callLimit()).at(g.paths[i], s.Line)
			}
			g.annotated(id, s.Line, s.Name, ref{module: s.Module, why: s.Kind})
		}
	}
	return nil
}

func (g *graph) relativeTarget(from, to int, mod string) bool {
	target := filepath.Join(filepath.Dir(g.paths[from]), mod)
	return g.modules[to] == target || g.modules[to] == filepath.Join(target, "__init__") || g.modules[to] == filepath.Join(target, "index")
}

// Keep uppercase module bindings separate from call targets. They can be
// referenced from a function even when no invocation takes place.
func (g *graph) pythonValue(n ts.Node, active int, env *scope, data []byte) {
	name := atom(n, data)
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return
	}
	p := n.Parent()
	if p.IsNull() {
		return
	}
	if active < 0 {
		if p.Type() == "assignment" && p.StartByte() == n.StartByte() && strings.ToUpper(name) == name && !p.Parent().IsNull() && p.Parent().Type() == "expression_statement" {
			u := &g.units[0]
			if u.Constants == nil {
				u.Constants = map[string]int{}
			}
			if len(u.Constants) < maxSymbols {
				u.Constants[name] = int(n.StartPoint().Row) + 1
			}
		}
		return
	}
	switch p.Type() {
	case "argument_list", "call", "function_definition", "attribute", "parameters", "assignment", "keyword_argument", "import_from_statement", "dotted_name", "aliased_import", "class_definition", "typed_parameter":
		return
	}
	b := env.get(name)
	if b.typ != "" || strings.HasPrefix(b.name, "@cb:") {
		return
	}
	if b.name != "" {
		name = b.name
	}
	g.annotated(active, int(n.StartPoint().Row)+1, name, ref{module: b.module, why: "value reference"})
}

func (g *graph) constants() error {
	for i, u := range g.units {
		if len(u.Constants) == 0 {
			continue
		}
		names := make([]string, 0, len(u.Constants))
		for name := range u.Constants {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			line := u.Constants[name]
			if len(g.Nodes) >= g.symbolLimit() {
				return exceeded("definitions", len(g.Nodes)+1, g.symbolLimit()).at(g.paths[i], line)
			}
			g.Nodes = append(g.Nodes, node{File: i, Line: line, End: line, Kind: "constant", Name: name, lang: python})
		}
	}
	return nil
}
