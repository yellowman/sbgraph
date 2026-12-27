package main

import (
	"reflect"
	"testing"
)

func TestDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []file
		want  [][2]int
	}{
		{"Python local function before unrelated constructor", []file{
			{"local.py", "def Widget(): return 1\ndef launch(): return Widget()"},
			{"other.py", "class Widget:\n def __init__(self): pass"}}, [][2]int{{1, 0}}},
		{"Python imported function before unrelated constructor", []file{
			{"lib.py", "def Widget(): return 1"},
			{"other.py", "class Widget:\n def __init__(self): pass"},
			{"main.py", "from lib import Widget as run\ndef launch(): return run()"}}, [][2]int{{2, 0}}},
		{"Python scoped constructors", []file{
			{"lib.py", "class Widget:\n def __init__(self): pass"},
			{"main.py", "class Widget:\n def __init__(self): pass\nfrom lib import Widget as Other\ndef launch(): return Widget(), Other()"}}, [][2]int{{2, 1}, {2, 0}}},
		{"JS member and free call", []file{{"a.js", "function save(){} class Store { save(){} } function persist(obj){ obj.save(); save(); }"}}, [][2]int{{2, 1}, {2, 0}}},
		{"JS bare call inside class", []file{{"a.js", "function save(){} class Store {save(){} top(){save();this.save();}}"}}, [][2]int{{2, 0}, {2, 1}}},
		{"JS unresolved member", []file{{"a.js", "function save(){} function persist(obj){ obj.save(); }"}}, nil},
		{"JS ambiguous member", []file{{"a.js", "function save(){} class A {save(){}} class B {save(){}} function persist(obj){ obj.save(); }"}}, nil},
		{"JS object method", []file{{"a.js", "function save(){} const obj={save(){}}; function top(){obj.save()}"}}, [][2]int{{2, 1}}},
		{"JS object property", []file{{"a.js", "function save(){} const obj={save:()=>1}; function top(){obj.save()}"}}, [][2]int{{2, 1}}},
		{"C++ overloads", []file{{"box.cpp", "struct Box {int size(){return 1;} int size(/* ... */ int x){return x;}}; int use(Box& b){return b.size(/* empty */)+b.size(3);}"}}, [][2]int{{2, 0}, {2, 1}}},
		{"C++ defaults and packs", []file{{"box.cpp", "void f(int x=0){} void log(int x,...){} template<class... T> void pack(T... args){} void use(){f();log(1,2);pack(1,2);}"}}, [][2]int{{3, 0}, {3, 1}, {3, 2}}},
		{"C++ equal arity", []file{{"box.cpp", "void f(int x){} void f(double x){} void use(){f(1);}"}}, [][2]int{{2, 0}, {2, 1}}},
		{"Java", []file{{"A.java", "class A {void f(int n){} void f(String s){} void top(){f(1);f(\"abc\");}}"}}, [][2]int{{2, 0}, {2, 1}}},
		{"Python", []file{{"a.py", "class A:\n def leaf(self): pass\nclass B(A): pass\nclass C(B): pass\ndef top(x: C): x.leaf()"}}, [][2]int{{1, 0}}},
		{"Go", []file{{"a.go", "package x\ntype A interface {Run()}\ntype B struct{}\nfunc (b B) Run(){}\nfunc top(a A){a.Run()}"}, {"b.go", "package x\ntype C struct{};func (*C) Run(){}; type D struct{};func (D) Run(i int){}"}}, [][2]int{{1, 0}, {1, 2}}},
		{"C", []file{{"a.c", "void leaf(void){} void top(void){invoke(42, &leaf);}"}, {"b.c", "void invoke(int n, void (*f)(void)){f();}"}}, [][2]int{{1, 2}, {2, 0}}},
		{"Java comment", []file{{"C.java", "class C{void f(/* ... */ int x){} void f(int x,int y){} void top(){f(/* id */1);}}"}}, [][2]int{{2, 0}}},
		{"C# comment", []file{{"C.cs", "class C{void f(int x){} void f(int x,int y){} void top(){f(/* id */1);}}"}}, [][2]int{{2, 0}}},
		{"Java varargs", []file{{"C.java", "class C{void f(int... xs){} void top(){f(); f(1,2);}}"}}, [][2]int{{1, 0}, {1, 0}}},
		{"C# params", []file{{"C.cs", "class C{void f(params int[] xs){} void top(){f(); f(1,2,3);}}"}}, [][2]int{{1, 0}, {1, 0}}},
		{"JS comment", []file{{"cb.js", "function invoke(v,fn){fn()} function leaf(){} function top(){invoke(1,/* handler */leaf)}"}}, [][2]int{{2, 0}, {0, 1}}},
		{"Python comment", []file{{"cb.py", "def invoke( # handler\n fn): fn()\ndef leaf(): pass\ndef top(): invoke(leaf)"}}, [][2]int{{2, 0}, {0, 1}}},
		{"VHDL comment", []file{{"unit.vhd", "entity e is end e; architecture rtl of e is function plus(a:integer) return integer is begin return a+1; end function; begin y <= plus -- arg\n(1); end rtl;"}}, [][2]int{{0, 1}}},
		{"C++ comment", []file{{"file.cpp", "int leaf(){return 1;} int top(){return (/* fn */leaf)();}"}}, [][2]int{{1, 0}}},
		{"Kotlin comment", []file{{"file.kt", "fun /* name */ leaf(){}\nfun top(){leaf()}"}}, [][2]int{{1, 0}}},
		{"TypeScript callback", []file{{"cb.ts", "function invoke(fn: () => void){fn()} function leaf(){} function top(){invoke(/* handler */leaf)}"}}, [][2]int{{2, 0}, {0, 1}}},
		{"TSX optional callback", []file{{"cb.tsx", "function invoke(fn?: () => void){if(fn) fn()} function leaf(){} function top(){invoke(leaf)}"}}, [][2]int{{2, 0}, {0, 1}}},
		{"Python typed callback", []file{{"cb.py", "def invoke(fn: object): fn()\ndef leaf(): pass\ndef top(): invoke(leaf)"}}, [][2]int{{2, 0}, {0, 1}}},
		{"TypeScript receiver", []file{{"a.ts", "class A{f(){}} class B{f(){}} function top(a: A){a.f()}"}}, [][2]int{{2, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := check(t, tc.files...)
			var got [][2]int
			for _, e := range g.Edges {
				got = append(got, [2]int{e[0], e[1]})
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
