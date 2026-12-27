package main

import (
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Use only literal membership evidence. Never execute make, follow includes,
// or open a path from the Makefile. Shared sources can belong to many binaries.
type programs struct {
	owners  []uint64
	names   []string
	unknown []string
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
	switch r.Action {
	case "dependencies", "cycles", "affected", "callers", "callees", "impact", "explore", "context":
	default:
		return p
	}
	files := map[string]int{}
	var dirs []string
	seen := map[string]bool{}
	for i, path := range paths {
		if filepath.Ext(path) != ".c" {
			continue
		}
		files[path] = i
		dir := filepath.Dir(path)
		if !seen[dir] {
			dirs = append(dirs, dir)
			seen[dir] = true
		}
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
		for _, f := range defines {
			if _, set := r.Defines[f]; !set {
				flags[f] = true
			}
		}
		for _, file := range src {
			if filepath.Ext(file) != ".c" || filepath.IsAbs(file) {
				continue
			}
			for _, base := range search {
				if i, ok := files[filepath.Join(dir, base, file)]; ok {
					p.owners[i] |= id
					break
				}
			}
		}
	}
	for flag := range flags {
		p.unknown = append(p.unknown, flag)
	}
	slices.Sort(p.unknown)
	return p
}

func literalProgram(text string) (string, []string, []string, []string) {
	name := ""
	var src, flags []string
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
			src = append(src, strings.Fields(v)...)
		case "CFLAGS", "CFLAGS+", "CPPFLAGS", "CPPFLAGS+":
			for _, field := range strings.Fields(v) {
				if f, ok := strings.CutPrefix(field, "-D"); ok {
					key, _, _ := strings.Cut(f, "=")
					if simpleName(key) {
						flags = append(flags, key)
					}
				}
			}
		}
	}
	return name, src, dirs, flags
}
