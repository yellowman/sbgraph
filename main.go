// Command sbgraph builds a bounded in-memory call graph from a single stream
// of JSON source files. Paths are labels, never opened by the helper.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"text/scanner"
	"time"
)

const (
	maxFiles   = 2048
	maxBytes   = 32_000_000
	maxSymbols = 80000
	maxCalls   = 400000
	maxEdges   = 250000
)

type file struct{ Path, Text string }
type family int

const (
	native family = iota // C, C++ and assembly can share linker symbols.
	golang
	javascript
	java
	python
	ruby
	perl
	ada
	fortran
)

type node struct {
	begin, stop     int
	Signature       string `json:",omitempty"`
	File, Line, End int
	Name            string
	Macro           *macroRef `json:",omitempty"`
	arity           int
	local           bool
	lang            family
	Kind            string `json:",omitempty"`
	Owner           string `json:",omitempty"`
}
type call struct {
	from, line int
	name       string
}

// Keep optional resolution evidence with its call across file merges.
// The embedded call remains the identity used for Verilog deduplication.
type callSite struct {
	call
	evidence *ref
}

func (c *callSite) setHint(h ref) {
	if h != (ref{}) {
		value := h
		c.evidence = &value
	}
}

func (c callSite) hint() ref {
	if c.evidence == nil {
		return ref{}
	}
	return *c.evidence
}

type graph struct {
	programs                    programs
	diagnostics                 *request
	Program                     string   `json:",omitempty"`
	EffectiveFlags              []string `json:",omitempty"`
	NextOffset                  int      `json:",omitempty"`
	unexpanded, missingBindings int
	Findings                    []finding      `json:",omitempty"`
	Location                    *endpoint      `json:",omitempty"`
	Instances                   []instanceSite `json:",omitempty"`
	SourceSHA256                map[int]string `json:",omitempty"`
	Macros                      []macroSite    `json:",omitempty"`
	Matches                     []match        `json:",omitempty"`
	Total                       int            `json:",omitempty"`
	Flow                        []flowSite     `json:",omitempty"`
	flowOffsets                 []int
	flowFields                  []string
	Clipped                     bool           `json:",omitempty"`
	Cache                       map[int][]byte `json:",omitempty"`
	Dependencies                [][2]int       `json:",omitempty"`
	Nodes                       []node
	Edges                       [][3]int // caller, callee, call line
	calls                       []callSite
	modules                     []string
	paths                       []string
	Excluded                    []int `json:",omitempty"`
	Skipped                     []int `json:",omitempty"`
	units                       []unit
	macroIDs                    map[string]uint32
	Hints                       map[int]string `json:",omitempty"`
	Unresolved                  int            `json:",omitempty"`
	large                       bool
	namesOnly                   bool
	pointers                    map[string][]callbackTarget
}

var tooLarge = errors.New("graph limit exceeded")

func (g *graph) addCall(from, line int, name string) {
	if !g.namesOnly && len(g.calls) <= g.callLimit() {
		g.calls = append(g.calls, callSite{call: call{from, line, name}})
	}
}

func key(lang family, name string) string {
	if lang == sqlLang || lang == vhdlLang || lang == ada || lang == fortran {
		return strings.ToLower(name)
	}
	return name
}

// Track direct calls and simple local and struct callback assignments.
func cNonCallee(word string) bool {
	switch word {
	case "if", "else", "for", "while", "switch", "case", "return", "sizeof", "_Alignof", "_Generic", "_Static_assert", "typeof", "__typeof__", "__attribute__", "__alignof__", "do":
		return true
	}
	return false
}

