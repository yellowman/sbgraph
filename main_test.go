package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCalls(t *testing.T) {
	files := []file{
		{"one.c", "static int leaf(void) {return 1;}\nint mid(void) { /* leaf() */ const char *s=\"leaf()\"; return leaf(); }"},
		{"two.c", "#define MAC() leaf()\nint leaf(void);\nint leaf(void) {return 2;}\nint top(void) { p->leaf(); return leaf() + mid(); }"},
		{"three.go", "package x\nfunc leaf() int {return 4}\nfunc caller() int {return leaf()}"},
	}
	var in, out bytes.Buffer
	enc := json.NewEncoder(&in)
	for _, f := range files {
		if err := enc.Encode(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(&in, &out); err != nil {
		t.Fatal(err)
	}
	var g graph
	if err := json.Unmarshal(out.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	want := [][3]int{{1, 0, 2}, {3, 2, 4}, {3, 1, 4}, {5, 4, 3}}
	if !reflect.DeepEqual(g.Edges, want) {
		t.Fatalf("unexpected graph: %+v", g)
	}
}

func TestIncompleteInputHasNoIndex(t *testing.T) {
	for _, input := range []string{
		`{"Path":"bad.go","Text":"package x; func ("}`,
		`{"Path":"a.c","Text":"void f() {}"}{"Path":`,
		strings.Repeat(`{"Path":"a.c","Text":""}`, maxFiles+1),
	} {
		var out bytes.Buffer
		if run(strings.NewReader(input), &out) == nil || out.Len() != 0 {
			t.Fatal("accepted partial graph")
		}
	}
}

func TestIndexCases(t *testing.T) {
	for _, tc := range []struct {
		label  string
		files  []file
		target string
	}{
		{"header", []file{{"one.h", "static inline int leaf(void){return 1;}"}, {"other.h", "static inline int leaf(void){return 2;}"}, {"top.c", "#include \"one.h\"\nint top(void){return leaf();}"}}, "leaf"},
		{"macro", []file{{"a.c", "#define RUN(x) leaf(x)\nint leaf(int x){return x;}\nint top(void){return RUN(3);}"}}, "leaf"},
		{"generic", []file{{"foo.go", "package x\nfunc Leaf[T any](x T)T{return x}\nfunc Top()int{return Leaf[int](5)" + "}"}}, "Leaf"},
		{"arity", []file{{"a.java", "class A {int leaf(){return 4;} int leaf(int x){return x;} int top(){return leaf();}}"}}, "leaf"},
		{"module", []file{{"a.js", "function leaf(){} leaf();"}}, "leaf"},
		{"constructor", []file{{"a.py", "class Box:\n def __init__(self): pass\ndef make(): return Box()"}}, "__init__"},
		{"alias", []file{{"lib/a.py", "def leaf(): pass"}, {"other/a.py", "def leaf(): pass"}, {"b.py", "from lib.a import leaf as run\ndef top(): run()"}}, "leaf"},
		{"tail", []file{{"a.S", "leaf:\n ret\ntop:\n jmp leaf"}}, "leaf"},
		{"typed field", []file{{"a.c", "int f(void){return 1;} int g(void){return 2;} struct A a={.open=f}; struct B b={.open=g}; int top(struct A *p){return p->open();}"}}, "f"},
		{"mixed", []file{{"good.py", "def leaf(): pass\ndef top(): leaf()"}, {"bad.go", "package x;func ("}}, "leaf"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			g := check(t, tc.files...)
			if len(g.Edges) != 1 || g.Edges[0][1] != 0 || g.Nodes[0].Name != tc.target {
				t.Fatalf("%+v", g)
			}
		})
	}
}

func TestFactsReusedAfterEdit(t *testing.T) {
	var in, out bytes.Buffer
	in.WriteString(`{"Action":"callees","Symbol":"top","WantFacts":true,"Path":"main.c","Text":"int top(void){return leaf();}"}`)
	if err := run(&in, &out); err != nil {
		t.Fatal(err)
	}
	var g graph
	if json.Unmarshal(out.Bytes(), &g) != nil || len(g.Cache[0]) == 0 {
		t.Fatal("no cached facts")
	}
	out.Reset()
	enc := json.NewEncoder(&in)
	enc.Encode(map[string]any{"Action": "callees", "Symbol": "top", "Path": "lib.c", "Text": "int leaf(void){return 42;}"})
	enc.Encode(map[string]any{"Path": "main.c", "Facts": g.Cache[0]})
	if err := run(&in, &out); err != nil {
		t.Fatal(err)
	}
	var fresh graph
	if json.Unmarshal(out.Bytes(), &fresh) != nil || len(fresh.Edges) != 1 || fresh.Edges[0] != [3]int{1, 0, 1} {
		t.Fatal(out.String())
	}
}
func TestImpactCycles(t *testing.T) {
	for _, depth := range []int{1, 3, 5} {
		var in, out bytes.Buffer
		json.NewEncoder(&in).Encode(map[string]any{"Path": "x.js", "Text": "function a(){e()} function b(){a()} function c(){b()} function d(){c()} function e(){d()}", "Symbol": "a", "Action": "impact", "Depth": depth})
		if err := run(&in, &out); err != nil {
			t.Fatal(err)
		}
		var g graph
		if json.Unmarshal(out.Bytes(), &g) != nil || len(g.Edges) != depth {
			t.Fatal(out.String())
		}
	}
}
func TestPropagation(t *testing.T) {
	for _, f := range []file{
		{"x.py", "class A:\n def run(self): pass\nclass B:\n def run(self): pass\nclass C(A): pass\ndef factory() -> C: pass\ndef top():\n a=factory()\n b=a\n b.run()"},
		{"x.ts", "class A{run(){}} class B{run(){}} function top(a:A){const b=a;b.run()}"},
	} {
		g := check(t, f)
		if len(g.Edges) == 0 || g.Edges[len(g.Edges)-1][1] != 0 {
			t.Errorf("%+v", g)
		}
	}
}

func TestBuildSelection(t *testing.T) {
	var in, out bytes.Buffer
	enc := json.NewEncoder(&in)
	enc.Encode(map[string]any{"Action": "query", "Symbol": "active", "Path": "a.go", "Text": "//go:build debug\n\npackage a\nfunc active(){}", "Defines": map[string]bool{"debug": false}})
	enc.Encode(file{"b.c", "#if defined(debug)\nvoid active(){}\n#else\nvoid active(){}\n#endif"})
	if err := run(&in, &out); err != nil {
		t.Fatal(err)
	}
	var g graph
	if json.Unmarshal(out.Bytes(), &g) != nil || len(g.Nodes) != 1 || g.Nodes[0].Line != 4 || len(g.Excluded) != 1 {
		t.Fatal(out.String())
	}
}

func TestFlowStopsAtReassignment(t *testing.T) {
	var in, out bytes.Buffer
	json.NewEncoder(&in).Encode(map[string]any{"Action": "flow", "Symbol": "x", "Path": "a.py", "Text": "def run(x):\n y=x\n z=y\n y=0\n print(y)\n return z\ndef other():\n return z"})
	if err := run(&in, &out); err != nil {
		t.Fatal(err)
	}
	var g graph
	if json.Unmarshal(out.Bytes(), &g) != nil || len(g.Flow) != 4 || g.Flow[3].Line != 6 {
		t.Fatal(out.String())
	}
}
