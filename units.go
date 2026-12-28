package main

import (
	"go/build/constraint"
	"path/filepath"
	"regexp"
	"strings"
)

type unit struct {
	Constants        map[string]int               `json:",omitempty"`
	Bases            []baseSite                   `json:",omitempty"`
	App              []appSite                    `json:",omitempty"`
	VerilogDecls     []int                        `json:",omitempty"`
	RecoveredSites   [][2]int                     `json:",omitempty"`
	GenerateBlocks   []generateBlock              `json:",omitempty"`
	VerilogProfile   string                       `json:",omitempty"`
	Package          string                       `json:",omitempty"`
	Interfaces       map[string]map[string]string `json:",omitempty"`
	Excluded         bool                         `json:",omitempty"`
	Imports          []string
	Parents, Returns map[string]string
	Macros           map[string][]macroDef `json:",omitempty"`
	Instances        []instanceFact        `json:",omitempty"`
	Digest           string                `json:",omitempty"`
	Includes         []includeSite         `json:",omitempty"`
	literals         map[uint32]int
	headers          []header
	visible          map[int]bool
}

var imported = regexp.MustCompile(`^(?:from\s+|import\s+(?:.*?\s+from\s+)?|use\s+|require\s*\(?)["']?([./\w:-]+)`)
var parentType = regexp.MustCompile(`^class\s+(\w+)(?:\s*\(\s*|\s+extends\s+)(\w+)`)
var returns = regexp.MustCompile(`^def\s+(\w+)\([^)]*\)\s*->\s*(\w+)`)

func put(m *map[string]string, k, v string) {
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
}

func (u *unit) scan(ext, text string, r request) string {
	text = u.preprocess(ext, text, r)
	flags := r.Defines
	if directiveMark(ext) != 0 && ext != ".s" {
		return text
	}
	for raw := range strings.SplitAfterSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if ext == ".go" && len(flags) > 0 && constraint.IsGoBuild(line) {
			if expr, err := constraint.Parse(line); err == nil {
				known := true
				take := expr.Eval(func(name string) bool { v, ok := flags[name]; known = known && ok; return v })
				if known && !take {
					u.Excluded = true
					return ""
				}
			}
		}
		if len(line) > 4096 || line == "" {
			continue
		}
		if len(u.Imports) > 4096 {
			continue
		}
		if m := imported.FindStringSubmatch(line); m != nil {
			v := m[1]
			if ext == ".py" || ext == ".pyi" || ext == ".pyw" {
				v = pythonModule(v)
			} else if ext == ".java" {
				v = strings.ReplaceAll(v, ".", "/")
			}
			u.Imports = append(u.Imports, v)
		} else if m := parentType.FindStringSubmatch(line); m != nil {
			put(&u.Parents, m[1], m[2])
		} else if ext == ".py" {
			if m := returns.FindStringSubmatch(line); m != nil {
				put(&u.Returns, m[1], m[2])
			}
		}
	}
	return text
}

// Prefer a local file, then ordered include directories. A suffix-only
// match can have multiple candidates when an archive contains several trees.
func (g *graph) dependency(index map[string][]int, from int, dep string, dirs []string, seen map[int]bool) {
	match := func(name string, suffix, modules bool) bool {
		found := false
		for _, j := range index[filepath.Base(name)] {
			p := g.paths[j]
			if g.units[j].Excluded || j == from {
				continue
			}
			if p == name || (suffix && strings.HasSuffix(p, "/"+name)) ||
				modules && (g.modules[j] == name || suffix && strings.HasSuffix(g.modules[j], "/"+name)) {
				seen[j] = true
				found = true
			}
		}
		return found
	}
	if relativeModule(dep) {
		local := filepath.Join(filepath.Dir(g.paths[from]), dep)
		if !match(local, false, true) {
			match(filepath.Join(local, "__init__"), false, true)
			match(filepath.Join(local, "index"), false, true)
		}
		return
	}
	if match(filepath.Join(filepath.Dir(g.paths[from]), dep), false, true) {
		return
	}
	for _, dir := range dirs {
		if match(filepath.Join(dir, dep), true, false) {
			return
		}
	}
	match(dep, true, true)
}

func (g *graph) fileIndex() map[string][]int {
	index := map[string][]int{}
	for i, path := range g.paths {
		a, b := filepath.Base(path), filepath.Base(g.modules[i])
		index[a] = append(index[a], i)
		if a != b {
			index[b] = append(index[b], i)
		}
	}
	return index
}

func (g *graph) prepare(r request) {
	index := g.fileIndex()
	g.resolveMacros(r, index)
	if g.namesOnly || r.Action == "query" || r.Action == "outline" || r.Action == "search" {
		return
	}
	for i, u := range g.units {
		seen := map[int]bool{}
		for _, dep := range u.Imports {
			g.dependency(index, i, dep, r.IncludePaths, seen)
		}
		if r.Action == "cycles" || r.Action == "affected" || r.Action == "dependencies" {
			for j := range g.paths {
				if seen[j] {
					g.Dependencies = append(g.Dependencies, [2]int{i, j})
				}
			}
		}
		g.units[i].visible = seen
	}
	// Only C-family macro and header lookup needs transitive visibility.
	// Traverse reachable includes, never the full file-by-file matrix.
	direct := make([][]int, len(g.units))
	for i, u := range g.units {
		for j := range u.visible {
			direct[i] = append(direct[i], j)
		}
	}
	for i, u := range g.units {
		if len(u.visible) == 0 {
			continue
		}
		if directiveMark(strings.ToLower(filepath.Ext(g.paths[i]))) != '#' {
			continue
		}
		todo := make([]int, 0, len(u.visible))
		for j := range u.visible {
			todo = append(todo, j)
		}
		for at := 0; at < len(todo); at++ {
			for _, j := range direct[todo[at]] {
				if !u.visible[j] {
					u.visible[j] = true
					todo = append(todo, j)
				}
			}
		}
	}
}
