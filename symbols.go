package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"text/scanner"

	ts "github.com/alexaandru/go-tree-sitter-bare"
)

// When TSX recovery swallows an import but retains the tag, accept only
// explicit single-line named imports. Never guess a target by basename.
var namedImport = regexp.MustCompile(`(?m)^[ \t]*import[ \t]*\{([^}\n]+)\}[ \t]*from[ \t]*["']([^"'\n]+)["']`)

func recoveredImports(text string) map[string]binding {
	found := map[string]binding{}
	for _, m := range namedImport.FindAllStringSubmatch(text, 4096) {
		for _, part := range strings.Split(m[1], ",") {
			words := strings.Fields(part)
			if len(words) != 1 && !(len(words) == 3 && words[1] == "as") {
				continue
			}
			name := words[len(words)-1]
			b := binding{name: words[0], module: module(m[2])}
			if _, exists := found[name]; exists {
				b = binding{}
			}
			found[name] = b
		}
	}
	return found
}

// Traverse only inheritance clauses. Skip generic arguments and bodies.
func (u *unit) bases(n ts.Node, lang family, data []byte) {
	child := identifier(n.ChildByFieldName("name"), data)
	if child == "" {
		return
	}
	var walk func(ts.Node, int)
	walk = func(x ts.Node, depth int) {
		if x.IsNull() || depth > 10 || len(u.Bases) >= maxSymbols {
			return
		}
		switch x.Type() {
		case "identifier", "type_identifier", "property_identifier", "attribute", "scoped_type_identifier", "member_expression", "qualified_identifier", "scoped_identifier":
			parent := identifier(x, data)
			if parent == "" {
				parent = lastPart(atom(x, data))
			}
			if parent != "" {
				u.Bases = append(u.Bases, baseSite{child, parent, int(n.StartPoint().Row) + 1, lang})
			}
		case "generic_type", "subscript", "template_type", "generic_name":
			walk(syntaxChild(x, 0), depth+1)
		case "class_heritage", "extends_clause", "implements_clause", "superclass", "super_interfaces", "type_list", "extends_interfaces", "base_class_clause", "base_list", "argument_list":
			for _, c := range syntaxChildren(x) {
				walk(c, depth+1)
			}
		}
	}
	for _, c := range syntaxChildren(n) {
		switch c.Type() {
		case "class_heritage", "superclass", "super_interfaces", "extends_interfaces", "base_class_clause", "base_list", "argument_list":
			walk(c, 0)
		}
	}
}

// A reference search deliberately includes unresolved identifier spellings.
// It does not require an indexed function definition.
func (g *graph) references(i int, f file, r request) error {
	if !strings.Contains(f.Text, r.Symbol) {
		return nil
	}
	ext := strings.ToLower(filepath.Ext(f.Path))
	var u unit
	text := u.scan(ext, f.Text, r)
	if u.Excluded {
		g.Excluded = append(g.Excluded, i)
		return nil
	}
	data := []byte(text)
	lang, ok := extensions[ext]
	switch ext {
	case ".py", ".pyw", ".pyi":
		lang, ok = python, true
	case ".js", ".jsx", ".mjs", ".cjs":
		lang, ok = javascript, true
	case ".java":
		lang, ok = java, true
	case ".c", ".h", ".cpp", ".cc", ".cxx", ".hpp", ".hh", ".hxx", ".c++", ".h++", ".ipp", ".inl", ".metal", ".cu", ".cuh":
		lang, ok = native, true
	case ".rb", ".rake", ".gemspec":
		lang, ok = ruby, true
	case ".pl", ".pm", ".t", ".psgi":
		lang, ok = perl, true
	case ".ads", ".adb", ".ada":
		lang, ok = ada, true
	case ".f", ".for", ".ftn", ".f77", ".f90", ".f95", ".f03", ".f08", ".f18":
		lang, ok = fortran, true
	}
	site := func(line int, kind string) {
		g.report(r, i, line, kind, r.Symbol)
	}
	if !ok {
		var s scanner.Scanner
		s.Init(strings.NewReader(text))
		s.Error = func(*scanner.Scanner, string) {}
		for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
			if tok == scanner.Ident && s.TokenText() == r.Symbol {
				site(s.Line, "identifier")
			}
		}
		return nil
	}
	tree, err := parseSyntax(lang, data)
	if err != nil {
		return err
	}
	defer tree.Close()
	var visit func(ts.Node, int) error
	visit = func(n ts.Node, depth int) error {
		if depth > maxSyntaxDepth {
			return exceeded("syntax_depth", depth, maxSyntaxDepth).at(f.Path, int(n.StartPoint().Row)+1)
		}
		if n.NamedChildCount() == 0 {
			if n.IsExtra() || int(n.EndByte()-n.StartByte()) != len(r.Symbol) || n.Content(data) != r.Symbol {
				return nil
			}
			typ := n.Type()
			if !strings.Contains(typ, "identifier") && typ != "constant" && typ != "name" && typ != "word" && typ != "variable_name" && typ != "bareword" {
				return nil
			}
			kind := "reference"
			if typ == "type_identifier" {
				kind = "type"
			}
			p := n.Parent()
			if !p.IsNull() {
				switch p.Type() {
				case "function_definition", "function_declaration", "class_definition", "class_declaration", "method_definition", "method_declaration":
					kind = "definition"
				case "call", "call_expression":
					kind = "call"
				case "jsx_opening_element", "jsx_self_closing_element":
					kind = "jsx"
				case "import_specifier", "aliased_import", "dotted_name", "import_clause":
					kind = "import"
				case "arguments", "argument_list":
					kind = "argument"
				case "assignment", "variable_declarator":
					if n.StartByte() == p.StartByte() {
						kind = "binding"
					}
				case "type", "type_annotation":
					kind = "type"
				}
			}
			site(int(n.StartPoint().Row)+1, kind)
			return nil
		}
		for _, c := range syntaxChildren(n) {
			if err := visit(c, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return visit(tree.RootNode(), 0)
}