func (g *graph) readC(index int, text string) error {
	var s scanner.Scanner
	s.Init(strings.NewReader(text))
	s.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanChars | scanner.ScanComments | scanner.SkipComments
	s.Error = func(*scanner.Scanner, string) {}
	var name, prev, prior string
	var history [4]string
	var pointer, rhs, lhs, initializer string
	globals := map[string]string{}
	types := map[string]string{}
	lookup := func(name string) string {
		if local := types[name]; local != "" {
			return local
		}
		return globals[name]
	}
	receiver := func() string {
		if prior == ">" {
			return lookup(history[0])
		}
		return lookup(history[1])
	}
	aliases := map[string]string{}
	params := map[string]string{}
	var param uint32
	var args []cArgs
	var begin, prevOffset int
	var line, start, depth, parens, body, skip int
	var local, assigned bool
	lines := strings.Split(text, "\n")
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		if s.Line <= skip {
			continue
		}
		if tok == '#' {
			skip = s.Line
			for skip < len(lines) && strings.HasSuffix(strings.TrimSpace(lines[skip-1]), "\\") {
				skip++
			}
			continue
		}
		word := s.TokenText()
		if !g.namesOnly {
			if tok == scanner.Ident {
				scope := types
				if depth == 0 && parens == 0 {
					scope = globals
				}
				if prior == "struct" {
					scope[word] = prev
				} else if prev == "*" && history[1] == "struct" {
					scope[word] = prior
				}
			}
			if tok == '=' && depth == 0 {
				initializer = lookup(prev)
			}
			if tok == ';' && depth == 0 {
				initializer = ""
			}
			if rhs != "" {
				if tok == ';' || tok == ',' || tok == '}' {
					if strings.HasPrefix(lhs, ".") {
						g.bind(lhs, rhs)
						if initializer != "" {
							g.bind(initializer+lhs, rhs)
						}
					} else if body >= 0 && depth > 0 {
						aliases[lhs] = rhs
					}
				}
				lhs, rhs = "", ""
			}
			if tok == '=' && prior != "=" && prev != "=" {
				switch {
				case prior == "." || (prior == ">" && history[1] == "-"):
					lhs = "." + prev
				case pointer != "":
					lhs = pointer
				case line > 0 && body >= 0 && depth > 0:
					lhs = prev
				}
			} else if lhs != "" && tok != '&' {
				if tok == scanner.Ident {
					rhs = word
				} else {
					lhs = ""
				}
			}
			if tok == ')' && prior == "*" && history[1] == "(" && line > 0 {
				pointer = prev
				if depth == 0 && parens == 2 && name != "" && param < 32 {
					params[prev] = cbSlot(native, name, param)
				}
			}
			if tok == ';' || tok == '{' || tok == '}' {
				pointer = ""
			}
		}
		if depth == 0 {
			switch tok {
			case ',':
				if parens == 1 {
					param++
				}
			case '=':
				if parens == 0 {
					assigned = true
				}
			case ';':
				name = ""
				local = false
				assigned = false
				parens = 0
			case '(':
				if parens == 0 && name == "" && line > 0 && !assigned && prev != "__attribute__" && prev != "sizeof" {
					if !strings.HasPrefix(prev, "RB_GENERATE") && !strings.HasPrefix(prev, "RB_PROTOTYPE") {
						clear(params)
						param = 0
						name, start = prev, line
						begin = prevOffset
					}
				}
				parens++
			case ')':
				if parens > 0 {
					parens--
				}
			case '{':
				depth = 1
				body = -1
				if name != "" && !assigned && parens == 0 {
					if len(g.Nodes) >= maxSymbols {
						return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at("", start)
					}
					clear(aliases)
					args = args[:0]
					body = len(g.Nodes)
					g.Nodes = append(g.Nodes, node{File: index, Line: start, begin: begin, Name: name, local: local, lang: native})
				}
				name = ""
				local = false
				assigned = false
				parens = 0
			case scanner.Ident:
				if word == "static" && parens == 0 {
					local = true
				}
			}
		} else {
			if body >= 0 && !g.namesOnly {
				if len(args) > 0 {
					args[len(args)-1].accept(g, tok, word)
				}
				if tok == '(' {
					if len(args) > 256 {
						return exceeded("call_depth", len(args), 256).at("", s.Line)
					}
					callee := ""
					if line > 0 {
						callee = prev
					}
					args = append(args, cArgs{name: callee})
				} else if tok == ')' && len(args) > 0 {
					args = args[:len(args)-1]
				}
			}
			switch tok {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 && body >= 0 {
					g.Nodes[body].End = s.Line
					g.Nodes[body].stop = s.Offset + 1
					clear(types)

				}
			case '(':
				if body >= 0 {
					switch {
					case line > 0 && (prior == "." || (prior == ">" && history[1] == "-")):
						g.annotated(body, line, "."+prev, ref{why: "field", owner: receiver()})
					case line > 0 && params[prev] != "":
						g.annotated(body, line, params[prev], ref{why: "parameter"})
					case prev == ")" && history[1] == "*" && history[0] == "(" && params[prior] != "":
						g.annotated(body, s.Line, params[prior], ref{why: "parameter"})
					case line > 0 && aliases[prev] != "":
						g.annotated(body, line, aliases[prev], ref{why: "pointer"})
					case line > 0:
						g.addCall(body, line, prev)
					case prev == ")" && history[1] == "*" && history[0] == "(" && aliases[prior] != "":
						g.annotated(body, s.Line, aliases[prior], ref{why: "pointer"})
					}
				}
			}
		}
		history = [4]string{history[1], prior, prev, word}
		prior, prev = prev, word
		line = 0
		if tok == scanner.Ident && !cNonCallee(word) {
			line = s.Line
			prevOffset = s.Offset
		}
	}
	if depth > 0 && body >= 0 {
		g.Nodes = g.Nodes[:body]
		for len(g.calls) > 0 && g.calls[len(g.calls)-1].from == body {
			g.calls = g.calls[:len(g.calls)-1]
		}
	}
	return nil
}

