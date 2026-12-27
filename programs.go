package main

import (
	"fmt"
	"maps"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Use only literal membership evidence. Never execute make, follow includes,
// or open a path from the Makefile. Shared sources can belong to many binaries.
type programs struct {
	owners    []uint64
	names     []string
	unknown   []string
	manifests []manifest
}

func (p programs) common(a, b int) (uint64, bool) {
	if len(p.owners) == 0 || p.owners[a] == 0 || p.owners[b] == 0 {
		return 0, false
	}
	return p.owners[a] & p.owners[b], true
}

func (p programs) evidence(a, b int) string {
	mask, _ := p.common(a, b)
	if mask == 0 {
		return ""
	}
	if bits.OnesCount64(mask) > 1 {
		return "shared programs"
	}
	return "program " + p.names[bits.TrailingZeros64(mask)]
}

// Read bounded manifests again on every run, even when every source is cached.
func programIndex(root *os.Root, paths []string, r request) programs {
	var p programs
	if r.selected {
		p.names = []string{r.Program}
		p.owners = make([]uint64, len(paths))
		for i := range paths {
			p.owners[i] = 1
		}
		return p
	}
	if r.Program == "" {
		switch r.Action {
		case "dependencies", "unresolved", "cycles", "affected", "callers", "callees", "impact", "explore", "context":
		default:
			return p
		}
	}
	files := map[string]int{}
	var dirs []string
	seen := map[string]bool{}
	for i, path := range paths {
		if r.Program == "" && filepath.Ext(path) != ".c" {
			continue
		}
		files[path] = i
		dir := filepath.Dir(path)
		if !seen[dir] {
			dirs = append(dirs, dir)
			seen[dir] = true
		}
	}
	if r.Program != "" {
		dirs = r.manifests
		slices.Sort(dirs)
	}
	budget := 2 << 20
	flags := map[string]bool{}
	for _, dir := range dirs {
		path := filepath.Join(dir, "Makefile")
		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
			continue
		}
		if int(info.Size()) > budget {
			return programs{}
		}
		data, err := readSource(root, path, min(65536, budget), 2<<20)
		if err != nil {
			continue
		}
		budget -= len(data)
		name, src, search, defines := literalProgram(string(data))
		if name == "" || len(src) == 0 {
			continue
		}
		if len(p.names) >= 64 {
			return programs{}
		}
		if p.owners == nil {
			p.owners = make([]uint64, len(paths))
		}
		id := uint64(1) << len(p.names)
		p.names = append(p.names, name)
		m := manifest{dir: dir, flags: defines}
		for _, f := range defines {
			key, _, _ := strings.Cut(f[2:], "=")
			if _, set := r.Defines[key]; !set {
				flags[key] = true
			}
		}
		for _, file := range src {
			if !supported(file) && !(r.Action == "outline" && outlineOnly(filepath.Ext(file))) {
				continue
			}
			found := false
			for _, base := range search {
				if i, ok := files[filepath.Join(dir, base, file)]; ok {
					p.owners[i] |= id
					found = true
					break
				}
			}
			if !found && r.Program != "" {
				m.missing = true
			}
		}
		p.manifests = append(p.manifests, m)
	}
	for flag := range flags {
		p.unknown = append(p.unknown, flag)
	}
	slices.Sort(p.unknown)
	return p
}

