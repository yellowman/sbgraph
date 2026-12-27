package main

import (
	"regexp"
	"sort"
	"strings"
	"text/scanner"
)

// Keep source order. A later undef or replacement must never change an
// earlier call. Only identifier aliases and simple forwarding calls can
// produce graph edges. Other definitions still shadow earlier aliases.
type macroDef struct {
	Line        int
	Target      string `json:",omitempty"`
	Conditional bool   `json:",omitempty"`
	Function    bool   `json:",omitempty"`
	Undef       bool   `json:",omitempty"`
}
type includeSite struct {
	Line        int
	Path        string
	Conditional bool `json:",omitempty"`
}

func directiveMark(ext string) rune {
	if extensions[ext] == verilogLang {
		return '`'
	}
	switch ext {
	case ".c", ".h", ".cc", ".cu", ".cuh", ".metal", ".cpp", ".cxx", ".c++", ".hpp", ".hh", ".hxx", ".h++", ".ipp", ".tpp", ".inl", ".s":
		return '#'
	}
	return 0
}

var macroName = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9$]*`)
var ifDefined = regexp.MustCompile(`^(!?)\s*defined(?:\s*\(\s*(\w+)\s*\)|\s+(\w+))$`)
var callBody = regexp.MustCompile(`^([A-Za-z_]\w*)\s*\([^()#;]*\)$`)
var headerDefine = regexp.MustCompile("^[ \\t]*[#`][ \\t]*define[ \\t]+(\\w+)\\b")
var quotedInclude = regexp.MustCompile(`^["<]([^">]+)[">]`)

func simpleName(s string) bool {
	return len(s) > 0 && len(s) <= 256 && macroName.FindString(s) == s
}

func macroTarget(body string, hdl bool) (string, bool) {
	function := strings.HasPrefix(body, "(")
	var args string
	if function {
		end := strings.IndexByte(body, ')')
		if end < 0 {
			return "", true
		}
		args, body = body[1:end], body[end+1:]
	}
	body = strings.TrimSpace(body)
	if function {
		m := callBody.FindStringSubmatch(body)
		if m == nil || hdl {
			return "", true
		}
		for a := range strings.SplitSeq(args, ",") {
			if strings.TrimSpace(a) == m[1] {
				return "", true
			}
		}
		return strings.Clone(m[1]), true
	}
	// In Verilog only an explicit backtick is another expansion.
	if simpleName(body) || hdl && strings.HasPrefix(body, "`") && simpleName(body[1:]) {
		return strings.Clone(body), false
	}
	return "", false
}

func (u *unit) localMacro(name string, line int) (macroDef, bool) {
	list := u.Macros[name]
	i := sort.Search(len(list), func(i int) bool { return list[i].Line >= line })
	if i == 0 {
		return macroDef{}, false
	}
	return list[i-1], true
}

func (u *unit) condition(op, arg string, line int, r request) (take, known bool) {
	if op == "else" {
		return true, true
	}
	neg := op == "ifndef"
	testValue := false
	if op == "if" || op == "elif" {
		if m := ifDefined.FindStringSubmatch(arg); m != nil {
			neg, arg = m[1] == "!", m[2]+m[3]
		} else {
			neg = strings.HasPrefix(arg, "!")
			arg = strings.TrimSpace(strings.TrimPrefix(arg, "!"))
			if arg == "0" || arg == "1" {
				return (arg == "1") != neg, true
			}
			testValue = true
		}
	}
	if !simpleName(arg) {
		return false, false
	}
	v, ok := r.Defines[arg]
	if d, found := u.localMacro(arg, line); found {
		if d.Conditional || testValue && !d.Undef {
			return false, false
		}
		v, ok = !d.Undef, true
	} else if testValue && v {
		switch r.Values[arg] {
		case "0":
			v = false
		case "", "1":
		default:
			return false, false
		}
	}
	return v != neg, ok
}

type branch struct {
	outer, conditional, possible, uncertain bool
}

// Preserve all byte offsets (including CRLF) used by the parsers and flow.
// Leave unknown alternatives visible but do not pick a definition from one
// of them merely because it occurs last in the input.
func (u *unit) preprocess(ext, text string, r request) string {
	return u.scanDirectives(ext, text, r, nil)
}

func (u *unit) scanDirectives(ext, text string, r request, emit func(macroSite)) string {
	mark := directiveMark(ext)
	if mark == 0 || emit == nil && !strings.ContainsRune(text, mark) {
		return text
	}
	var s scanner.Scanner
	s.Init(strings.NewReader(text))
	s.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanComments | scanner.SkipComments
	if mark == '#' {
		s.Mode |= scanner.ScanChars
	}
	s.Error = func(*scanner.Scanner, string) {}
	var masked []byte
	blank := func(start, end int) {
		if emit != nil {
			return
		}
		if masked == nil {
			masked = []byte(text)
		}
		for ; start < end; start++ {
			if masked[start] != '\n' && masked[start] != '\r' {
				masked[start] = ' '
			}
		}
	}
	var stack []branch
	on, maybe := true, false
	off := 0
	first := true
	for t := s.Scan(); t != scanner.EOF; t = s.Scan() {
		initial := first
		first = false
		if t != mark {
			if emit != nil && on && mark == '#' && t == scanner.Ident && s.TokenText() == r.Symbol {
				emit(macroSite{Kind: "use", Name: r.Symbol, Line: s.Line, Column: s.Column, Conditional: maybe})
			}
			continue
		}
		begin, line, column := s.Offset, s.Line, s.Column
		if mark == '#' && strings.TrimSpace(text[begin-s.Column+1:begin]) != "" {
			continue
		}
		if s.Scan() != scanner.Ident || s.Line != line {
			continue
		}
		op := s.TokenText()
		switch op {
		case "ifdef", "ifndef", "if", "elsif", "elif", "else", "endif", "define", "undef", "include":
		default:
			if emit != nil && on && mark == '`' && op == r.Symbol {
				emit(macroSite{Kind: "use", Name: "`" + op, Line: line, Column: column, Conditional: maybe})
			}
			continue
		}
		start := s.Offset + len(op)
		skipDirective(&s)
		end := s.Pos().Offset
		arg := text[start:end]
		if strings.Contains(arg, "\\") {
			arg = strings.ReplaceAll(strings.ReplaceAll(arg, "\\\r\n", ""), "\\\n", "")
		}
		arg, _, _ = strings.Cut(arg, "//")
		arg, _, _ = strings.Cut(arg, "/*")
		arg = strings.TrimSpace(arg)
		if op == "include" || op == "define" || op == "undef" {
			if !on {
				continue
			}
			if op == "include" {
				if m := quotedInclude.FindStringSubmatch(arg); m != nil && len(m[1]) <= 4096 && len(u.Includes) < 4096 {
					path := strings.Clone(m[1])
					u.Includes = append(u.Includes, includeSite{line, path, maybe})
					u.Imports = append(u.Imports, path)
				}
				continue
			}
			name := macroName.FindString(arg)
			if !simpleName(name) {
				continue
			}
			d := macroDef{Line: line, Conditional: maybe, Undef: op == "undef"}
			if !d.Undef && len(arg) <= 4096 {
				d.Target, d.Function = macroTarget(arg[len(name):], mark == '`')
			}
			if u.Macros == nil {
				u.Macros = map[string][]macroDef{}
			}
			name = strings.Clone(name)
			u.Macros[name] = append(u.Macros[name], d)
			if emit != nil && (name == r.Symbol || r.Symbol == "" && op == "define") {
				body := strings.TrimSpace(arg[len(name):])
				if len(body) > 256 {
					body = body[:256] + "..."
				}
				emit(macroSite{Kind: op, Name: name, Line: line, Column: column, Conditional: maybe, Body: strings.Clone(body), Target: d.Target})
			}
			continue
		}
		if op == "ifdef" || op == "ifndef" || op == "if" {
			stack = append(stack, branch{outer: on, conditional: maybe, possible: true})
		}
		if len(stack) == 0 {
			continue
		}
		b := &stack[len(stack)-1]
		wasOn := on
		if op == "endif" {
			on, maybe = b.outer, b.conditional
			stack = stack[:len(stack)-1]
		} else {
			take, known := u.condition(op, arg, line, r)
			// A conventional outer include guard denotes the first
			// inclusion unless the build explicitly supplies its flag.
			if initial && !known && op == "ifndef" {
				if m := headerDefine.FindStringSubmatch(strings.TrimLeft(text[end:], " \t\r\n")); m != nil && m[1] == arg {
					take, known = true, true
				}
			}
			on = b.outer && b.possible && (take || !known)
			b.uncertain = b.uncertain || !known
			maybe = b.conditional || b.uncertain
			b.possible = b.possible && !(known && take)
		}
		switch {
		case wasOn && !on:
			off = begin
		case !wasOn && on:
			blank(off, end)
		case wasOn && on && !b.uncertain:
			blank(begin, end)
		}
	}
	if !on {
		blank(off, len(text))
	}
	if masked != nil {
		return string(masked)
	}
	return text
}
