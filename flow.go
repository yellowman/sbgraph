package main

import (
	"path/filepath"
	"slices"
	"strings"
	"text/scanner"
)

const maxFlowSites = 1024

type flowSite struct {
	File, Line        int
	Scope, Name, Kind string
}

// Walk back past bit, part and array selects, including nested indexes.
func verilogSelectBase(lhs []string) string {
	depth := 0
	for i := len(lhs) - 1; i >= 0; i-- {
		switch lhs[i] {
		case "]":
			depth++
		case "[":
			depth--
		default:
			if depth == 0 {
				if i > 0 && lhs[i-1] == "." {
					return ""
				}
				return lhs[i]
			}
		}
	}
	return ""
}

// Track simple assignments in source order, separately for each function.
// A redefinition kills the previous dependency. A call argument is a use,
// never proof of a write through the argument.
func (g *graph) trace(file int, text, symbol string, nodes []node, decls []int) error {
	if symbol == "" {
		return nil
	}
	sorted := slices.Clone(nodes)
	slices.SortStableFunc(sorted, func(a, b node) int {
		if a.Line == b.Line {
			return a.begin - b.begin
		}
		return a.Line - b.Line
	})
	var stack []node
	type state struct {
		vars, aliases map[string]string
		base, branch  int
	}
	var states []*state
	ext := strings.ToLower(filepath.Ext(g.paths[file]))
	verilog := extensions[ext] == verilogLang
	statementLimit := 4096
	if verilog {
		// A module header or an instance with thousands of named ports
		// is a single statement. The slice grows only as needed.
		statementLimit = 64 << 10
	}
	hash := slices.Contains([]string{".py", ".pyi", ".pyw", ".rb", ".pl", ".pm", ".sh", ".bash"}, ext)
	cLike := slices.Contains([]string{".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".metal", ".cu", ".cuh", ".java", ".cs"}, ext)
	var nesting, braces int
	var indent int
	var statement []string
	var line int
	declared := -1
	emitAt := func(name, kind string, where int) {
		if len(g.Flow) >= maxFlowSites {
			g.Clipped = true
			return
		}
		g.Flow = append(g.Flow, flowSite{file, where, stack[len(stack)-1].Name, name, kind})
	}
	emit := func(name, kind string) { emitAt(name, kind, line) }
	flush := func() {
		if len(stack) == 0 || len(statement) == 0 {
			return
		}
		st := states[len(states)-1]
		vars := st.vars
		branch := braces > st.base+1
		if hash && st.branch > 0 && indent <= st.branch {
			st.branch = 0
		}
		for _, v := range statement {
			switch v {
			case "if", "else", "elif", "while", "for", "switch", "case", "match", "unless":
				branch = true
				if hash {
					st.branch = indent
				}
			}
		}
		branch = branch || st.branch > 0
		at := -1
		for i, w := range statement {
			if i <= declared {
				continue
			}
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
		// Distinguish writing through a pointer from rebinding that pointer.
		indirect := at >= 2 && statement[at-2] == "*" && st.aliases[left] != ""
		if indirect {
			left = st.aliases[left]
		}
		if at >= 2 && (statement[at-2] == "." || statement[at-2] == ">" || left == "]") {
			left = ""
		}
		if verilog && at > 0 && statement[at-1] == "]" {
			left = verilogSelectBase(statement[:at])
			// Updating part of a signal need not replace the other bits.
			branch = true
		}
		rhs := statement[at+1:]
		if left != "" && !indirect && !branch {
			delete(st.aliases, left)
			if len(st.aliases) < 128 {
				if len(rhs) == 2 && rhs[0] == "&" {
					st.aliases[left] = rhs[1]
				} else if len(rhs) == 1 && st.aliases[rhs[0]] != "" {
					st.aliases[left] = st.aliases[rhs[0]]
				}
			}
		}
		hit := ""
		for i, v := range rhs {
			if i > 0 && rhs[i-1] == "." {
				continue
			}
			if i > 0 && rhs[i-1] == "*" && st.aliases[v] != "" {
				v = st.aliases[v]
			}
			if v == symbol || vars[v] != "" {
				hit = v
				break
			}
		}
		if verilog && at > 0 && declared < 0 && left != symbol && slices.Contains(statement[:at], symbol) {
			emit(symbol, "read")
		}
		if left == symbol {
			emit(left, "write")
		} else if left != "" && hit != "" && len(vars) < 128 {
			kind := "depends on " + hit
			vars[left] = "yes"
			if branch || vars[hit] == "maybe" {
				vars[left] = "maybe"
				kind = "may depend on " + hit
			}
			emit(left, kind)
		} else if hit != "" {
			if declared >= 0 && hit == symbol {
				return
			}
			kind := "read"
			if verilog && at < 0 && statement[len(statement)-1] == hit && slices.Contains([]string{"reg", "wire", "logic"}, statement[0]) {
				kind = "declaration"
			} else if slices.Contains(statement, "return") {
				kind = "return"
			} else if slices.Contains(statement, "(") && !(verilog && statement[0] == "if") {
				kind = "parameter or argument"
			}
			if vars[hit] == "maybe" {
				kind = "possible " + kind
			}
			emit(hit, kind)
		}
		if hit == "" && left != "" {
			if branch && vars[left] != "" {
				vars[left] = "maybe"
			} else {
				delete(vars, left)
			}
		}
	}
	var s scanner.Scanner
	s.Init(strings.NewReader(text))
	s.Error = func(*scanner.Scanner, string) {}
	if verilog {
		// Backticks introduce directives and macros, and apostrophes
		// occur in literals and casts. Neither starts a quoted string.
		s.Mode &^= scanner.ScanRawStrings | scanner.ScanChars
	}
	skip := 0
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		if s.Line <= skip {
			continue
		}
		if hash && tok == '#' {
			skip = s.Line
			continue
		}
		end := func(n node) bool {
			if n.stop > 0 {
				return n.stop <= s.Offset
			}
			return n.End < s.Line
		}
		start := func(n node) bool { return n.Line < s.Line || n.Line == s.Line && n.begin <= s.Offset }
		boundary := (len(stack) > 0 && end(stack[len(stack)-1])) || (len(sorted) > 0 && start(sorted[0]))
		newline := s.Line != line && nesting == 0 && !cLike
		if newline && len(statement) > 0 && slices.Contains([]string{"=", "+", "-", "*", "/", ",", ".", "\\"}, statement[len(statement)-1]) {
			newline = false
		}
		// Verilog braces can join multiple data words on one assignment.
		block := !verilog && (tok == '{' || tok == '}')
		if boundary || newline || tok == ';' || block {
			flush()
			declared = -1
			statement = statement[:0]
			if boundary {
				nesting = 0
			}
			for len(stack) > 0 && end(stack[len(stack)-1]) {
				stack = stack[:len(stack)-1]
				states = states[:len(states)-1]
			}
			for len(sorted) > 0 && start(sorted[0]) {
				n := sorted[0]
				sorted = sorted[1:]
				if !end(n) && n.Name != "<module>" {
					stack = append(stack, n)
					states = append(states, &state{map[string]string{}, map[string]string{}, braces, 0})
				}
			}
		}
		switch tok {
		case '{':
			if verilog {
				nesting++
			} else {
				braces++
			}
		case '}':
			if verilog {
				nesting = max(0, nesting-1)
			} else {
				braces = max(0, braces-1)
			}
		case '(', '[':
			nesting++
		case ')', ']':
			nesting = max(0, nesting-1)
		}
		if tok != ';' && !block && len(stack) > 0 {
			// Treat a nonblocking assignment like '='. Keep '<=' as a
			// comparison in conditions, indexes, arguments and returns.
			if verilog && tok == '<' && s.Peek() == '=' && nesting == 0 && !slices.Contains(statement, "return") {
				continue
			}
			if len(statement) == 0 {
				line = s.Line
				indent = s.Column
			}
			if len(statement) >= statementLimit {
				return exceeded("statement_tokens", len(statement)+1, statementLimit).at(g.paths[file], line)
			}
			word := s.TokenText()
			if verilog && word == symbol {
				if _, ok := slices.BinarySearch(decls, s.Offset); ok {
					declared = len(statement)
					emitAt(symbol, "declaration", s.Line)
				}
			}
			statement = append(statement, word)
		}
	}
	flush()
	return nil
}