func goType(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return goType(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.IndexExpr:
		return goType(t.X)
	}
	return ""
}

func (g *graph) readGo(index int, text string) error {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "", text, parser.SkipObjectResolution)
	if err != nil {
		return errors.New("incomplete Go source")
	}
	if !g.namesOnly {
		g.units[index].goInterfaces(f)
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if len(g.Nodes) >= maxSymbols {
			return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at("", fs.PositionFor(fn.Pos(), false).Line)
		}
		id := len(g.Nodes)
		g.Nodes = append(g.Nodes, node{File: index, begin: fs.PositionFor(fn.Pos(), false).Offset, stop: fs.PositionFor(fn.End(), false).Offset, Line: fs.PositionFor(fn.Pos(), false).Line, End: fs.PositionFor(fn.End(), false).Line, Name: fn.Name.Name, lang: golang})
		types := map[string]string{}
		if fn.Recv != nil && len(fn.Recv.List) > 0 {
			g.Nodes[id].Owner = goType(fn.Recv.List[0].Type)
			g.Nodes[id].Signature = goSignature(fn.Type)
		}
		if g.namesOnly {
			continue
		}
		for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params} {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				for _, v := range field.Names {
					types[v.Name] = goType(field.Type)
				}
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if v, ok := n.(*ast.ValueSpec); ok && v.Type != nil {
				for _, name := range v.Names {
					types[name.Name] = goType(v.Type)
				}
			}
			if a, ok := n.(*ast.AssignStmt); ok && len(a.Lhs) == len(a.Rhs) {
				for i, l := range a.Lhs {
					if dst, ok := l.(*ast.Ident); ok {
						rhs := a.Rhs[i]
						if addr, ok := rhs.(*ast.UnaryExpr); ok && addr.Op == token.AND {
							rhs = addr.X
						}
						switch v := rhs.(type) {
						case *ast.CompositeLit:
							types[dst.Name] = goType(v.Type)
						case *ast.Ident:
							types[dst.Name] = types[v.Name]
						}
					}
				}
			}
			if c, ok := n.(*ast.CallExpr); ok {
				var ident *ast.Ident
				var info ref
				fun := c.Fun
				switch v := fun.(type) {
				case *ast.IndexExpr:
					fun = v.X
				case *ast.IndexListExpr:
					fun = v.X
				}
				switch x := fun.(type) {
				case *ast.Ident:
					ident = x
				case *ast.SelectorExpr:
					ident = x.Sel
					info.why = "member"
					if obj, ok := x.X.(*ast.Ident); ok && types[obj.Name] != "" {
						info = ref{owner: types[obj.Name], why: "receiver"}
					}
				}
				if ident != nil {
					g.annotated(id, fs.PositionFor(ident.Pos(), false).Line, ident.Name, info)
				}
			}
			return true
		})
	}
	return nil
}

