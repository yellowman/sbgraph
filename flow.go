package main

import (
	"slices"
	"strings"
	"text/scanner"
)

type flowSite struct {
	File, Line        int
	Scope, Name, Kind string
}

// Track simple assignments in source order, separately for each function.
// A redefinition kills the previous dependency. A call argument is a use,
// never proof of a write through the argument.
func (g *graph) trace(file int, text, symbol string, nodes []node) error {
	if symbol == "" {
		return nil
	}
	sorted := slices.Clone(nodes)
	slices.SortStableFunc(sorted, func(a, b node) int { return a.Line - b.Line })
	var stack []node
	var taints []map[string]bool
	var statement []string
	var line int
	emit := func(name, kind string) {
		if len(g.Flow) >= 400 {
			g.Clipped = true
			return
		}
		g.Flow = append(g.Flow, flowSite{file, line, stack[len(stack)-1].Name, name, kind})
	}
	flush := func() {
		if len(stack) == 0 || len(statement) == 0 {
			return
		}
		vars := taints[len(stack)-1]
		at := -1
		for i, w := range statement {
			if w == "=" && i > 0 && i+1 < len(statement) && statement[i+1] != "=" && !slices.Contains([]string{"!", "=", "<", ">"}, statement[i-1]) {
				at = i
				break
			}
		}
		left := ""
		if at > 0 {
			left = statement[at-1]
			if left == ":" && at > 1 {
				left = statement[at-2]
			}
		}
		hit := ""
		for _, v := range statement[at+1:] {
			if v == symbol || vars[v] {
				hit = v
				break
			}
		}
		if left == symbol {
			emit(left, "write")
		} else if left != "" && hit != "" && len(vars) < 128 {
			vars[left] = true
			emit(left, "depends on "+hit)
		} else if hit != "" {
			kind := "read"
			if slices.Contains(statement, "return") {
				kind = "return"
			} else if slices.Contains(statement, "(") {
				kind = "parameter or argument"
			}
			emit(hit, kind)
		}
		if hit == "" && left != "" {
			delete(vars, left)
		}
	}
	var s scanner.Scanner
	s.Init(strings.NewReader(text))
	s.Error = func(*scanner.Scanner, string) {}
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		if s.Line != line || tok == ';' || tok == '{' || tok == '}' {
			flush()
			statement = statement[:0]
			line = s.Line
			for len(stack) > 0 && stack[len(stack)-1].End < line {
				stack = stack[:len(stack)-1]
				taints = taints[:len(taints)-1]
			}
			for len(sorted) > 0 && sorted[0].Line <= line {
				if sorted[0].End >= line && sorted[0].Name != "<module>" {
					stack = append(stack, sorted[0])
					taints = append(taints, map[string]bool{})
				}
				sorted = sorted[1:]
			}
		}
		if tok != ';' && tok != '{' && tok != '}' && len(stack) > 0 {
			if len(statement) >= 4096 {
				return tooLarge
			}
			statement = append(statement, s.TokenText())
		}
	}
	flush()
	return nil
}
