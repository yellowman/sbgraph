package main

import (
	"context"
	"errors"
	adaGrammar "github.com/alexaandru/go-sitter-forest/ada"
	fGrammar "github.com/alexaandru/go-sitter-forest/fortran"
	plGrammar "github.com/alexaandru/go-sitter-forest/perl"
	ts "github.com/alexaandru/go-tree-sitter-bare"
	cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
	jgrammar "github.com/tree-sitter/tree-sitter-java/bindings/go"
	js "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	pyGrammar "github.com/tree-sitter/tree-sitter-python/bindings/go"
	rbGrammar "github.com/tree-sitter/tree-sitter-ruby/bindings/go"
	"iter"
	"strings"
)

// Tree-sitter includes comments among named children. They are extras,
// so they occupy neither a grammar position nor a callback slot.
func syntaxChildren(n ts.Node) iter.Seq2[uint32, ts.Node] {
	return func(yield func(uint32, ts.Node) bool) {
		var pos uint32
		for i, count := uint32(0), n.NamedChildCount(); i < count; i++ {
			child := n.NamedChild(i)
			if child.IsExtra() {
				continue
			}
			if !yield(pos, child) {
				return
			}
			pos++
		}
	}
}

func syntaxChild(n ts.Node, pos uint32) ts.Node {
	for i, child := range syntaxChildren(n) {
		if i == pos {
			return child
		}
	}
	return ts.Node{}
}

// Unwrap C++ declarators and JS member expressions without treating function
// arguments or arbitrary expressions as names.
func identifier(n ts.Node, data []byte) string {
	for i := 0; i < 32 && !n.IsNull(); i++ {
		switch n.Type() {
		case "word", "simple_identifier", "method", "function", "name", "bareword", "constant", "identifier", "field_identifier", "type_identifier", "property_identifier", "private_property_identifier", "destructor_name", "operator_name", "namespace_identifier":
			if n.EndByte()-n.StartByte() > 256 {
				return ""
			}
			return n.Content(data)
		case "member_access_expression", "scoped_identifier", "object_reference", "qualified_identifier", "template_function", "template_method", "template_type":
			n = n.ChildByFieldName("name")
		case "navigation_expression", "navigation_suffix":
			n = n.ChildByFieldName("suffix")
		case "user_type":
			n = syntaxChild(n, 0)
		case "selected_component":
			n = n.ChildByFieldName("selector_name")
		case "attribute":
			n = n.ChildByFieldName("attribute")
		case "member_expression":
			n = n.ChildByFieldName("property")
		case "field_expression":
			n = n.ChildByFieldName("field")
		case "function_declarator", "pointer_declarator", "init_declarator":
			n = n.ChildByFieldName("declarator")
		case "reference_declarator", "parenthesized_expression":
			n = syntaxChild(n, 0)
		default:
			return ""
		}
	}
	return ""
}

const maxSyntaxDepth = 512

func parseSyntax(lang family, data []byte) (*ts.Tree, error) {
	p := ts.NewParser()
	grammar := cpp.Language()
	switch lang {
	case javascript:
		grammar = js.Language()
	case java:
		grammar = jgrammar.Language()
	case python:
		grammar = pyGrammar.Language()
	case ruby:
		grammar = rbGrammar.Language()
	case perl:
		grammar = plGrammar.GetLanguage()
	case ada:
		grammar = adaGrammar.GetLanguage()
	case fortran:
		grammar = fGrammar.GetLanguage()
	}
	if ptr := extra[lang]; ptr != nil {
		grammar = ptr
	}
	if !p.SetLanguage(ts.NewLanguage(grammar)) {
		return nil, errors.New("unsupported grammar")
	}
	return p.ParseString(context.Background(), nil, data)
}

