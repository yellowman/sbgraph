package main

import (
	"slices"
	"sort"
	"strings"
	"text/scanner"
)

const recoveredInstance = "instance (recovered)"

type verilogToken struct {
	kind         rune
	name         string
	line, column int
	offset       int
}

func (u *unit) recoveredSite(offset int) bool {
	index := sort.Search(len(u.RecoveredSites), func(index int) bool { return u.RecoveredSites[index][1] > offset })
	return index < len(u.RecoveredSites) && u.RecoveredSites[index][0] <= offset
}

func (u *unit) recordRecovery(start, end int) {
	last := len(u.RecoveredSites) - 1
	if last >= 0 && start <= u.RecoveredSites[last][1] {
		u.RecoveredSites[last][1] = max(end, u.RecoveredSites[last][1])
	} else {
		u.RecoveredSites = append(u.RecoveredSites, [2]int{start, end})
	}
}

func simpleHDLType(name string) bool {
	return name == "logic" || name == "reg" || name == "bit" || name == "wire"
}

func declarationName(words [5]verilogToken, aliases map[string]bool, continued bool) bool {
	if words[4].kind != scanner.Ident || !simpleName(words[4].name) || simpleHDLType(words[4].name) {
		return false
	}
	if continued && words[3].kind == 0 {
		return true
	}
	if !simpleHDLType(words[3].name) && !aliases[words[3].name] {
		return false
	}
	return words[2].kind == 0 || words[2].name == "end" || strings.HasPrefix(words[2].name, "`")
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
	return typ, typ.kind == scanner.Ident && candidateType(typ.name)
}

