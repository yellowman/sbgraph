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
		{"Java", []file{{"A.java", "class A {void f(int n){} void f(String s){} void top(){f(1);f(\"abc\");}}"}}, [][2]int{{2, 0}, {2, 1}}},
		{"Python", []file{{"a.py", "class A:\n def leaf(self): pass\nclass B(A): pass\nclass C(B): pass\ndef top(x: C): x.leaf()"}}, [][2]int{{1, 0}}},
		{"Go", []file{{"a.go", "package x\ntype A interface {Run()}\ntype B struct{}\nfunc (b B) Run(){}\nfunc top(a A){a.Run()}"}, {"b.go", "package x\ntype C struct{};func (*C) Run(){}; type D struct{};func (D) Run(i int){}"}}, [][2]int{{1, 0}, {1, 2}}},
		{"C", []file{{"a.c", "void leaf(void){} void top(void){invoke(42, &leaf);}"}, {"b.c", "void invoke(int n, void (*f)(void)){f();}"}}, [][2]int{{1, 2}, {2, 0}}},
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