func (g *graph) readSyntax(index int, text string, lang family) error {
	data := []byte(text)
	tree, err := parseSyntax(lang, data)
	if lang == typescriptLang || lang == tsxLang {
		lang = javascript
	}
	if err != nil {
		return err
	}
	defer tree.Close()
	root := tree.RootNode()
	var recovered map[string]binding
	if lang == javascript && root.HasError() {
		recovered = recoveredImports(text)
	}
	var moduleIDs map[int]int
	if lang == verilogLang && root.HasError() {
		moduleIDs = map[int]int{}
	}
	// Pass the active function by value so a nested function's calls do not
	// leak into its parent. Limit nesting independently of input byte size.
	moduleID := -1
	var visit func(ts.Node, int, string, int, *scope) error
	visit = func(n ts.Node, active int, owner string, depth int, env *scope) error {
		if depth > maxSyntaxDepth {
			return exceeded("syntax_depth", depth, maxSyntaxDepth).at("", int(n.StartPoint().Row)+1)
		}
		var name, target string
		var nativeArity int
		local := false
		kind := n.Type()
		if !g.namesOnly {
			if lang == javascript && kind == "statement_block" || lang == native && kind == "compound_statement" {
				env = &scope{parent: env, block: true}
			}
			env.learn(n, kind, lang, data)
		}
		if (!g.namesOnly || kind == "class_definition") && (lang == python || lang == javascript) && active < 0 && owner == "" {
			u := &g.units[index]
			u.appSite(n, kind, lang, data, env)
			if len(u.App) > maxCalls {
				return exceeded("application_sites", len(u.App), maxCalls)
			}
		}
		switch kind {
		case "generate_block":
			if lang == verilogLang && !g.namesOnly && active >= 0 && g.Nodes[active].Kind == "module_declaration" {
				id := syntaxChild(n, 0)
				if !id.IsNull() && id.Type() == "generate_block_identifier" && !id.IsMissing() {
					u := &g.units[index]
					if len(u.GenerateBlocks) >= maxCalls {
						return exceeded("generate_blocks", len(u.GenerateBlocks)+1, maxCalls).at("", int(n.StartPoint().Row)+1)
					}
					u.GenerateBlocks = append(u.GenerateBlocks, generateBlock{
						Owner: g.Nodes[active].Name, Scope: generateScope(id, data), Start: int(n.StartByte()), End: int(n.EndByte()),
					})
				}
			}
		case "variable_decl_assignment", "net_decl_assignment", "port_identifier":
			if lang == verilogLang && !g.namesOnly {
				if kind == "variable_decl_assignment" && n.Parent().Parent().Type() == "struct_union_member" {
					break
				}
				// Preserve source offsets for flow without retaining the tree.
				// A named port connection is a use, not a declaration.
				if kind == "port_identifier" {
					p := n.Parent().Type()
					if p != "ansi_port_declaration" && p != "list_of_port_identifiers" && p != "list_of_variable_port_identifiers" {
						break
					}
				}
				id := syntaxChild(n, 0)
				if !id.IsNull() && id.Type() == "simple_identifier" && !id.IsMissing() && !simpleHDLType(atom(id, data)) {
					u := &g.units[index]
					if len(u.VerilogDecls) >= maxCalls {
						return exceeded("verilog_declarations", len(u.VerilogDecls)+1, maxCalls).at("", int(n.StartPoint().Row)+1)
					}
					u.VerilogDecls = append(u.VerilogDecls, int(id.StartByte()))
				}
			}
		case "impl_item":
			owner = identifier(n.ChildByFieldName("type"), data)
			if !g.namesOnly && owner != "" {
				if trait := identifier(n.ChildByFieldName("trait"), data); trait != "" && len(g.units[index].Bases) < maxSymbols {
					g.units[index].Bases = append(g.units[index].Bases, baseSite{owner, trait, int(n.StartPoint().Row) + 1, lang})
				}
			}
		case "class_definition", "class", "module", "class_declaration", "class_specifier", "struct_specifier", "namespace_definition", "interface_declaration", "record_declaration":
			if !g.namesOnly && kind != "module" {
				g.units[index].bases(n, lang, data)
			}
			owner = identifier(n.ChildByFieldName("name"), data)
		case "function_definition":
			if lang == python || lang == phpLang || lang == bashLang {
				name = identifier(n.ChildByFieldName("name"), data)
				break
			}
			decl := n.ChildByFieldName("declarator")
			name = identifier(decl, data)
			for j := 0; j < 16 && !decl.IsNull(); j++ {
				if decl.Type() == "function_declarator" && lang == native {
					nativeArity, _ = callShape(decl.ChildByFieldName("parameters"), lang, true, env, data)
				}
				if decl.Type() == "qualified_identifier" {
					owner = identifier(decl.ChildByFieldName("scope"), data)
					break
				}
				decl = decl.ChildByFieldName("declarator")
			}
			local = owner == "" && strings.HasPrefix(n.Content(data), "static ")
		case "command":
			if lang == bashLang {
				target = atom(n.ChildByFieldName("name"), data)
			}
		case "function_body_declaration", "task_body_declaration":
			if lang == verilogLang {
				for i := uint32(0); i < n.NamedChildCount(); i++ {
					c := n.NamedChild(i)
					if c.Type() == "function_identifier" || c.Type() == "task_identifier" {
						name = atom(c, data)
						break
					}
				}
			}
		case "tf_call":
			if lang == verilogLang {
				target = identifier(syntaxChild(n, 0), data)
			}
		case "subprogram_definition":
			if lang == vhdlLang {
				if spec := syntaxChild(n, 0); !spec.IsNull() {
					name = identifier(syntaxChild(spec, 0), data)
				}
			}
		case "name":
			if lang == vhdlLang {
				if suffix := syntaxChild(n, 1); !suffix.IsNull() && suffix.Type() == "parenthesis_group" {
					target = identifier(syntaxChild(n, 0), data)
				}
			}
		case "module_declaration":
			if lang == verilogLang {
				if header := syntaxChild(n, 0); !header.IsNull() {
					for i := uint32(0); i < header.NamedChildCount(); i++ {
						if c := header.NamedChild(i); c.Type() == "simple_identifier" {
							name = identifier(c, data)
							if c.StartByte() > 0 && data[c.StartByte()-1] == '`' && name != "" {
								name = "`" + name
							}
							if moduleIDs != nil && name != "" {
								// Leading attributes can start on another line.
								moduleIDs[int(c.StartByte())] = len(g.Nodes)
							}
							break
						}
					}
				}
			}
		case "checker_instantiation", "module_instantiation", "interface_instantiation", "program_instantiation":
			// These forms share syntax. In a generate block the grammar can
			// pick interface_instantiation for a parameterized module or an
			// indexed port. Resolve the type against module definitions.
			if lang == verilogLang && active >= 0 {
				id := atom(syntaxChild(n, 0), data)
				// A procedural task call can parse as a checker with a
				// missing instance name. Modules cannot occur here.
				if kind == "checker_instantiation" && n.Parent().Type() == "statement_item" {
					target = id
				} else if !n.HasError() && candidateType(id) {
					g.annotated(active, int(n.StartPoint().Row)+1, id, ref{why: "instance"})
					if err := g.instanceNames(n, data, g.Nodes[active], id); err != nil {
						return err
					}
				}
			}
		case "architecture_definition":
			name = identifier(n.ChildByFieldName("entity"), data)
		case "instantiated_unit":
			target = identifier(n.ChildByFieldName("entity"), data)
		case "create_table", "create_view", "create_function", "create_procedure":
			for i := uint32(0); i < n.NamedChildCount(); i++ {
				if c := n.NamedChild(i); c.Type() == "object_reference" {
					name = identifier(c, data)
					break
				}
			}
		case "relation", "invocation":
			target = identifier(syntaxChild(n, 0), data)
		case "function_item", "method", "singleton_method", "subroutine_declaration_statement", "method_declaration", "constructor_declaration", "method_definition", "function_declaration", "generator_function_declaration":
			if lang == kotlinLang {
				name = identifier(syntaxChild(n, 0), data)
			} else if lang == luaLang || lang == ruby || !n.ChildByFieldName("body").IsNull() {
				name = identifier(n.ChildByFieldName("name"), data)
			}
		case "function_expression", "arrow_function", "generator_function":
			parent := n.Parent()
			switch parent.Type() {
			case "variable_declarator":
				name = identifier(parent.ChildByFieldName("name"), data)
			case "assignment_expression":
				name = identifier(parent.ChildByFieldName("left"), data)
			case "pair":
				name = identifier(parent.ChildByFieldName("key"), data)
			case "field_definition":
				name = identifier(parent.ChildByFieldName("property"), data)
			default:
				name = identifier(n.ChildByFieldName("name"), data)
			}
		case "subprogram_body", "subroutine", "function", "program":
			if lang == ada || lang == fortran {
				if first := syntaxChild(n, 0); !first.IsNull() {
					name = identifier(first.ChildByFieldName("name"), data)
				}
			}
		case "subroutine_call":
			target = identifier(n.ChildByFieldName("subroutine"), data)
		case "procedure_call_statement", "function_call":
			target = identifier(n.ChildByFieldName("name"), data)
		case "method_call_expression":
			target = identifier(n.ChildByFieldName("method"), data)
		case "identifier":
			if !g.namesOnly && lang == python && (active >= 0 || owner == "") {
				g.pythonValue(n, active, env, data)
			}
			if lang == ruby && active >= 0 && n.Parent().Type() == "body_statement" {
				target = identifier(n, data)
			}
		case "call":
			if lang == ruby {
				target = identifier(n.ChildByFieldName("method"), data)
			} else {
				target = identifier(n.ChildByFieldName("function"), data)
			}
		case "jsx_opening_element", "jsx_self_closing_element":
			if lang == javascript {
				tag := n.ChildByFieldName("name")
				if !tag.IsNull() && tag.Type() == "identifier" {
					v := atom(tag, data)
					if v != "" && v[0] >= 'A' && v[0] <= 'Z' {
						target = v
					}
				}
			}
		case "invocation_expression", "function_call_expression", "call_expression":
			if lang == fortran || lang == kotlinLang || lang == swiftLang {
				target = identifier(syntaxChild(n, 0), data)
				break
			}
			target = identifier(n.ChildByFieldName("function"), data)
		case "method_invocation":
			target = identifier(n.ChildByFieldName("name"), data)
		case "object_creation_expression":
			target = identifier(n.ChildByFieldName("type"), data)
		case "new_expression":
			target = identifier(n.ChildByFieldName("constructor"), data)
		}
		if name != "" {
			if len(g.Nodes) >= maxSymbols {
				return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at("", int(n.StartPoint().Row)+1)
			}
			active = len(g.Nodes)
			if !g.namesOnly {
				env = &scope{parent: env}
				if lang == python || lang == javascript {
					env.parameters(n, lang, name, data)
				}
			}
			g.Nodes = append(g.Nodes, node{File: index, begin: int(n.StartByte()), stop: int(n.EndByte()), Line: int(n.StartPoint().Row) + 1, End: int(n.EndPoint().Row) + 1, Name: name, local: local, lang: lang, Owner: owner})
			if lang == native {
				g.Nodes[active].arity = nativeArity
			}
			if lang == javascript && jsMethod(n) {
				g.Nodes[active].Kind = "method"
			}
			if lang == sqlLang || lang == verilogLang || lang == vhdlLang {
				g.Nodes[active].Kind = kind
			}
			if lang == java || lang == cSharpLang {
				g.Nodes[active].arity, g.Nodes[active].Signature = callShape(n.ChildByFieldName("parameters"), lang, true, env, data)
			}
		}
		if !g.namesOnly && target != "" && active < 0 && (lang == javascript || lang == python || lang == bashLang || lang == phpLang || lang == luaLang || lang == sqlLang) {
			if moduleID < 0 {
				if len(g.Nodes) >= maxSymbols {
					return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at("", int(n.StartPoint().Row)+1)
				}
				moduleID = len(g.Nodes)
				g.Nodes = append(g.Nodes, node{File: index, Name: "<module>", lang: lang, Line: 1, End: int(tree.RootNode().EndPoint().Row) + 1})
			}
			active = moduleID
		}
		if !g.namesOnly && active >= 0 && target != "" {
			target, info := env.resolve(n, lang, owner, target, data)
			if lang == python || lang == javascript {
				if kind == "jsx_self_closing_element" || kind == "jsx_opening_element" {
					info.why = "jsx"
					if b := recovered[target]; info.module == "" && b.module != "" && env.get(target) == (binding{}) {
						target, info.module, info.why = b.name, b.module, "jsx recovered"
					}
				} else {
					env.arguments(g, n, lang, target, data, active)
				}
			}
			if lang == java || lang == cSharpLang || lang == native {
				info.arity, info.signature = callShape(n.ChildByFieldName("arguments"), lang, false, env, data)
			}
			g.annotated(active, int(n.StartPoint().Row)+1, target, info)
		}
		count := n.NamedChildCount()
		for i := uint32(0); i < count; i++ {
			if err := visit(n.NamedChild(i), active, owner, depth+1, env); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(root, -1, "", 0, &scope{returns: g.units[index].Returns}); err != nil {
		return err
	}
	if lang == python {
		return g.implicitClasses(index)
	}
	if moduleIDs != nil {
		return g.recoverVerilog(index, text, moduleIDs)
	}
	return nil
}
