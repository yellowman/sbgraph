package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func scanRequest(t *testing.T, r request, files ...file) graph {
	t.Helper()
	var in, out bytes.Buffer
	for _, f := range files {
		if err := json.NewEncoder(&in).Encode(struct {
			file
			request
		}{f, r}); err != nil {
			t.Fatal(err)
		}
		r = request{}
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

func TestCMacroAtCall(t *testing.T) {
	const src = `int a(){return 1;}
int b(){return 2;}
#ifdef FIRST
# define ROUTE a
#elif defined(SECOND)
# define ROUTE b
#else
# define ROUTE other
#endif
int mid(){return ROUTE();}
#undef ROUTE
#define ROUTE a
int last(){return ROUTE();}
#undef ROUTE
int gone(){return ROUTE();}
`
	for _, ext := range []string{".c", ".cpp"} {
		for _, tc := range []struct {
			flags  map[string]bool
			target int
		}{
			{nil, -1},
			{map[string]bool{"FIRST": true}, 0},
			{map[string]bool{"FIRST": false, "SECOND": true}, 1},
			{map[string]bool{"FIRST": false, "SECOND": false}, -1},
		} {
			g := scanRequest(t, request{Defines: tc.flags}, file{"test" + ext, src})
			want := [][3]int{{3, 0, 13}}
			if tc.target >= 0 {
				want = append([][3]int{{2, tc.target, 10}}, want...)
			}
			if !slices.Equal(g.Edges, want) || g.Hints[0] != "macro:ROUTE" {
				t.Errorf("%s %v got %v %v want %v", ext, tc.flags, g.Edges, g.Hints, want)
			}
		}
	}
}

func TestMacroHeaderAndOrder(t *testing.T) {
	for _, ext := range []string{".c", ".cpp"} {
		g := check(t, file{"api.h", "#ifndef API_H\n#define API_H\n#define INDIRECT leaf\n#define FORWARD(x) \\\n  INDIRECT(x)\n#endif\n"},
			file{"demo" + ext, "int leaf(int x){return x;}\nint early(){return FORWARD(0);}\n#include \"api.h\"\nint top(){return FORWARD(1);}\n#undef FORWARD\nint later(){return FORWARD(2);}\n"})
		if !slices.Equal(g.Edges, [][3]int{{2, 0, 4}}) || g.Hints[0] != "macro:FORWARD" {
			t.Errorf("%s wrong header scope %v %v", ext, g.Edges, g.Hints)
		}
	}
}

func TestVerilogMacroBranch(t *testing.T) {
	const src = "module a(); endmodule\nmodule b(); endmodule\n" +
		"`ifdef FAST\n`define OWNER top_a\n`define CHILD a\n" +
		"`else\n`define OWNER top_b\n`define CHILD b\n`endif\n" +
		"module `OWNER;\n `CHILD u();\nendmodule\n"
	for _, ext := range []string{".v", ".sv", ".vh", ".svh"} {
		for _, fast := range []bool{false, true} {
			g := scanRequest(t, request{Defines: map[string]bool{"FAST": fast}}, file{"input" + ext, src})
			want, idx := "top_b", 1
			if fast {
				want, idx = "top_a", 0
			}
			if len(g.Nodes) != 3 || g.Nodes[2].Name != want || g.Nodes[2].Line != 10 || !slices.Equal(g.Edges, [][3]int{{2, idx, 11}}) {
				t.Errorf("%s FAST=%t got %+v %v", ext, fast, g.Nodes, g.Edges)
			}
		}
		g := check(t, file{"test" + ext, src})
		if len(g.Edges) != 0 || len(g.Nodes) != 3 || g.Nodes[2].Name != "`OWNER" {
			t.Errorf("guessed an unknown branch %v %v", g.Nodes, g.Edges)
		}
	}
}

func TestDirectiveMask(t *testing.T) {
	const src = "/*\n#ifdef MAYBE\n*/\nint pre();\r\n# if defined FIRST // first arm\r\nint skip();\r\n# elif !defined (SECOND)\r\nint keep();\r\n#else\r\nint lost();\r\n#endif"
	u := unit{}
	got := u.preprocess(".c", src, request{Defines: map[string]bool{"FIRST": false, "SECOND": false}})
	if len(got) != len(src) || strings.Index(got, "keep") != strings.Index(src, "keep") ||
		strings.Contains(got, "skip") || strings.Contains(got, "lost") || !strings.Contains(got, "pre()") {
		t.Fatal(got)
	}
}

func TestMacroLookupModes(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("defs.svh", "`define WHAT `NAME\n`define NAME core\n")
	write("main.sv", "`include \"defs.svh\"\nmodule `WHAT;\nendmodule\n")
	for _, mode := range [][]string{nil, {"-bounded"}, {"-cache", cache}, {"-cache", cache, "-bounded"}} {
		for _, target := range []string{"core", "alternate", "core"} {
			write("defs.svh", "`define WHAT `NAME\n`define NAME "+target+"\n")
			var b bytes.Buffer
			args := append([]string{"-root", dir, "-json"}, mode...)
			if err := cli(append(args, "query", target), &b); err != nil {
				t.Fatal(err)
			}
			var g graph
			if err := json.Unmarshal(b.Bytes(), &g); err != nil {
				t.Fatal(err)
			}
			if len(g.Nodes) != 1 || g.Nodes[0].Name != target || g.Nodes[0].Line != 2 || g.Nodes[0].Macro == nil || g.Nodes[0].Macro.Name != "`WHAT" || g.Nodes[0].Macro.Line != 1 || g.Nodes[0].Macro.File != 0 {
				t.Errorf("%v expected %s linked through header: %s", mode, target, b.String())
			}
		}
	}
	write("main.sv", "module `FLAG; endmodule")
	for _, key := range []string{"first", "second", "first"} {
		var b bytes.Buffer
		if err := cli([]string{"-root", dir, "-cache", cache, "-D", "FLAG=" + key, "query", key}, &b); err != nil || !strings.Contains(b.String(), "main.sv:1 "+key) {
			t.Errorf("command-line alias %s %v %s", key, err, b.String())
		}
	}
}

func TestMacroBoundaries(t *testing.T) {
	for _, tc := range []string{
		"#define RUN FIRST\n#define FIRST RUN\n",
		"#define RUN leaf\n#undef RUN\n#define RUN(x) (x)\n",
		"#define RUN(x) x(0)\n",
		"/*\n#define RUN leaf\n*/\n",
		"#include \"one.h\"\n#include \"two.h\"\n",
		"#ifdef MAYBE\n#define RUN leaf\n#endif\n",
	} {
		g := check(t, file{"test.c", tc + "int leaf(int x){return x;}\nint top(){return RUN(0);}\n"}, file{"one.h", "#define RUN leaf\n"}, file{"two.h", "#define RUN other\n"})
		if len(g.Edges) > 0 {
			t.Errorf("unexpected alias for %s: %v", tc, g.Edges)
		}
	}
}

func TestMacroSites(t *testing.T) {
	for _, def := range []struct{ path, mark, prefix string }{
		{"unit.c", "#", ""}, {"unit.hpp", "#", ""}, {"unit.v", "`", "`"}, {"unit.sv", "`", "`"},
	} {
		src := strings.ReplaceAll("MARKifdef FAST\nMARKdefine ROUTE a\nMARKelse\nMARKdefine ROUTE b\nMARKendif\n", "MARK", def.mark)
		src += "// " + def.prefix + "ROUTE\n  " + def.prefix + "ROUTE\n\"" + def.prefix + "ROUTE\"\n"
		g := scanRequest(t, request{Action: "macros", Symbol: "ROUTE"}, file{def.path, src})
		if len(g.Macros) != 3 || g.Macros[2].Line != 7 || g.Macros[2].Column != 3 ||
			!g.Macros[0].Conditional || !g.Macros[1].Conditional || g.Macros[2].Origin.Status != "ambiguous" || g.Macros[2].Target != "" {
			t.Fatalf("%s: %v", def.path, g.Macros)
		}
		g = scanRequest(t, request{Action: "macros", Symbol: "ROUTE", Defines: map[string]bool{"FAST": false}}, file{def.path, src})
		if len(g.Macros) != 2 || g.Macros[0].Line != 4 || g.Macros[0].Conditional || g.Macros[1].Origin.Line != 4 || g.Macros[1].Target != "b" {
			t.Fatalf("%s: %v", def.path, g.Macros)
		}
	}
}

func TestMacroSiteIncludes(t *testing.T) {
	root := t.TempDir()
	for p, s := range map[string]string{"alias.h": "#define RUN(x) leaf(x)\n", "app.c": "#include \"alias.h\"\nint f(){return RUN(0);}\n#undef RUN\nint h(){return RUN(0);}\n"} {
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range [][]string{nil, {"-bounded"}} {
		var out bytes.Buffer
		args := append([]string{"-root", root}, mode...)
		if err := cli(append(args, "macros", "RUN"), &out); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if !strings.Contains(text, "app.c:2:16 use RUN -> leaf [resolved alias.h:1]") ||
			!strings.Contains(text, "app.c:3:1 undef RUN") || !strings.Contains(text, "use RUN [unbound]") {
			t.Fatal(text)
		}
	}
}

func TestLargeHeaderMacroStorage(t *testing.T) {
	// Include the same spelling in two headers, at different lines. Resolution
	// must be identical before and after compaction, including before a define.
	var g graph
	var original []unit
	for i, path := range []string{"a.h", "b.h"} {
		u := unit{Macros: map[string][]macroDef{
			"ALIAS": {{Line: 1, Target: "fn"}},
			"COND":  {{Line: 2, Conditional: true}},
			"FN":    {{Line: 3, Function: true}},
			"REDEF": {{Line: 4, Target: "old"}, {Line: 6, Undef: true}, {Line: 9}},
		}}
		for n := 0; n < 1100; n++ {
			u.Macros[fmt.Sprintf("REG_%d", n)] = []macroDef{{Line: n + 10 + i}}
		}
		g.paths = append(g.paths, path)
		g.modules = append(g.modules, module(path))
		original = append(original, u)
		g.appendUnit(u)
	}
	if len(g.units[0].literals) != 1100 || len(g.units[0].Macros) != 4 {
		t.Fatal("expected only plain definitions to be compacted")
	}
	m := g.macroIndex(request{}, g.fileIndex())
	for i, u := range original {
		for _, name := range []string{"REG_0", "REG_1099", "ALIAS", "COND", "FN", "REDEF", "ABSENT"} {
			for _, line := range []int{1, 3, 5, 7, 10, 11, 12, 1111} {
				want, _ := u.localMacro(name, line)
				budget := 512
				got, _ := m.find(i, line, name, nil, &budget)
				if got != want {
					t.Fatalf("%d %s line %d: got %+v want %+v", i, name, line, got, want)
				}
			}
		}
	}
}

func TestMacroInventoryAndVisibility(t *testing.T) {
	files := []file{{"main.c", "#ifdef USE\n#include \"cfg.h\"\n#endif\nint run(){return MASK(2);}\n"}, {"cfg.h", "#define MASK(x) ((x)&1)\n#define Y 1\n#undef Y\n"}}
	all := scanRequest(t, request{Action: "macros", Limit: 1}, files...)
	if all.Total != 2 || all.NextOffset != 1 || all.Macros[0].Name != "MASK" {
		t.Fatal(all)
	}
	named := scanRequest(t, request{Action: "macros", Symbol: "MASK"}, files...)
	origin := named.Macros[0].Origin
	if origin == nil || origin.Status != "conditional" || origin.File != 1 || origin.Line != 1 {
		t.Fatal(origin)
	}
	files[0].Text = "#ifdef USE\n#include \"cfg.h\"\n#endif\n#include \"cfg.h\"\nint run(){return MASK(2);}\n"
	named = scanRequest(t, request{Action: "macros", Symbol: "MASK"}, files...)
	if named.Macros[0].Origin.Status != "unexpanded" {
		t.Fatal(named.Macros)
	}
	files[0].Text = "#ifdef USE\n#include \"cfg.h\"\n#else\n#include \"other.h\"\n#endif\nint run(){return MASK(2);}\n"
	named = scanRequest(t, request{Action: "macros", Symbol: "MASK"}, append(files, file{"other.h", "#define MASK(x) alt(x)"})...)
	if named.Macros[0].Origin.Status != "ambiguous" {
		t.Fatal(named.Macros)
	}
}

func TestCBodyLookup(t *testing.T) {
	g := scanRequest(t, request{Action: "implementations", Symbol: "send_msg"}, file{"a.h", "void send_msg(void);"}, file{"a.c", "void send_msg(void){}"})
	if len(g.Findings) != 1 || g.Findings[0].File != 1 {
		t.Fatal(g.Findings)
	}
}
