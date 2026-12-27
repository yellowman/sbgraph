package main

import (
	"go/ast"
	"go/format"
	"go/token"
	"path/filepath"
	"strings"
	"text/scanner"

	ts "github.com/alexaandru/go-tree-sitter-bare"
)

// Remember property definitions even for object literals with no class owner.
func jsMethod(n ts.Node) bool {
	switch n.Type() {
	case "method_definition":
		return true
	case "function_expression", "arrow_function", "generator_function":
		parent := n.Parent()
		switch parent.Type() {
		case "pair", "field_definition", "public_field_definition":
			return true
		case "assignment_expression":
			return parent.ChildByFieldName("left").Type() == "member_expression"
		}
	}
	return false
}

// Unknown types cannot break ties. Prefer an exact argument list over an
// arity-only candidate without rejecting conversions we cannot model.
func callShape(list ts.Node, lang family, params bool, env *scope, data []byte) (int, string) {
	if list.IsNull() {
		return 0, ""
	}
	// C# attaches the type of a trailing params array directly to
	// the list. Fixed parameters each own their type in a child node.
	if params && lang == cSharpLang && !list.ChildByFieldName("type").IsNull() {
		return 0, ""
	}
	// Encode an empty list as 1. Zero means an unknown or variable arity.
	arity := 1
	var kinds []string
	for i, n := range syntaxChildren(list) {
		if lang == native {
			switch n.Type() {
			case "optional_parameter_declaration", "variadic_parameter_declaration", "parameter_pack_expansion":
				return 0, ""
			case "parameter_declaration":
				if atom(n, data) == "void" {
					continue
				}
			}
		}
		if params && n.Type() == "spread_parameter" {
			return 0, ""
		}
		arity++
		if lang != java || i >= 32 {
			continue
		}
		var typ string
		if params {
			typ = atom(n.ChildByFieldName("type"), data)
		} else {
			switch n.Type() {
			case "string_literal":
				typ = "String"
			case "decimal_integer_literal", "hex_integer_literal", "binary_integer_literal", "octal_integer_literal":
				typ = "int"
				if strings.HasSuffix(strings.ToLower(atom(n, data)), "l") {
					typ = "long"
				}
			case "decimal_floating_point_literal", "hex_floating_point_literal":
				typ = "double"
				if strings.HasSuffix(strings.ToLower(atom(n, data)), "f") {
					typ = "float"
				}
			case "character_literal":
				typ = "char"
			case "true", "false":
				typ = "boolean"
			case "identifier":
				typ = env.get(atom(n, data)).typ
			case "object_creation_expression", "cast_expression":
				typ = atom(n.ChildByFieldName("type"), data)
			}
		}
		if typ != "" {
			kinds = append(kinds, strings.TrimPrefix(typ, "java.lang."))
		}
	}
	// A C-style ellipsis is anonymous in the C++ grammar.
	if lang == native && params {
		for i, count := uint32(0), list.ChildCount(); i < count; i++ {
			if list.Child(i).Type() == "..." {
				return 0, ""
			}
		}
	}
	if len(kinds) != arity-1 {
		return arity, ""
	}
	return arity, strings.Join(kinds, ",")
}

// Compare Go method shapes without loading packages or executing build tools.
// Parameter names do not participate in the signature.
func goSignature(t *ast.FuncType) string {
	var b strings.Builder
	for _, list := range []*ast.FieldList{t.Params, t.Results} {
		b.WriteByte('(')
		if list != nil {
			for _, f := range list.List {
				var typ strings.Builder
				if format.Node(&typ, token.NewFileSet(), f.Type) != nil {
					return ""
				}
				for range max(1, len(f.Names)) {
					if b.Len()+typ.Len() > 2048 {
						return ""
					}
					b.WriteString(typ.String())
					b.WriteByte(';')
				}
			}
		}
		b.WriteByte(')')
	}
	return b.String()
}
func (u *unit) goInterfaces(f *ast.File) {
	u.Package = f.Name.Name
	for _, decl := range f.Decls {
		d, ok := decl.(*ast.GenDecl)
		if !ok || d.Tok != token.TYPE {
			continue
		}
		for _, spec := range d.Specs {
			t := spec.(*ast.TypeSpec)
			iface, ok := t.Type.(*ast.InterfaceType)
			if !ok {
				continue
			}
			methods := map[string]string{}
			for _, m := range iface.Methods.List {
				fn, ok := m.Type.(*ast.FuncType)
				if !ok || len(m.Names) != 1 || len(methods) >= 64 {
					methods = nil
					break
				}
				sig := goSignature(fn)
				if sig == "" {
					methods = nil
					break
				}
				methods[m.Names[0].Name] = sig
			}
			if len(methods) > 0 {
				if u.Interfaces == nil {
					u.Interfaces = map[string]map[string]string{}
				}
				u.Interfaces[t.Name.Name] = methods
			}
		}
	}
}

type ownerKey struct{ pkg, owner string }
type methods map[ownerKey]map[string]string

func (g *graph) methodSets() ([]string, methods, methods) {
	pkg := make([]string, len(g.units))
	interfaces, concrete := methods{}, methods{}
	for i, u := range g.units {
		if u.Package == "" {
			continue
		}
		pkg[i] = filepath.Dir(g.paths[i]) + "\x00" + u.Package
		for name, m := range u.Interfaces {
			interfaces[ownerKey{pkg[i], name}] = m
		}
	}
	for _, n := range g.Nodes {
		if n.lang == golang && n.Owner != "" {
			k := ownerKey{pkg[n.File], n.Owner}
			if concrete[k] == nil {
				concrete[k] = map[string]string{}
			}
			concrete[k][n.Name] = n.Signature
		}
	}
	return pkg, interfaces, concrete
}
func implements(required, actual map[string]string) bool {
	for name, sig := range required {
		if actual[name] != sig {
			return false
		}
	}
	return true
}

// Simple C callback arguments are single identifiers, optionally prefixed
// with &. Track nested calls independently and reject compound expressions.
type cArgs struct {
	name, arg string
	pos       uint32
	compound  bool
}

func (a *cArgs) accept(g *graph, tok rune, word string) {
	switch tok {
	case ',', ')':
		if a.name != "" && a.arg != "" && !a.compound && a.pos < 32 {
			g.bind(cbSlot(native, a.name, a.pos), a.arg)
		}
		a.arg = ""
		a.compound = false
		a.pos++
	case '&':
		if a.arg != "" {
			a.compound = true
		}
	default:
		if tok == scanner.Ident && a.arg == "" {
			a.arg = word
		} else {
			a.compound = true
		}
	}
}
