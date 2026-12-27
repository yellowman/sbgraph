package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func appGraph(t *testing.T, action, symbol string, files ...file) graph {
	t.Helper()
	var in, out bytes.Buffer
	for _, f := range files {
		if err := json.NewEncoder(&in).Encode(struct {
			file
			request
		}{f, request{Action: action, Symbol: symbol}}); err != nil {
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
	return g
}
func TestAppResolution(t *testing.T) {
	for _, tc := range []struct {
		title, action, symbol, why string
		files                      []file
	}{
		{"parent", "callers", "profile", "alias", []file{{"pkg/lib/a.py", "def profile(): pass"}, {"pkg/b/main.py", "from ..lib.a import (profile as picked,)\ndef use(): picked()"}, {"other/lib/a.py", "def profile(): pass"}}},
		{"implicit", "callees", "use", "constructor", []file{{"pkg/lib/a.py", "class Mount:\n path: str"}, {"pkg/b/main.py", "from ..lib.a import Mount\ndef use(): Mount()"}, {"other/lib/a.py", "class Mount: pass"}}},
		{"jsx", "callers", "Box", "jsx", []file{{"src/Box.tsx", "export function Box(){return null}"}, {"src/Page.tsx", "import {Box as View} from './Box'; export function Page(){return <><div><View/></div></>}"}, {"other/Box.tsx", "export function Box(){}"}}},
		{"jsx paired", "callers", "Box", "jsx", []file{{"src/Box.tsx", "export function Box(){return null}"}, {"src/Page.tsx", "import {Box} from './Box'; export function Page(){return <Box></Box>}"}}},
		{"registry", "impact", "profile", "reference", []file{{"p.py", "def profile(): pass\nprofiles = {'code': profile}"}}},
		{"import", "impact", "profile", "import", []file{{"pkg/a.py", "def profile(): pass"}, {"pkg/b.py", "from .a import profile as chosen"}}},
	} {
		t.Run(tc.title, func(t *testing.T) {
			g := appGraph(t, tc.action, tc.symbol, tc.files...)
			if len(g.Edges) != 1 || g.Nodes[g.Edges[0][1]].File != 0 || g.Hints[0] != tc.why {
				t.Fatalf("%+v %v %v", g.Nodes, g.Edges, g.Hints)
			}
		})
	}
}
func TestAppCallersExcludeData(t *testing.T) {
	g := appGraph(t, "callers", "profile", file{"pkg/a.py", "def profile(): pass\nprofiles = {'code': profile}"}, file{"pkg/b.py", "from .a import profile"})
	if len(g.Edges) != 0 {
		t.Fatal(g.Edges)
	}
}

func TestAppImpactPaths(t *testing.T) {
	files := []file{{"pkg/a.py", "def start(): pass\nregistry={'run':start}"}, {"pkg/b.py", "from .a import start\ndef work(): start()\ndef outer(): work()"}}
	g := appGraph(t, "impact", "start", files...)
	seen := map[string]int{}
	for i := range g.Edges {
		seen[g.Hints[i]]++
	}
	if seen["import"] != 1 || seen["reference"] != 1 || seen["transitive call"] != 1 || len(g.Edges) != 4 {
		t.Fatal(g.Edges, g.Hints)
	}
}
func TestAppUnrelatedClass(t *testing.T) {
	g := appGraph(t, "callees", "run", file{"a.py", "class Widget: pass"}, file{"b.py", "def run(): Widget()"})
	if len(g.Edges) > 0 {
		t.Fatal(g.Edges)
	}
}