func literalProgram(text string) (string, []string, []string, []string) {
	name := ""
	var src, flags, cppflags []string
	dirs := []string{"."}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\\\n", " ")
	for raw := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(raw, "\t") {
			continue
		}
		line, _, _ := strings.Cut(raw, "#")
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, ".if") || strings.HasPrefix(line, ".for") {
			return "", nil, nil, nil
		}
		if rest, ok := strings.CutPrefix(line, ".PATH:"); ok {
			for _, d := range strings.Fields(rest) {
				d = strings.ReplaceAll(d, "${.CURDIR}", ".")
				if len(d) > 512 || strings.Contains(d, "$") || filepath.IsAbs(d) || len(dirs) > 16 {
					return "", nil, nil, nil
				}
				dirs = append(dirs, d)
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "PROG":
			if v == "" || len(v) > 128 || strings.ContainsAny(v, "$ \t/") {
				return "", nil, nil, nil
			}
			name = v
		case "SRCS", "SRCS+":
			if strings.Contains(v, "$") {
				return "", nil, nil, nil
			}
			if k == "SRCS" {
				src = nil
			}
			for _, file := range strings.Fields(v) {
				if filepath.IsAbs(file) || len(file) > 512 {
					return "", nil, nil, nil
				}
				src = append(src, file)
			}
		case "CFLAGS", "CFLAGS+", "CPPFLAGS", "CPPFLAGS+":
			dst := &flags
			if strings.HasPrefix(k, "CPP") {
				dst = &cppflags
			}
			if !strings.HasSuffix(k, "+") {
				*dst = nil
			}
			fields := strings.Fields(v)
			for j := 0; j < len(fields); j++ {
				field := fields[j]
				if (field == "-D" || field == "-U") && j+1 < len(fields) {
					j++
					field += fields[j]
				}
				if strings.HasPrefix(field, "-D") || strings.HasPrefix(field, "-U") {
					f := field[2:]
					key, _, _ := strings.Cut(f, "=")
					if simpleName(key) {
						*dst = append(*dst, field)
					}
				}
			}
		}
	}
	return name, src, dirs, append(cppflags, flags...)
}

type manifest struct {
	dir     string
	flags   []string
	missing bool
}

// Select before loading the snapshot. File facts depend on the effective flags.
// Only a flag on another build of the same source supplies negative evidence.
func selectProgram(root *os.Root, paths []string, r *request) ([]string, error) {
	p := programIndex(root, paths, *r)
	i := slices.Index(p.names, r.Program)
	if i < 0 {
		return nil, fmt.Errorf("program not found in supported literal Makefiles; use a common parent directory")
	}
	if slices.Contains(p.names[i+1:], r.Program) {
		return nil, fmt.Errorf("program name is ambiguous; narrow the directory")
	}
	m := p.manifests[i]
	if m.missing {
		return nil, fmt.Errorf("program sources missing; include .PATH directories under a common parent")
	}
	mask := uint64(1) << i
	var peers uint64
	dirs := map[string]bool{m.dir: true}
	for _, d := range r.IncludePaths {
		dirs[filepath.Clean(d)] = true
	}
	for j, owners := range p.owners {
		if owners&mask != 0 {
			peers |= owners
			dirs[filepath.Dir(paths[j])] = true
		}
	}
	if peers == 0 {
		return nil, fmt.Errorf("program has no indexed sources")
	}
	explicit := maps.Clone(r.Defines)
	for j, other := range p.manifests {
		if i == j || peers&(uint64(1)<<j) == 0 {
			continue
		}
		for _, flag := range other.flags {
			name, _, _ := strings.Cut(flag[2:], "=")
			if _, ok := r.Defines[name]; !ok && strings.HasPrefix(flag, "-D") {
				r.Defines[name] = false
			}
		}
	}
	// Explicit CLI flags always win, including -U and -D NAME=0.
	for _, flag := range m.flags {
		name, value, assigned := strings.Cut(flag[2:], "=")
		if _, ok := explicit[name]; ok {
			continue
		}
		r.Defines[name] = flag[1] == 'D'
		delete(r.Values, name)
		if assigned && r.Defines[name] {
			if !simpleName(value) && value != "0" && value != "1" {
				return nil, fmt.Errorf("program has unsupported flag value; supply an explicit define")
			}
			if r.Values == nil {
				r.Values = map[string]string{}
			}
			r.Values[name] = value
		}
	}
	for name, on := range r.Defines {
		flag := "!" + name
		if on {
			flag = name
			if v := r.Values[name]; v != "" {
				flag += "=" + v
			}
		}
		r.profileFlags = append(r.profileFlags, flag)
	}
	slices.Sort(r.profileFlags)

	r.selected = true
	r.manifests = nil
	var selected []string
	for j, path := range paths {
		if p.owners[j]&mask != 0 || (filepath.Ext(path) == ".h" && dirs[filepath.Dir(path)]) {
			selected = append(selected, path)
		}
	}
	return selected, nil
}