const hdlFactsVersion = "generate-v3"

func (r request) verilogProfile() string {
	flags, _ := json.Marshal([]any{r.Defines, r.Values})
	return fmt.Sprintf("%s:%x", hdlFactsVersion, sha256.Sum256(flags))
}

func (g *graph) parse(f file, req request) error {
	i := 0
	var err error
	first := len(g.Nodes)
	ext := strings.ToLower(filepath.Ext(f.Path))
	if req.Action == "outline" && outlineOnly(ext) {
		return g.outlineDocument(f, ext)
	}
	u := unit{}
	if extensions[ext] == verilogLang && !g.namesOnly {
		u.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(f.Text)))
		u.VerilogProfile = req.verilogProfile()
	}
	if !g.namesOnly || len(req.Defines) > 0 || directiveMark(ext) != 0 {
		f.Text = u.scan(ext, f.Text, req)
	}
	g.units = append(g.units, u)
	if u.Excluded {
		return nil
	}
	switch ext {
	case ".c", ".h":
		if ext == ".h" && (strings.Contains(f.Text, "class ") || strings.Contains(f.Text, "namespace ") || strings.Contains(f.Text, "template<")) {
			err = g.readSyntax(i, f.Text, native)
		} else {
			err = g.readC(i, f.Text)
		}
	case ".js", ".jsx", ".mjs", ".cjs":
		err = g.readSyntax(i, f.Text, javascript)
	case ".metal", ".cu", ".cuh":
		err = g.readSyntax(i, gpuSource(f.Text, ext == ".metal"), native)
	case ".cpp", ".cc", ".cxx", ".c++", ".hpp", ".hh", ".hxx", ".h++", ".ipp", ".tpp", ".inl":
		err = g.readSyntax(i, f.Text, native)
	case ".py", ".pyw", ".pyi":
		err = g.readSyntax(i, f.Text, python)
	case ".rb", ".rake", ".gemspec":
		err = g.readSyntax(i, f.Text, ruby)
	case ".pl", ".pm", ".t", ".psgi":
		err = g.readSyntax(i, f.Text, perl)
	case ".ads", ".adb", ".ada":
		err = g.readSyntax(i, f.Text, ada)
	case ".f", ".for", ".ftn", ".f77", ".f90", ".f95", ".f03", ".f08", ".f18":
		err = g.readSyntax(i, f.Text, fortran)
	case ".java":
		err = g.readSyntax(i, f.Text, java)
	case ".s", ".asm", ".nasm", ".masm", ".gas", ".inc", ".sx":
		err = g.readAsm(i, f.Text)
	case ".go":
		err = g.readGo(i, f.Text)
	default:
		if lang, ok := extensions[ext]; ok {
			err = g.readSyntax(i, f.Text, lang)
		} else {
			return errors.New("unsupported source")
		}
	}
	if err != nil {
		return sourceError(f.Path, err)
	}
	// A static header definition can be compiled into any including unit.
	// Keep it as a by-name candidate unless a file-local definition wins.
	switch ext {
	case ".h", ".cuh", ".hpp", ".hh", ".hxx", ".h++", ".ipp", ".tpp", ".inl":
		for j := first; j < len(g.Nodes); j++ {
			g.Nodes[j].local = false
		}
	}
	return nil
}
func run(r io.Reader, w io.Writer) error { return runIndex(r, w, nil) }
func runIndex(r io.Reader, w io.Writer, cache *snapshot) error {
	input := &io.LimitedReader{R: r, N: maxBytes * 7}
	d := json.NewDecoder(input)
	var g graph
	var req request
	var pack packer
	size, remaining := 0, cacheLimit
	for i := 0; ; i++ {
		var packet struct {
			file
			Facts     []byte
			WantFacts bool
			request
		}
		if err := d.Decode(&packet); input.N == 0 && err != nil {
			return exceeded("stream_bytes", maxBytes*7, maxBytes*7)
		} else if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if i == 0 {
			req = packet.request
			if req.Program != "" {
				return errors.New("program requires a directory with Makefiles")
			}
			if req.Offset < 0 || req.Offset > 1000000000 || (req.Offset > 0 && !pageable(req.Action)) || req.Limit > 50 || req.Limit < 0 {
				return errors.New("invalid result page")
			}
			if req.Primitive != "" && req.Action != "locate" {
				return errors.New("Primitive applies to locate")
			}
			if req.Action == "locate" {
				p, err := parseLocation(req.Symbol, req.Top, req.Primitive)
				if err != nil {
					return err
				}
				g.Location = p
			}
			g.namesOnly = cache == nil && (req.Action == "query" || req.Action == "outline" || req.Action == "search")
		}
		f := packet.file
		g.paths = append(g.paths, f.Path)
		g.modules = append(g.modules, module(f.Path))
		size += len(f.Text)
		if i >= maxFiles {
			return exceeded("source_files", i+1, maxFiles).at(f.Path, 0)
		}
		if size > maxBytes {
			return exceeded("source_bytes", size, maxBytes).at(f.Path, 0)
		}
		if req.Action == "locate" && len(packet.Facts) > 0 && f.Text == "" && extensions[strings.ToLower(filepath.Ext(f.Path))] == verilogLang {
			return errors.New("locate needs source text with cached HDL facts")
		}
		if req.Action == "references" {
			if f.Text == "" && len(packet.Facts) > 0 {
				return errors.New("references needs source text")
			}
			if err := g.references(i, f, req); err != nil {
				return err
			}
			continue
		}
		if req.Action == "macros" {
			if f.Text == "" && len(packet.Facts) > 0 {
				return errors.New("macros needs source text")
			}
			g.macroSites(i, f, req)
			continue
		}

		part := graph{namesOnly: g.namesOnly}
		var key string
		if cache != nil {
			key = cache.key(f)
			if raw := cache.entries[key]; len(raw) > 0 && cache.used+len(raw) <= snapshotLimit {
				if part.restore(&pack, raw) == nil {
					cache.live[key] = true
					cache.used += len(raw)
					cache.hits++
				} else {
					part = graph{}
				}
			}
		}
		if len(part.units) > 0 {
			// Cached facts are linked against the current file set below.
		} else if len(packet.Facts) > 0 {
			if err := part.restore(&pack, packet.Facts); err != nil {
				return sourceError(f.Path, err)
			}
			if g.Location != nil && extensions[strings.ToLower(filepath.Ext(f.Path))] == verilogLang {
				u := &part.units[0]
				if u.Digest != fmt.Sprintf("%x", sha256.Sum256([]byte(f.Text))) || u.VerilogProfile != req.verilogProfile() {
					return errors.New("cached HDL facts do not match source text or build flags; refresh facts")
				}
			}
		} else if err := part.parse(f, req); err != nil {
			if strings.ToLower(filepath.Ext(f.Path)) == ".go" && !errors.Is(err, tooLarge) {
				g.Skipped = append(g.Skipped, i)
				g.units = append(g.units, unit{})
				continue
			}
			return err
		} else if cache != nil {
			cache.misses++
			cache.dirty = true
			if raw := part.freeze(&pack); len(raw) > 0 && len(raw) <= cacheLimit && cache.used+len(raw) <= snapshotLimit {
				cache.entries[key] = raw
				cache.live[key] = true
				cache.used += len(raw)
			}
		} else if packet.WantFacts && remaining > 1024 {
			if raw := part.freeze(&pack); len(raw) > 0 && len(raw) <= remaining {
				if g.Cache == nil {
					g.Cache = map[int][]byte{}
				}
				g.Cache[i] = raw
				remaining -= len(raw)
			}
		}
		if part.units[0].Excluded {
			g.Excluded = append(g.Excluded, i)
		}
		if g.Location != nil {
			if err := g.endpointSignals(i, f, req, &part); err != nil {
				return err
			}
		}
		if req.Action == "flow" {
			text := f.Text
			if len(req.Defines) > 0 || directiveMark(strings.ToLower(filepath.Ext(f.Path))) != 0 {
				var u unit
				text = u.scan(strings.ToLower(filepath.Ext(f.Path)), text, req)
			}
			if err := g.trace(i, text, req.Symbol, part.Nodes, part.units[0].VerilogDecls); err != nil {
				return err
			}
			continue
		}
		if err := g.merge(&part, i); err != nil {
			return err
		}
	}
	if len(g.Skipped) > 0 && len(g.Skipped) == len(g.paths) {
		return errors.New("no parseable source")
	}
	if input.N == 0 {
		return exceeded("stream_bytes", maxBytes*7, maxBytes*7)
	}
	if err := g.finish(req); err != nil {
		return err
	}
	g.calls = nil
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	if len(b) > 4<<20 && g.Cache != nil {
		g.Cache = nil
		b, err = json.Marshal(g)
		if err != nil {
			return err
		}
	}
	if len(b) > 4<<20 {
		return exceeded("output_json_bytes", len(b), 4<<20)
	}
	_, err = w.Write(b)
	return err
}

