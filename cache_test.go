package main

import "testing"

func TestRestoreAfterBadEntry(t *testing.T) {
	var p packer
	makeEntry := func(name string) []byte {
		g := graph{units: []unit{{}}, Nodes: []node{{Name: name, Line: 1, End: 1}}}
		g.annotated(0, 1, "target", ref{module: name})
		return g.freeze(&p)
	}
	var a, b, bad graph
	first, second := makeEntry("first"), makeEntry("second")
	if err := a.restore(&p, first); err != nil {
		t.Fatal(err)
	}
	if err := bad.restore(&p, second[:len(second)/2]); err == nil {
		t.Fatal("accepted truncated facts")
	}
	if err := b.restore(&p, second); err != nil {
		t.Fatal(err)
	}
	for name, g := range map[string]*graph{"first": &a, "second": &b} {
		if len(g.Nodes) != 1 || g.Nodes[0].Name != name || len(g.calls) != 1 || g.calls[0].hint().module != name {
			t.Fatalf("restore changed %s facts", name)
		}
	}
}
