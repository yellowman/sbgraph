package main

import (
	"regexp"
	"strings"
)

var (
	asmEntry    = regexp.MustCompile(`^(?:N?ENTRY|ALTENTRY|LEAF|NON_LEAF|ENTRY_NP|SYM_FUNC_START(?:_LOCAL)?)\(([a-zA-Z_.$][a-zA-Z_0-9.$]*)`)
	asmSymbol   = regexp.MustCompile("^[a-zA-Z_$?@.][a-zA-Z0-9_.$?@]*$")
	asmRegister = regexp.MustCompile("(?i)^(?:[er]?(?:[abcd]x|[sd]i|[sb]p)|[rxw][0-9]+[dwb]?|lr|pc|sp|ra|zero|[ast][0-9]+|\\$[a-z0-9]+)$")
	asmBlock    = regexp.MustCompile(`(?s)/\*.*?(?:\*/|$)`)
)

func asmFields(line string) []string {
	for _, sep := range []string{"//", ";", "#", " @", "!"} {
		if i := strings.Index(line, sep); i >= 0 {
			line = line[:i]
		}
	}
	return strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == ',' })
}

func asmTarget(fields []string) string {
	if len(fields) < 2 {
		return ""
	}
	op := strings.ToLower(fields[0])
	dest := fields[1]
	switch op {
	case "jmp", "jmpq", "b", "tail", "call", "callq", "calll", "lcall", "rcall", "bl", "blx", "bl.w", "blx.w", "bal", "bsr", "bsr.w", "bsr.l", "jsr", "brasl", "balr", "jsl", "c.jal":
		if len(fields) > 2 && (op == "brasl" || op == "balr" || strings.EqualFold(dest, "near") || strings.EqualFold(dest, "far")) {
			dest = fields[len(fields)-1]
		}
	case "jal":
		if len(fields) > 2 {
			if fields[1] == "zero" || fields[1] == "x0" {
				return ""
			}
			dest = fields[2]
		}
	case "jbsr":
	default:
		return ""
	}
	dest = strings.TrimSuffix(strings.TrimSuffix(dest, "@PLT"), "@plt")
	if strings.HasPrefix(dest, "_C_LABEL(") {
		dest = strings.TrimSuffix(strings.TrimPrefix(dest, "_C_LABEL("), ")")
	}
	dest = strings.TrimSuffix(strings.TrimPrefix(dest, "·"), "(SB)")
	if !asmSymbol.MatchString(dest) || asmRegister.MatchString(dest) {
		return ""
	}
	return dest
}

func asmLocal(s string) bool {
	return strings.HasPrefix(s, ".") || strings.HasPrefix(s, "@@") || strings.HasPrefix(s, "$") || !asmSymbol.MatchString(s)
}

// Take procedure boundaries from directives when available. In plain label
// syntax, keep branch targets inside a procedure and exclude data sections.
func (g *graph) readAsm(index int, text string) error {
	text = asmBlock.ReplaceAllStringFunc(text, func(s string) string { return " " + strings.Repeat("\n", strings.Count(s, "\n")) })
	named, branch := map[string]bool{}, map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		f := asmFields(line)
		if len(f) < 2 {
			continue
		}
		op := strings.ToLower(f[0])
		switch op {
		case ".type":
			if len(f) > 2 && strings.Contains(strings.ToLower(f[2]), "function") {
				named[f[1]] = true
			}
		case "global", "public", ".global", ".globl", ".ent", ".thumb_func":
			named[f[1]] = true
		default:
			if target := asmTarget(f); target != "" {
				named[target] = true
			} else if strings.HasPrefix(op, "j") || strings.HasPrefix(op, "b") {
				branch[f[len(f)-1]] = true
			}
		}
	}
	current := -1
	end := func(line int) {
		if current >= 0 {
			g.Nodes[current].End = max(line, g.Nodes[current].Line)
			current = -1
		}
	}
	code, explicit := true, false
	line := 0
	for raw := range strings.SplitSeq(text, "\n") {
		line++
		f := asmFields(raw)
		if len(f) == 0 {
			continue
		}
		op := strings.ToLower(f[0])
		switch op {
		case ".text", ".code", "code":
			code = true
			continue
		case ".data", ".rodata", ".bss", ".const", "data":
			end(line - 1)
			code = false
			continue
		case ".section", "section", "segment":
			end(line - 1)
			code = len(f) > 1 && (strings.Contains(strings.ToLower(f[1]), "text") || strings.Contains(strings.ToLower(f[1]), "code"))
			continue
		case ".size", ".end", ".endfunc", ".cfi_endproc", "endp", "end", "endproc":
			end(line)
			explicit = false
			continue
		}
		if strings.HasPrefix(op, "end(") || strings.HasPrefix(op, "sym_func_end(") {
			end(line)
			explicit = false
			continue
		}
		if !code {
			continue
		}
		name := ""
		lang := native
		switch {
		case asmEntry.MatchString(f[0]):
			name = asmEntry.FindStringSubmatch(f[0])[1]
			explicit = true
			f = nil
		case len(f) > 1 && strings.EqualFold(f[1], "ENDP"):
			end(line)
			explicit = false
			continue
		case len(f) > 1 && strings.EqualFold(f[1], "PROC"):
			name = f[0]
			explicit = true
			f = nil
		case op == "text" && len(f) > 1 && strings.HasSuffix(f[1], "(SB)"):
			name = strings.TrimPrefix(strings.TrimSuffix(f[1], "(SB)"), "·")
			lang = golang
			explicit = true
			f = nil
		case strings.HasSuffix(f[0], ":"):
			label := strings.TrimRight(f[0], ":")
			f = f[1:]
			if !asmLocal(label) && (named[label] || current < 0 || (!explicit && !branch[label])) {
				name = label
				explicit = false
			}
		}
		if name != "" {
			end(line - 1)
			if len(g.Nodes) >= maxSymbols {
				return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at("", line)
			}
			current = len(g.Nodes)
			g.Nodes = append(g.Nodes, node{File: index, Line: line, Name: name, lang: lang})
		}
		if current >= 0 {
			if target := asmTarget(f); target != "" {
				switch strings.ToLower(f[0]) {
				case "jmp", "jmpq", "b", "tail":
					if target != g.Nodes[current].Name {
						g.annotated(current, line, target, ref{why: "tail"})
					}
				default:
					g.addCall(current, line, target)
				}
			}
		}
	}
	if strings.HasSuffix(text, "\n") {
		line--
	}
	end(line)
	return nil
}