// A damaged tree can read "end task_name();" as a complete checker.
func candidateType(name string) bool {
	switch name {
	case "", "begin", "end", "else", "initial", "return", "assign",
		"always", "always_comb", "always_ff", "always_latch", "final",
		"disable", "wait", "repeat", "assert", "assume", "cover", "void",
		"fork", "join", "join_none", "join_any", "do", "endcase", "endtask", "endfunction":
		return false
	}
	return true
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
	u := &g.units[index]
	unnamed := map[[2]int]int{}
	for i, s := range u.Instances {
		if s.Scope == "" {
			unnamed[[2]int{s.NameLine, s.Column}] = i
		}
	}
	seen := map[call]int{}
	for _, c := range g.calls {
		if c.hint().why == "instance" {
			seen[c.call]++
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
	type item struct {
		instanceFact
		additional bool
	}
	var instances []item
	var previous verilogToken
	var header, skip bool
	var depth, nameOffset int
	type block struct{ prefix, start int }
	type position struct {
		depth  int
		blocks []block
		scope  string
	}
	var blocks []block
	byOffset := make(map[int]int)
	for index, parsed := range u.GenerateBlocks {
		byOffset[parsed.Start] = index
	}
	var recovered []generateBlock
	var extraDecls, functions []int
	for index, item := range g.Nodes {
		if item.Kind == "function_body_declaration" || item.Kind == "task_body_declaration" {
			functions = append(functions, index)
		}
	}
	var continued bool
	var aliases map[string]bool
	var subroutine string
	var scope string
	var branches []position
	var words [5]verilogToken
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		word := s.TokenText()
		column := s.Column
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
				if len(branches) >= 256 {
					return exceeded("directive_depth", len(branches)+1, 256).at("", s.Line)
				}
				branches = append(branches, position{depth, slices.Clone(blocks), scope})
				s.Scan()
			case "else", "elsif":
				// Alternatives may each open the same list of ports.
				if len(branches) != 0 {
					p := branches[len(branches)-1]
					depth, blocks, scope = p.depth, slices.Clone(p.blocks), p.scope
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
			recovered = recovered[:0]
			aliases, continued, subroutine = make(map[string]bool), false, ""
			previous, blocks, scope = verilogToken{}, nil, ""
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
		switch word {
		case "function", "task":
			subroutine = word
		case "endfunction", "endtask":
			if subroutine != "" && word == "end"+subroutine {
				for len(functions) > 0 && g.Nodes[functions[0]].begin < s.Offset {
					body := &g.Nodes[functions[0]]
					functions = functions[1:]
					if body.Kind == subroutine+"_body_declaration" && body.End > s.Line && len(branches) == 0 {
						u.recordRecovery(s.Offset+len(word), body.stop)
						body.stop, body.End = s.Offset+len(word), s.Line
					}
				}
				subroutine = ""
			}
		}
		if word == "endmodule" {
			if header {
				for _, candidate := range recovered {
					if pos, ok := byOffset[candidate.Start]; ok {
						parsed := u.GenerateBlocks[pos]
						if parsed.Owner == candidate.Owner && (parsed.End != candidate.End || parsed.Scope != candidate.Scope) {
							u.GenerateBlocks[pos] = candidate
						}
					} else {
						if len(u.GenerateBlocks) >= maxCalls {
							return exceeded("generate_blocks", len(u.GenerateBlocks)+1, maxCalls).at("", s.Line)
						}
						byOffset[candidate.Start] = len(u.GenerateBlocks)
						u.GenerateBlocks = append(u.GenerateBlocks, candidate)
					}
				}
				id, ok := moduleIDs[nameOffset]
				if !ok {
					if len(g.Nodes) >= maxSymbols {
						return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at("", s.Line)
					}
					mod.stop, mod.End = s.Offset+len(word), s.Line
					id = len(g.Nodes)
					g.Nodes = append(g.Nodes, mod)
				}
				var parsed bool
				for _, instance := range instances {
					if !instance.additional {
						c := call{id, instance.Line, instance.Type}
						parsed = seen[c] > 0
						if parsed {
							seen[c]--
						} else {
							g.annotated(id, c.line, c.name, ref{why: recoveredInstance})
						}
					}
					if parsed && instance.Scope != "" {
						// The instance may survive while a generate ancestor
						// was lost. Require the exact name position and type.
						if j, ok := unnamed[[2]int{instance.NameLine, instance.Column}]; ok {
							s := &u.Instances[j]
							if s.Type == instance.Type && s.Name == instance.Name && s.Owner == mod.Name {
								s.Scope, s.Recovered = instance.Scope, true
							}
						}
					} else if !parsed {
						instance.OwnerLine = g.Nodes[id].Line
						if len(u.Instances) >= maxCalls {
							return exceeded("file_instances", len(u.Instances)+1, maxCalls).at("", s.Line)
						}
						u.Instances = append(u.Instances, instance.instanceFact)
					}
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
			simpleAlias := words[2].name == "typedef" && simpleHDLType(words[3].name)
			enumAlias := words[0].name == "typedef" && words[1].name == "enum" && simpleHDLType(words[2].name) && words[3].kind == '{'
			if tok == ';' && (simpleAlias || enumAlias) && words[4].kind == scanner.Ident && len(aliases) < maxSymbols {
				aliases[words[4].name] = true
			}
			isDecl := header && !skip && !g.namesOnly && subroutine == "" && declarationName(words, aliases, continued)
			if isDecl {
				offset := words[4].offset
				if _, ok := slices.BinarySearch(u.VerilogDecls, offset); !ok {
					if len(u.VerilogDecls)+len(extraDecls) >= maxCalls {
						return exceeded("verilog_declarations", len(u.VerilogDecls)+len(extraDecls)+1, maxCalls).at("", s.Line)
					}
					extraDecls = append(extraDecls, offset)
					u.recordRecovery(offset, offset+1)
				}
			}
			continued = isDecl && tok == ','
			if header && !skip && !g.namesOnly {
				typ, ok := instanceType(words)
				additional := !ok && previous.name != "" && words[2].kind == 0 && words[3].kind == scanner.Ident && words[4].kind == '('
				if additional {
					typ = previous
				}
				if ok || additional {
					if len(instances) >= g.callLimit() {
						return exceeded("recovered_instances", len(instances)+1, g.callLimit()).at("", s.Line)
					}
					name := words[3]
					instances = append(instances, item{instanceFact{Owner: mod.Name, Type: typ.name, Name: name.name, Scope: scope, Line: typ.line, NameLine: name.line, Column: name.column, Recovered: true}, additional})
				}
				previous = typ
			}
			if tok == ';' {
				header, skip = true, false
				previous = verilogToken{}
			}
			words = [5]verilogToken{}
			continue
		}
		if word == "function" || word == "task" || word == "typedef" {
			skip = true
		}
		if word == "begin" {
			if len(blocks) >= 256 {
				return exceeded("block_depth", len(blocks)+1, 256).at("", s.Line)
			}
			blocks = append(blocks, block{len(scope), s.Offset})
		} else if word == "end" && len(blocks) > 0 {
			open := blocks[len(blocks)-1]
			if !g.namesOnly && len(scope) > open.prefix {
				if len(recovered) >= maxCalls {
					return exceeded("generate_blocks", len(recovered)+1, maxCalls).at("", s.Line)
				}
				recovered = append(recovered, generateBlock{mod.Name, scope, open.start, s.Offset + len(word), true})
			}
			scope = scope[:open.prefix]
			blocks = blocks[:len(blocks)-1]
		} else if words[4].kind == ':' && words[3].name == "begin" && tok == scanner.Ident && len(word) <= 256 {
			if scope != "" {
				scope += "."
			}
			scope += word
		}
		// In 'begin : label task_name();' the label is not a type.
		if len(word) > 256 || words[4].kind == ':' && (words[3].name == "begin" || words[3].name == "end" || words[3].name == "fork") {
			tok, word = 0, ""
		}
		copy(words[:], words[1:])
		words[4] = verilogToken{tok, word, s.Line, column, s.Offset}
	}
	if len(extraDecls) > 0 {
		u.VerilogDecls = append(u.VerilogDecls, extraDecls...)
		slices.Sort(u.VerilogDecls)
	}
	slices.SortFunc(u.GenerateBlocks, func(a, b generateBlock) int { return a.Start - b.Start })
	return nil
}