func main() {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(850 << 20)
	}
	timeout := 300 * time.Second
	if len(os.Args) > 1 && (os.Args[1] == "--stream" || os.Args[1] == "-bounded") {
		timeout = 75 * time.Second
	}
	timer := time.AfterFunc(timeout, func() { fmt.Fprintf(os.Stderr, "sbgraph: timeout [deadline]: limit %s\n", timeout); os.Exit(124) })
	defer timer.Stop()
	var err error
	if len(os.Args) == 2 && os.Args[1] == "--stream" {
		if err = confine(); err == nil {
			err = run(os.Stdin, os.Stdout)
		}
	} else {
		err = cli(os.Args[1:], os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sbgraph:", err)
		os.Exit(2)
	}
}
func (g *graph) finish(req request) error {
	if g.Location != nil {
		return g.instances(g.resolveMacros(req, g.fileIndex()), "")
	}
	if req.Action == "instances" {
		if err := g.instances(g.resolveMacros(req, g.fileIndex()), req.Symbol); err != nil {
			return err
		}
		g.Instances = window(g, req, g.Instances)
		return nil
	}
	if req.Action == "macros" {
		g.resolveSites(req)
		return nil
	}
	if req.Action == "references" || req.Action == "flow" {
		return nil
	}
	if req.Action == "implementations" {
		g.implementations(req)
		g.Nodes = nil
		return nil
	}
	if req.Action == "unresolved" {
		g.diagnostics = &req
	}
	g.prepare(req)
	if !g.namesOnly && req.Action != "query" && req.Action != "outline" && req.Action != "search" {
		if err := g.expandBindings(); err != nil {
			return err
		}
		if err := g.link(req); err != nil {
			return err
		}
	}
	if req.Action == "unresolved" {
		g.Nodes, g.Edges, g.Hints = nil, nil, nil
		return nil
	}
	if req.Action == "cycles" || req.Action == "affected" || req.Action == "dependencies" {
		seen := map[[2]int]bool{}
		for _, d := range g.Dependencies {
			seen[d] = true
		}
		for _, e := range g.Edges {
			pair := [2]int{g.Nodes[e[0]].File, g.Nodes[e[1]].File}
			if pair[0] != pair[1] && !seen[pair] {
				seen[pair] = true
				g.Dependencies = append(g.Dependencies, pair)
			}
		}
		g.Nodes = nil
		g.Edges = nil
		g.Hints = nil
		if req.Action != "dependencies" {
			return g.fileReport(req)
		}
		g.Dependencies = window(g, req, g.Dependencies)
	} else {
		g.project(req)
	}
	return nil
}
