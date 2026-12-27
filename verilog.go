package main

import (
	"strings"
	"text/scanner"
)

const recoveredInstance = "instance (recovered)"

type verilogToken struct {
	kind rune
	name string
	line int
}

// Lists are represented by their opening delimiter. The fixed suffix
// matches either type name (...) or type #(...) name (...).
func instanceType(words [5]verilogToken) (verilogToken, bool) {
	if words[4].kind != '(' || words[3].kind != scanner.Ident {
		return verilogToken{}, false
	}
	typ := words[2]
	if words[1].kind == '#' && words[2].kind == '(' {
		typ = words[0]
	}
	return typ, typ.kind == scanner.Ident
}

func skipDirective(s *scanner.Scanner) {
	var prev rune
	for c := s.Next(); c != scanner.EOF; c = s.Next() {
		if c == '\n' && prev != '\\' {
			break
		}
		if c != '\r' {
			prev = c
		}
	}
}

// A directive in a port list or a macro in a generate block can leave a
// module header and its children under ERROR, with no module_declaration.
// On such trees supplement the parser with explicit, closed module ranges
// and named instance statements. Never treat an isolated call as an instance.
func (g *graph) recoverVerilog(index int, text string, moduleIDs map[int]int) error {
	seen := map[call]int{}
	for i, c := range g.calls {
		if g.refs[i].why == "instance" {
			seen[c]++
		}
	}

	var s scanner.Scanner
	s.Init(strings.NewReader(text))
	s.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanComments | scanner.SkipComments
	s.Error = func(*scanner.Scanner, string) {}
	s.IsIdentRune = func(r rune, i int) bool {
		return r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || i > 0 && (r == '$' || '0' <= r && r <= '9')
	}
	var mod node
	var instances []verilogToken
	var header, skip bool
	var depth, nameOffset int
	var branches []int
	var words [5]verilogToken
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		word := s.TokenText()
		if tok == '`' {
			// Macro bodies can contain whole declarations. Leave branches
			// available for indexing without expanding a directive.
			if s.Scan() != scanner.Ident {
				continue
			}
			word = ""
			switch directive := s.TokenText(); directive {
			case "define":
				skipDirective(&s)
			case "ifdef", "ifndef":
				branches = append(branches, depth)
				s.Scan()
			case "else", "elsif":
				// Alternatives may each open the same list of ports.
				if len(branches) != 0 {
					depth = branches[len(branches)-1]
					if depth == 0 {
						words = [5]verilogToken{}
					}
				}
				if directive == "elsif" {
					s.Scan()
				}
			case "endif":
				if len(branches) != 0 {
					branches = branches[:len(branches)-1]
				}
			case "undef", "include":
				s.Scan()
			default:
				tok, word = scanner.Ident, "`"+s.TokenText()
			}
			if word == "" {
				continue
			}
		}
		if tok == '\\' {
			// An escaped identifier may contain keywords and delimiters.
			for s.Peek() > ' ' {
				s.Next()
			}
			continue
		}
		if word == "module" || word == "macromodule" {
			mod = node{File: index, lang: verilogLang, Kind: "module_declaration", Line: s.Line, begin: s.Offset}
			instances = instances[:0]
			header, skip, depth = false, false, 0
			t := s.Scan()
			if t == scanner.Ident && (s.TokenText() == "automatic" || s.TokenText() == "static") {
				t = s.Scan()
			}
			macro := t == '`'
			if macro {
				t = s.Scan()
			}
			if t == scanner.Ident && len(s.TokenText()) <= 256 {
				mod.Name = s.TokenText()
				if macro {
					mod.Name = "`" + mod.Name
				}
				nameOffset = s.Offset
			}
			continue
		}
		if mod.Name == "" {
			continue
		}
		if word == "endmodule" {
			if header {
				id, ok := moduleIDs[nameOffset]
				if !ok {
					if len(g.Nodes) >= maxSymbols {
						return tooLarge
					}
					mod.stop, mod.End = s.Offset+len(word), s.Line
					id = len(g.Nodes)
					g.Nodes = append(g.Nodes, mod)
				}
				for _, instance := range instances {
					c := call{id, instance.line, instance.name}
					if seen[c] > 0 {
						seen[c]--
						continue
					}
					g.annotated(id, c.line, c.name, ref{why: recoveredInstance})
				}
			}
			mod.Name = ""
			continue
		}

		// Collapse balanced lists into one token. This bounds the history
		// even for a very long port list or a nested parameter expression.
		switch tok {
		case '(', '[', '{':
			depth++
			if depth != 1 || tok == '[' {
				continue
			}
		case ')', ']', '}':
			depth = max(0, depth-1)
			continue
		default:
			if depth != 0 {
				continue
			}
		}
		if tok == ';' || tok == ',' {
			if header && !skip && !g.namesOnly {
				if typ, ok := instanceType(words); ok {
					if len(instances) >= g.callLimit() {
						return tooLarge
					}
					instances = append(instances, typ)
				}
			}
			if tok == ';' {
				header, skip = true, false
			}
			words = [5]verilogToken{}
			continue
		}
		if word == "function" || word == "task" || word == "typedef" {
			skip = true
		}
		// In 'begin : label task_name();' the label is not a type.
		if len(word) > 256 || words[4].kind == ':' && (words[3].name == "begin" || words[3].name == "end" || words[3].name == "fork") {
			tok, word = 0, ""
		}
		copy(words[:], words[1:])
		words[4] = verilogToken{tok, word, s.Line}
	}
	return nil
}
