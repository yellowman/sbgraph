package main

import (
	"go/build/constraint"
	"path/filepath"
	"regexp"
	"strings"
)

type unit struct {
	Package                  string                       `json:",omitempty"`
	Interfaces               map[string]map[string]string `json:",omitempty"`
	Excluded                 bool                         `json:",omitempty"`
	Imports                  []string
	Macros, Parents, Returns map[string]string
	visible                  map[int]bool
}

var include = regexp.MustCompile(`^#\s*include\s*["<]([^">]+)`)
var macro = regexp.MustCompile(`^#\s*define\s+(\w+)(?:\([^)]*\))?\s+(\w+)\s*(?:\(|$)`)
var imported = regexp.MustCompile(`^(?:from\s+|import\s+(?:.*?\s+from\s+)?|use\s+|require\s*\(?)["']?([./\w:-]+)`)
var parentType = regexp.MustCompile(`^class\s+(\w+)(?:\s*\(\s*|\s+extends\s+)(\w+)`)
var returns = regexp.MustCompile(`^def\s+(\w+)\([^)]*\)\s*->\s*(\w+)`)
var defined = regexp.MustCompile(`^#\s*if\s+(!?)\s*defined\s*\(\s*(\w+)\s*\)\s*$`)
var condition = regexp.MustCompile(`^#\s*(ifdef|ifndef)\s+(\w+)\s*$`)

func put(m *map[string]string, k, v string) {
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
}

// Only reduce explicit simple conditions. Unknown conditions keep both arms.
func (u *unit) scan(ext, text string, flags map[string]bool) string {
	type arm struct{ outer, known, take bool }
	var stack []arm
	enabled := true
	var b strings.Builder
	filter := len(flags) > 0 && (ext == ".c" || ext == ".h" || ext == ".cu" || ext == ".cuh" || ext == ".metal" || ext == ".cpp" || ext == ".cc" || ext == ".hpp" || ext == ".cxx" || ext == ".hxx" || ext == ".hh" || ext == ".s")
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
		if filter && strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "#if") {
				a := arm{outer: enabled, take: true}
				if m := defined.FindStringSubmatch(line); m != nil {
					if v, ok := flags[m[2]]; ok {
						a.known = true
						a.take = v == (m[1] == "")
					}
				} else if m := condition.FindStringSubmatch(line); m != nil {
					if v, ok := flags[m[2]]; ok {
						a.known = true
						a.take = v == (m[1] == "ifdef")
					}
				}
				stack = append(stack, a)
				enabled = enabled && a.take
			} else if l := len(stack); l > 0 {
				a := &stack[l-1]
				switch {
				case strings.HasPrefix(line, "#endif"):
					enabled = a.outer
					stack = stack[:l-1]
				case strings.HasPrefix(line, "#else"):
					enabled = a.outer && (!a.known || !a.take)
				case strings.HasPrefix(line, "#elif"):
					enabled = a.outer && (!a.known || !a.take)
				}
			}
		}
		// Replace condition directives as well as disabled code with blank
		// lines so C++ syntax trees retain their original source locations.
		if filter && (strings.HasPrefix(line, "#if") || strings.HasPrefix(line, "#else") || strings.HasPrefix(line, "#elif") || strings.HasPrefix(line, "#endif")) {
			b.WriteByte('\n')
			continue
		}
		if !enabled {
			b.WriteByte('\n')
			continue
		}
		if filter {
			b.WriteString(raw)
		}
		if len(line) > 4096 || line == "" {
			continue
		}
		if len(u.Imports) > 4096 {
			continue
		}
		if m := include.FindStringSubmatch(line); m != nil {
			u.Imports = append(u.Imports, strings.Clone(m[1]))
		} else if m := macro.FindStringSubmatch(line); m != nil {
			put(&u.Macros, strings.Clone(m[1]), strings.Clone(m[2]))
		} else if m := imported.FindStringSubmatch(line); m != nil {
			v := m[1]
			if ext == ".py" || ext == ".java" {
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
	if filter {
		return b.String()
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

func (g *graph) prepare(r request) {
	index := map[string][]int{}
	macros := map[string][]int{}
	for i, path := range g.paths {
		a, b := filepath.Base(path), filepath.Base(g.modules[i])
		index[a] = append(index[a], i)
		if a != b {
			index[b] = append(index[b], i)
		}
		for k := range g.units[i].Macros {
			macros[k] = append(macros[k], i)
		}
	}

	for i, u := range g.units {
		seen := map[int]bool{}
		for _, dep := range u.Imports {
			g.dependency(index, i, dep, r.IncludePaths, seen)
		}
		if r.Action == "dependencies" {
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
		switch strings.ToLower(filepath.Ext(g.paths[i])) {
		case ".c", ".h", ".cc", ".cu", ".cuh", ".metal", ".cpp", ".cxx", ".hpp", ".hh", ".hxx", ".s":
		default:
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
	for i, c := range g.calls {
		from := g.Nodes[c.from]
		if from.lang != native || g.refs[i].why != "" {
			continue
		}
		u := g.units[from.File]
		for range 12 {
			next := u.Macros[g.calls[i].name]
			if next == "" {
				for _, j := range macros[g.calls[i].name] {
					if !u.visible[j] {
						continue
					}
					if v := g.units[j].Macros[g.calls[i].name]; v != "" {
						if next != "" && next != v {
							next = ""
							break
						}
						next = v
					}
				}
			}
			if next == "" || next == g.calls[i].name {
				break
			}
			g.calls[i].name = next
			if g.refs == nil {
				g.refs = map[int]ref{}
			}
			g.refs[i] = ref{why: "macro:" + c.name}
		}
	}
}
