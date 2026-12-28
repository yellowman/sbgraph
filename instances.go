package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	ts "github.com/alexaandru/go-tree-sitter-bare"
)

// File-relative sites are cached before name resolution. Store both
// positions: a parameter list can separate a type and a name by many lines.
type instanceFact struct {
	Owner, Type, Name                 string
	Scope                             string `json:",omitempty"`
	OwnerLine, Line, NameLine, Column int
	Recovered                         bool `json:",omitempty"`
}

type instanceSite struct {
	instanceFact
	File                             int
	OwnerMacro, TypeMacro, NameMacro *macroRef `json:",omitempty"`
}

type generateBlock struct {
	Owner, Scope string
	Start, End   int
	Recovered    bool `json:",omitempty"`
}

func (s instanceSite) localPath() string {
	if s.Scope == "" {
		return s.Name
	}
	return s.Scope + "." + s.Name
}

// Collect only explicit generate labels. No source loop is unrolled.
func generateScope(n ts.Node, data []byte) string {
	var names []string
	for p := n.Parent(); !p.IsNull() && p.Type() != "module_declaration"; p = p.Parent() {
		if p.Type() != "generate_block" {
			continue
		}
		for _, c := range syntaxChildren(p) {
			if c.Type() == "generate_block_identifier" {
				if name := atom(c, data); name != "" {
					names = append(names, name)
				}
			}
			break // a closing block label must not become a new scope
		}
	}
	slices.Reverse(names)
	return strings.Join(names, ".")
}

func (g *graph) instanceNames(n ts.Node, data []byte, owner node, typ string) error {
	if typ == "" || owner.Kind != "module_declaration" {
		return nil
	}
	u := &g.units[owner.File]
	scope := generateScope(n, data)
	for _, c := range syntaxChildren(n) {
		if c.Type() == "hierarchical_instance" {
			c = syntaxChild(c, 0)
		}
		if c.IsNull() || c.Type() != "name_of_instance" {
			continue
		}
		id := syntaxChild(c, 0)
		name := atom(id, data)
		if name == "" {
			continue
		}
		col := int(id.StartPoint().Column) + 1
		if id.StartByte() > 0 && data[id.StartByte()-1] == '`' {
			name = "`" + name
			col--
		}
		if len(u.Instances) >= maxCalls {
			return exceeded("file_instances", len(u.Instances)+1, maxCalls).at("", int(n.StartPoint().Row)+1)
		}
		u.Instances = append(u.Instances, instanceFact{Owner: owner.Name, OwnerLine: owner.Line,
			Type: typ, Name: name, Scope: scope, Line: int(n.StartPoint().Row) + 1,
			NameLine: int(id.StartPoint().Row) + 1, Column: col})
	}
	return nil
}

func (m macroIndex) instance(i int, raw instanceFact) instanceSite {
	s := instanceSite{instanceFact: raw, File: i}
	resolve := func(name *string, line int) *macroRef {
		target, ref := m.resolve(i, line, *name, true, false)
		if target != "" {
			*name = target
		}
		return ref
	}
	s.OwnerMacro = resolve(&s.Owner, s.OwnerLine)
	s.TypeMacro = resolve(&s.Type, s.Line)
	s.NameMacro = resolve(&s.Name, s.NameLine)
	return s
}

func (g *graph) instances(m macroIndex, symbol string) error {
	for i, u := range g.units {
		for _, raw := range u.Instances {
			s := m.instance(i, raw)
			if symbol != "" && symbol != s.Name && symbol != s.Type && symbol != s.Owner && symbol != s.localPath() &&
				symbol != raw.Name && symbol != raw.Type && symbol != raw.Owner {
				continue
			}
			if len(g.Instances) >= g.edgeLimit() {
				return exceeded("instances", len(g.Instances)+1, g.edgeLimit()).at(g.paths[i], s.NameLine)
			}
			g.Instances = append(g.Instances, s)
		}
	}
	slices.SortStableFunc(g.Instances, func(a, b instanceSite) int {
		if a.File != b.File {
			return a.File - b.File
		}
		if a.NameLine != b.NameLine {
			return a.NameLine - b.NameLine
		}
		return a.Column - b.Column
	})
	if g.Location != nil {
		if err := g.locate(m); err != nil {
			return err
		}
	}
	wanted := map[string]bool{}
	for _, s := range g.Instances {
		wanted[s.Owner], wanted[s.Type] = true, true
	}
	for _, s := range g.Flow {
		wanted[s.Scope] = true
	}
	g.Nodes = slices.DeleteFunc(g.Nodes, func(n node) bool { return n.Kind != "module_declaration" || !wanted[n.Name] })
	if g.Location != nil {
		seen := map[string]bool{}
		for _, n := range g.Nodes {
			if seen[n.Name] {
				g.Location.Ambiguous = true
			}
			seen[n.Name] = true
		}
	}
	g.SourceSHA256 = map[int]string{}
	for _, n := range g.Nodes {
		g.SourceSHA256[n.File] = g.units[n.File].Digest
	}
	for _, s := range g.Instances {
		g.SourceSHA256[s.File] = g.units[s.File].Digest
		for _, ref := range []*macroRef{s.OwnerMacro, s.TypeMacro, s.NameMacro} {
			if ref != nil && ref.File >= 0 {
				g.SourceSHA256[ref.File] = g.units[ref.File].Digest
			}
		}
	}
	return nil
}

func printInstance(out io.Writer, paths []string, s instanceSite) {
	fmt.Fprintf(out, "%s:%d:%d %s.%s -> %s (type line %d)", paths[s.File], s.NameLine, s.Column, s.Owner, s.localPath(), s.Type, s.Line)
	if s.Recovered {
		fmt.Fprint(out, " [recovered]")
	}
	for _, ref := range []*macroRef{s.OwnerMacro, s.TypeMacro, s.NameMacro} {
		if ref != nil {
			fmt.Fprintf(out, " [%s %s]", ref.Name, ref.Status)
		}
	}
	fmt.Fprintln(out)
}
