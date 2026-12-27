package main

import (
	"slices"
	"testing"
)

// A local declaration and an assignment to an outer variable have
// different lifetimes even when both appear in the same pair of braces.
func TestBlockReceiverLifetime(t *testing.T) {
	const js = "class A { size() {} } class B { size() {} } function run() "
	const cpp = "struct A { void size(){} }; struct B { void size(){} }; void run() "
	for _, tc := range []struct{ name, file, text, want string }{
		{"js control", "a.js", js + "{ let x=new A(); { let y=new B(); y.size(); } x.size(); }", "BA"},
		{"js let", "a.js", js + "{ let x=new A(); { let x=new B(); x.size(); } x.size(); }", "BA"},
		{"ts const", "a.ts", js + "{ const x=new A(); { const x=new B(); x.size(); } x.size(); }", "BA"},
		{"js deferred assignment", "a.js", js + "{ let x=new A(); { let x; { x=new B(); } x.size(); } x.size(); }", "BA"},
		{"js property", "a.js", js + "{ let x=new A(); let o={}; { o.x=new B(); x.size(); } x.size(); }", "AA"},
		{"js local alias", "a.js", js + "{ let x=new A(), y=new B(); { const x=y; x.size(); } x.size(); }", "BA"},
		{"js nested assignment", "a.js", js + "{ let x=new A(); { { x=new B(); } x.size(); } x.size(); }", "BB"},
		{"js assignment", "a.js", js + "{ let x=new A(); { x=new B(); x.size(); } x.size(); }", "BB"},
		{"js var", "a.js", js + "{ var x=new A(); { var x=new B(); x.size(); } x.size(); }", "BB"},
		{"js nested var", "a.js", js + "{ var x=new A(); { let y=new B(); { var x=y; } x.size(); } x.size(); }", "BB"},
		{"cpp control", "a.cpp", cpp + "{ A x; { B y; y.size(); } x.size(); }", "BA"},
		{"cpp local", "a.cpp", cpp + "{ A x; { B x; x.size(); } x.size(); }", "BA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := check(t, file{tc.file, tc.text})
			var got []string
			for _, e := range g.Edges {
				src, dst := g.Nodes[e[0]], g.Nodes[e[1]]
				if src.Name == "run" && dst.Name == "size" {
					got = append(got, dst.Owner)
				}
			}
			if !slices.Equal(got, []string{tc.want[0:1], tc.want[1:2]}) {
				t.Errorf("size() owners %v, want %s", got, tc.want)
			}
		})
	}
}
