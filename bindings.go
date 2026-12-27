package main

import (
	ts "github.com/alexaandru/go-tree-sitter-bare"
	"strings"
)

// Facts live only while visiting this file. Per-function locals shadow imports.
type binding struct{ name, module, typ string }
type scope struct {
	returns map[string]string
	locals  map[string]binding
	parent  *scope
	block   bool
}

func (s *scope) set(k string, v binding) {
	if k == "" || v == (binding{}) {
		return
	}
	if s.locals == nil {
		s.locals = map[string]binding{}
	}
	s.locals[k] = v
}
func (s *scope) get(k string) binding {
	for ; s != nil; s = s.parent {
		if v, ok := s.locals[k]; ok {
			return v
		}
	}
	return binding{}
}

// A parameter can be a typed receiver and a positional callback. Learning
// its annotation must preserve the slot assigned on entry to the function.
func (s *scope) parameterType(name, typ string) {
	b := s.locals[name]
	b.typ = typ
	s.set(name, b)
}

func atom(n ts.Node, data []byte) string {
	if n.IsNull() || n.EndByte()-n.StartByte() > 256 {
		return ""
	}
	return strings.Trim(n.Content(data), "'\" ")
}
func lastPart(s string) string {
	if i := strings.LastIndexAny(s, ".:/"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// A declaration shadows an outer binding even before we know its type.
// Assignments follow a visible declaration, and var belongs to the current
// function. Never change a captured binding while scanning a nested function.
func (s *scope) jsTarget(name string, declaration, functionVar bool) *scope {
	for cur := s; ; cur = cur.parent {
		_, found := cur.locals[name]
		if !cur.block || !functionVar && (found || declaration) {
			if declaration && (!functionVar || !found) {
				if cur.locals == nil {
					cur.locals = map[string]binding{}
				}
				cur.locals[name] = binding{}
			}
			return cur
		}
	}
}

func (s *scope) learn(n ts.Node, kind string, lang family, data []byte) {
	field := n.ChildByFieldName
	switch kind {
	case "parameter":
		if lang == swiftLang {
			var name string
			for i := uint32(0); i < n.NamedChildCount(); i++ {
				part := n.NamedChild(i)
				switch part.Type() {
				case "simple_identifier":
					name = identifier(part, data)
				case "user_type":
					s.set(name, binding{typ: identifier(part, data)})
					return
				}
			}
		}
	case "dotted_name":
		if lang == python {
			p := n.Parent()
			name := atom(n, data)
			if p.Type() == "import_from_statement" {
				m := atom(p.ChildByFieldName("module_name"), data)
				if fieldName := p.ChildByFieldName("module_name"); !fieldName.IsNull() && fieldName.StartByte() != n.StartByte() {
					s.set(name, binding{name: name, module: pythonModule(m)})
				}
			} else if p.Type() == "import_statement" {
				s.set(name, binding{module: strings.ReplaceAll(name, ".", "/")})
			}
		}
	case "aliased_import":
		a := atom(field("alias"), data)
		path := atom(field("name"), data)
		if p := n.Parent(); p.Type() == "import_from_statement" {
			s.set(a, binding{name: path, module: pythonModule(atom(p.ChildByFieldName("module_name"), data))})
		} else {
			s.set(a, binding{module: strings.ReplaceAll(path, ".", "/")})
		}
	case "import_specifier":
		orig := atom(field("name"), data)
		name := atom(field("alias"), data)
		if name == "" {
			name = orig
		}
		p := n.Parent()
		for i := 0; i < 3 && !p.IsNull(); i++ {
			if p.Type() == "import_statement" {
				s.set(name, binding{name: orig, module: module(atom(p.ChildByFieldName("source"), data))})
				break
			}
			p = p.Parent()
		}
	case "required_parameter", "optional_parameter":
		if lang == javascript {
			s.parameterType(identifier(field("pattern"), data), strings.TrimSpace(strings.TrimPrefix(atom(field("type"), data), ":")))
		}
	case "typed_parameter", "typed_default_parameter", "formal_parameter", "parameter_declaration", "local_variable_declaration", "declaration":
		if lang != python && lang != java && lang != native {
			return
		}
		name := identifier(field("name"), data)
		if name == "" {
			name = identifier(field("declarator"), data)
		}
		if name == "" && lang == python {
			name = identifier(syntaxChild(n, 0), data)
		}
		if name == "" && lang == java {
			d := field("declarator")
			if !d.IsNull() {
				name = identifier(d.ChildByFieldName("name"), data)
			}
		}
		typ := lastPart(atom(field("type"), data))
		if lang == python {
			s.parameterType(name, typ)
		} else {
			s.set(name, binding{typ: typ})
		}
	case "assignment", "variable_declarator", "assignment_expression", "init_declarator":
		left, right := field("left"), field("right")
		if left.IsNull() {
			left, right = field("name"), field("value")
		}
		if lang == native {
			left = field("declarator")
		}
		if left.IsNull() {
			return
		}
		name := identifier(left, data)
		dst := s
		if lang == javascript {
			if left.Type() != "identifier" || name == "" {
				return
			}
			dst = s.jsTarget(name, kind == "variable_declarator", n.Parent().Type() == "variable_declaration")
		}
		if right.IsNull() {
			return
		}
		switch right.Type() {
		case "attribute":
			if lang == python && left.Type() == "identifier" {
				dst.set(name, s.pythonMember(right, data))
			}
		case "identifier":
			alias := identifier(right, data)
			b := s.get(alias)
			if b == (binding{}) {
				b.name = alias
			}
			dst.set(name, b)
		case "new_expression", "object_creation_expression", "call":
			target := right.ChildByFieldName("constructor")
			if lang == java {
				target = right.ChildByFieldName("type")
			}
			if lang == python {
				target = right.ChildByFieldName("function")
			}
			typ := identifier(target, data)
			if lang == python {
				for scope := s; scope != nil; scope = scope.parent {
					if ret := scope.returns[typ]; ret != "" {
						typ = ret
						break
					}
				}
			}
			if len(typ) > 0 && typ[0] >= 'A' && typ[0] <= 'Z' {
				dst.set(name, binding{typ: typ})
			}
		}
	}
}

// In "from pkg import jobs as j", a bare j names an export of pkg,
// while j.task is a member of pkg.jobs. Preserve leading ./ and ../
// until the graph knows the importing file's path.
func (b binding) pythonReceiver() string {
	if b.module == "" || b.name == "" {
		return b.module
	}
	return strings.TrimSuffix(b.module, "/") + "/" + b.name
}

// Match only a receiver backed by an import. An arbitrary object's
// attribute is not evidence for a same-named module function.
func (s *scope) pythonMember(n ts.Node, data []byte) binding {
	if n.IsNull() || n.Type() != "attribute" {
		return binding{}
	}
	receiver := atom(n.ChildByFieldName("object"), data)
	mod := s.get(receiver).pythonReceiver()
	if mod == "" {
		return binding{}
	}
	return binding{name: identifier(n, data), module: mod}
}

func (s *scope) resolve(n ts.Node, lang family, owner, target string, data []byte) (string, ref) {
	fn := n.ChildByFieldName("function")
	recv := n.ChildByFieldName("object")
	if lang == swiftLang && n.Type() == "call_expression" {
		if callee := syntaxChild(n, 0); !callee.IsNull() && callee.Type() == "navigation_expression" {
			recv = callee.ChildByFieldName("target")
		}
	}
	if lang == ruby {
		recv = n.ChildByFieldName("receiver")
	}
	if !fn.IsNull() {
		switch fn.Type() {
		case "attribute", "member_expression":
			recv = fn.ChildByFieldName("object")
		case "field_expression":
			recv = fn.ChildByFieldName("argument")
			if lang == rustLang {
				recv = fn.ChildByFieldName("value")
			}
		case "member_access_expression":
			recv = fn.ChildByFieldName("expression")
		case "qualified_identifier":
			recv = fn.ChildByFieldName("scope")
		}
	}
	if recv.IsNull() {
		if b := s.get(target); strings.HasPrefix(b.name, "@cb:") {
			return b.name, ref{why: "parameter"}
		}
		if b := s.get(target); b.name != "" {
			return b.name, ref{module: b.module, why: "alias"}
		}
		return target, ref{}
	}
	raw := atom(recv, data)
	if raw == "this" || raw == "self" || raw == "cls" {
		return target, ref{owner: owner, why: "receiver"}
	}
	if b := s.get(raw); b.typ != "" {
		return target, ref{owner: b.typ, why: "receiver"}
	} else if b.module != "" {
		if lang == python {
			return target, ref{module: b.pythonReceiver(), why: "alias"}
		}
		return target, ref{module: b.module, why: "alias"}
	}
	if len(raw) > 0 && raw[0] >= 'A' && raw[0] <= 'Z' {
		return target, ref{owner: raw, why: "receiver"}
	}
	return target, ref{why: "member"}
}

func cbSlot(lang family, name string, i uint32) string {
	return "@cb:" + string(rune('a'+lang)) + ":" + name + ":" + string(rune('a'+i))
}
func (s *scope) parameters(n ts.Node, lang family, name string, data []byte) {
	args := n.ChildByFieldName("parameters")
	if args.IsNull() {
		return
	}
	for i, arg := range syntaxChildren(args) {
		if i == 32 {
			break
		}
		switch arg.Type() {
		case "required_parameter", "optional_parameter":
			arg = arg.ChildByFieldName("pattern")
		case "typed_parameter":
			arg = syntaxChild(arg, 0)
		case "typed_default_parameter", "default_parameter":
			arg = arg.ChildByFieldName("name")
		}
		key := identifier(arg, data)
		if key != "" && key != "self" && key != "cls" {
			s.set(key, binding{name: cbSlot(lang, name, i)})
		}
	}
}
func (s *scope) arguments(g *graph, n ts.Node, lang family, target string, data []byte, active int) {
	args := n.ChildByFieldName("arguments")
	if args.IsNull() {
		return
	}
	for i, arg := range syntaxChildren(args) {
		if i == 32 {
			break
		}
		keyword := lang == python && arg.Type() == "keyword_argument"
		if keyword {
			arg = arg.ChildByFieldName("value")
			if arg.IsNull() {
				continue
			}
		}
		if lang == python && arg.Type() == "attribute" {
			if b := s.pythonMember(arg, data); b.module != "" && b.name != "" {
				g.annotated(active, int(arg.StartPoint().Row)+1, b.name, ref{module: b.module, why: "argument reference"})
				if !keyword {
					g.bindTarget(cbSlot(lang, target, i), callbackTarget{Name: b.name, Module: b.module})
				}
			}
			continue
		}
		if arg.Type() != "identifier" {
			continue
		}
		name := identifier(arg, data)
		b := s.get(name)
		if b.name != "" {
			name = b.name
		}
		if !strings.HasPrefix(name, "@cb:") {
			if b.typ == "" && (b.module != "" || b.name == "") {
				g.annotated(active, int(arg.StartPoint().Row)+1, name, ref{module: b.module, why: "argument reference"})
			}
			if keyword {
				continue
			}
			if lang == python && b.module != "" {
				g.bindTarget(cbSlot(lang, target, i), callbackTarget{Name: name, Module: b.module})
			} else {
				g.bind(cbSlot(lang, target, i), name)
			}
		}
	}
}
