package main

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"io"
)

// Cache only file-relative facts. Never cache links, which can change when
// another file is edited, removed, or added to a scoped request.
type facts struct {
	Unit       unit
	Nodes      []node
	Tags       [][5]int
	Calls      []factCall
	Pointers   map[string][]string
	Unresolved int
}
type factCall struct {
	From, Line                    int
	Name                          string
	Owner, Module, Why, Signature string `json:",omitempty"`
	Arity                         int    `json:",omitempty"`
}

const maxFactBytes = 2 << 20

type packer struct{ writer *flate.Writer }

func (g *graph) freeze(p *packer) []byte {
	if len(g.Nodes)+len(g.calls) > 8000 {
		return nil
	}
	f := facts{Unit: g.units[0], Nodes: g.Nodes, Pointers: g.pointers, Unresolved: g.Unresolved}
	for _, n := range g.Nodes {
		tag := [5]int{int(n.lang), n.arity, 0, n.begin, n.stop}
		if n.local {
			tag[2] = 1
		}
		f.Tags = append(f.Tags, tag)
	}
	for i, c := range g.calls {
		h := g.refs[i]
		f.Calls = append(f.Calls, factCall{c.from, c.line, c.name, h.owner, h.module, h.why, h.signature, h.arity})
	}
	data, _ := json.Marshal(f)
	if len(data) > maxFactBytes {
		return nil
	}
	var out bytes.Buffer
	if p.writer == nil {
		p.writer, _ = flate.NewWriter(&out, flate.BestSpeed)
	} else {
		p.writer.Reset(&out)
	}
	p.writer.Write(data)
	p.writer.Close()
	return out.Bytes()
}
func (g *graph) restore(raw []byte) error {
	var f facts
	if len(raw) > cacheLimit {
		return tooLarge
	}
	reader := flate.NewReader(bytes.NewReader(raw))
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxFactBytes+1))
	if err != nil || len(data) > maxFactBytes || json.Unmarshal(data, &f) != nil || len(f.Nodes) != len(f.Tags) || len(f.Nodes) > maxSymbols || len(f.Calls) > maxCalls {
		return tooLarge
	}
	g.units = []unit{f.Unit}
	g.Nodes = f.Nodes
	g.pointers = f.Pointers
	g.Unresolved = f.Unresolved
	for i, t := range f.Tags {
		if g.Nodes[i].Line < 1 || g.Nodes[i].End < g.Nodes[i].Line {
			return tooLarge
		}
		g.Nodes[i].begin, g.Nodes[i].stop = t[3], t[4]
		g.Nodes[i].lang = family(t[0])
		g.Nodes[i].arity = t[1]
		g.Nodes[i].local = t[2] != 0
	}
	for _, c := range f.Calls {
		if c.From < 0 || c.From >= len(g.Nodes) {
			return tooLarge
		}
		g.annotated(c.From, c.Line, c.Name, ref{c.Signature, c.Owner, c.Module, c.Why, c.Arity})
	}
	return nil
}

const cacheLimit = 384 << 10

func (g *graph) merge(part *graph, i int) error {
	if len(g.Nodes)+len(part.Nodes) > g.symbolLimit() || len(g.calls)+len(part.calls) > g.callLimit() {
		return tooLarge
	}
	offset := len(g.Nodes)
	for _, n := range part.Nodes {
		n.File = i
		g.Nodes = append(g.Nodes, n)
	}
	for j, c := range part.calls {
		g.annotated(offset+c.from, c.line, c.name, part.refs[j])
	}
	for k, vs := range part.pointers {
		for _, v := range vs {
			g.bind(k, v)
		}
	}
	g.Unresolved += part.Unresolved
	g.units = append(g.units, part.units[0])
	return nil
}
