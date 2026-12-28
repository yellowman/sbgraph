package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Large trees need only one input unit in memory at a time for definition
// lookups. Retain matching locations, never link a partial graph.
func definitions(root *os.Root, paths []string, r request) (graph, error) {
	if len(r.Values) > 0 {
		return directoryGraph(root, paths, r, nil, false)
	}
	g := graph{paths: paths, namesOnly: true}
	remaining := 1 << 30
	query := strings.ReplaceAll(strings.TrimSpace(r.Symbol), "::", ".")
	tokens := strings.Fields(words(query))
	partial := partialTokens(r, query)
	for i, path := range paths {
		data, err := readSource(root, path, remaining, 1<<30)
		if err != nil {
			return g, err
		}
		remaining -= len(data)
		if r.Action == "query" && !caseFolded(path) && !bytes.Contains(data, []byte(r.Symbol)) {
			continue
		}
		if r.Action == "search" && len(tokens) > 0 {
			ctx := words(path)
			var lower []byte
			// Task queries need any term. An identifier needs all its parts.
			anyTerm := len(partial) > 0
			skip := anyTerm
			for _, t := range tokens {
				found := strings.Contains(ctx, t)
				if !found {
					if lower == nil {
						lower = bytes.ToLower(data)
					}
					found = bytes.Contains(lower, []byte(t))
				}
				if anyTerm && found {
					skip = false
					break
				}
				if !anyTerm && !found {
					skip = true
					break
				}
			}
			if skip {
				continue
			}
		}
		part := graph{namesOnly: true}
		if err := part.parse(file{path, string(data)}, r); err != nil {
			if strings.EqualFold(filepath.Ext(path), ".go") && !errors.Is(err, tooLarge) {
				g.Skipped = append(g.Skipped, i)
				continue
			}
			return g, err
		}
		if part.units[0].Excluded {
			g.Excluded = append(g.Excluded, i)
		}
		// The spelling of a generated name may occur only in a header.
		// Rebuild with include context if this lookup could depend on it.
		for name, defs := range part.units[0].Macros {
			for _, d := range defs {
				if d.Target != "" && (name == r.Symbol || d.Target == r.Symbol || r.Action == "search" && rank(node{Name: d.Target}, path, query, tokens, partial) > 0) {
					return directoryGraph(root, paths, r, nil, false)
				}
			}
		}
		for _, n := range part.Nodes {
			if r.Action == "search" {
				if rank(n, path, query, tokens, partial) == 0 {
					continue
				}
			} else if key(n.lang, n.Name) != key(n.lang, r.Symbol) && !(n.lang == python && n.Name == "__init__" && n.Owner == r.Symbol) {
				continue
			}
			if len(g.Nodes) >= maxSymbols {
				return g, exceeded("matching_definitions", len(g.Nodes)+1, maxSymbols).at(path, n.Line)
			}
			n.File = i
			n.Name = strings.Clone(n.Name)
			n.Owner = strings.Clone(n.Owner)
			n.Signature = strings.Clone(n.Signature)
			g.Nodes = append(g.Nodes, n)
		}
	}
	if r.Action == "search" {
		g.discover(r)
	}
	return g, nil
}
func (g *graph) symbolLimit() int {
	if g.large {
		return 600000
	}
	return maxSymbols
}
func (g *graph) callLimit() int {
	if g.large {
		return 5000000
	}
	return maxCalls
}
func (g *graph) edgeLimit() int {
	if g.large {
		return 4000000
	}
	return maxEdges
}
func directoryGraph(root *os.Root, paths []string, r request, cache *snapshot, bounded bool) (graph, error) {
	g := graph{programs: programIndex(root, paths, r), large: !bounded, paths: paths, namesOnly: cache == nil && (r.Action == "outline" || r.Action == "query" || r.Action == "search")}
	if r.Action == "locate" {
		p, err := parseLocation(r.Symbol, r.Top, r.Primitive)
		if err != nil {
			return g, err
		}
		g.Location = p
	}
	total := 1 << 30
	if bounded {
		total = maxBytes
	}
	remaining := total
	var pack packer
	for i, path := range paths {
		data, err := readSource(root, path, remaining, total)
		if err != nil {
			return g, err
		}
		remaining -= len(data)
		f := file{Path: path}
		if cache == nil || g.Location != nil || r.Action == "flow" || r.Action == "references" || r.Action == "macros" {
			f.Text = string(data)
		}
		g.modules = append(g.modules, module(path))
		if r.Action == "references" {
			if err := g.references(i, f, r); err != nil {
				return g, err
			}
			continue
		}
		if r.Action == "macros" {
			g.macroSites(i, f, r)
			continue
		}
		part := graph{namesOnly: g.namesOnly}
		key := ""
		if cache != nil {
			key = cache.keyBytes(path, data)
			if raw := cache.entries[key]; len(raw) > 0 && cache.used+len(raw) <= snapshotLimit {
				if part.restore(&pack, raw) == nil {
					cache.live[key] = true
					cache.used += len(raw)
					cache.hits++
				} else {
					part = graph{}
				}
			}
		}
		if len(part.units) == 0 {
			if f.Text == "" {
				f.Text = string(data)
			}
			if err = part.parse(f, r); err != nil {
				if strings.EqualFold(filepath.Ext(path), ".go") && !errors.Is(err, tooLarge) {
					g.Skipped = append(g.Skipped, i)
					g.units = append(g.units, unit{})
					continue
				}
				return g, err
			}
			if cache != nil {
				cache.misses++
				cache.dirty = true
				if cache.used < snapshotLimit {
					if raw := part.freeze(&pack); len(raw) > 0 && len(raw) <= cacheLimit && cache.used+len(raw) <= snapshotLimit {
						cache.entries[key] = raw
						cache.live[key] = true
						cache.used += len(raw)
					}
				}
			}
		}
		if part.units[0].Excluded {
			g.Excluded = append(g.Excluded, i)
		}
		if g.Location != nil {
			if err := g.endpointSignals(i, f, r, &part); err != nil {
				return g, err
			}
		}
		if r.Action == "flow" {
			text := f.Text
			if len(r.Defines) > 0 || directiveMark(strings.ToLower(filepath.Ext(f.Path))) != 0 {
				var u unit
				text = u.scan(strings.ToLower(filepath.Ext(path)), text, r)
			}
			if err := g.trace(i, text, r.Symbol, part.Nodes, part.units[0].VerilogDecls); err != nil {
				return g, err
			}
			continue
		}
		if err = g.merge(&part, i); err != nil {
			return g, err
		}
	}
	if len(g.Skipped) == len(paths) {
		return g, errors.New("no parseable source")
	}
	err := g.finish(r)
	return g, err
}
