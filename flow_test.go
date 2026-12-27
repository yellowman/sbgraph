package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestVerilogFlow(t *testing.T) {
	const source = "module pipe(input clk, input [2:0] idx, output reg valid);\n" +
		"`ifdef ENABLE\n" +
		"  reg [7:0] data;\n" +
		"  always @(posedge clk) begin\n" +
		"    data <= 8'h00;\n" +
		"    data[idx] <= 1'b1;\n" +
		"    if (data <= 8'h7f)\n" +
		"      valid <= data[0];\n" +
		"    $display(\"data <= 0;\"); // data <= 1;\n" +
		"  end\n" +
		"`endif\nendmodule"
	for _, path := range []string{"pipe.v", "pipe.sv"} {
		var in, out bytes.Buffer
		json.NewEncoder(&in).Encode(map[string]string{"Action": "flow", "Path": path, "Symbol": "data", "Text": source})
		if err := run(&in, &out); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(out.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		want := []flowSite{
			{0, 3, "pipe", "data", "declaration"},
			{0, 5, "pipe", "data", "write"},
			{0, 6, "pipe", "data", "write"},
			{0, 7, "pipe", "data", "read"},
			{0, 8, "pipe", "valid", "depends on data"},
		}
		if !slices.Equal(g.Flow, want) {
			t.Errorf("%s: got %+v, want %+v", path, g.Flow, want)
		}
	}
}

func TestVerilogWidePortLists(t *testing.T) {
	const ports = 1024
	var src strings.Builder
	src.WriteString("module sink(\n")
	for i := range ports {
		fmt.Fprintf(&src, "input wire [31:0] p%d,\n", i)
	}
	src.WriteString("input wire probe);\nendmodule\nmodule host(input probe);\nsink u(\n")
	for i := range ports {
		fmt.Fprintf(&src, ".p%d(32'd0),\n", i)
	}
	src.WriteString(".probe(probe));\nendmodule\n")
	var g graph
	f := file{"wide.sv", src.String()}
	if err := g.parse(f, request{}); err != nil {
		t.Fatal(err)
	}
	g.paths = []string{f.Path}
	if err := g.trace(0, f.Text, "probe", g.Nodes, g.units[0].VerilogDecls); err != nil {
		t.Fatal(err)
	}
	if len(g.Flow) != 3 || g.Flow[0].Scope != "sink" || g.Flow[1].Scope != "host" || g.Flow[2].Scope != "host" {
		t.Fatalf("wrong port sites: %+v", g.Flow)
	}
}

func TestFlowBoundaries(t *testing.T) {
	cases := []struct{ path, source, want, avoid string }{
		{"test.c", "int first(int x){int y=\n x+1; /* x */ return y;} int second(){return y;}", "first y return", "second y"},
		{"x.c", "int f(int x){int y=0; int *p=&y; int *q=p; *q=x; return y;}", "f y return", "q depends on x"},
		{"x.c", "int f(int x){int y=x; if(ok){y=0;}return y;}", "f y possible return", "f y return"},
		{"x.py", "def f(x):\n    y = (\n        x + 1\n    )\n    # z = x\n    if ok:\n        y = 0\n    return y", "f y possible return", "z depends"},
		{"x.js", "function a(x){let y=x; return y;} function b(){return y;}", "a y return", "b y"},
	}
	for _, tc := range cases {
		var in, out bytes.Buffer
		json.NewEncoder(&in).Encode(map[string]string{"Action": "flow", "Path": tc.path, "Symbol": "x", "Text": tc.source})
		if err := run(&in, &out); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(out.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		text := ""
		for _, s := range g.Flow {
			text += s.Scope + " " + s.Name + " " + s.Kind + "\n"
		}
		if !strings.Contains(text, tc.want) || strings.Contains(text, tc.avoid) {
			t.Errorf("%s: %s", tc.path, text)
		}
	}
}

func TestVerilogDeclarationSites(t *testing.T) {
	const src = `module sample(
 input wire clk,
 output logic [7:0] first, second
);
 (* keep="true" *) logic [1:0] lanes [0:3], extra;
 wire [7:0] copy;
 always_ff @(posedge clk) begin
   second <= {
      lanes[0], lanes[1], lanes[2], extra
   };
 end
 assign copy = second;
 sink u(.second(copy));
endmodule
`
	for name, line := range map[string]int{"clk": 2, "first": 3, "second": 3, "lanes": 5, "extra": 5, "copy": 6} {
		g := scanRequest(t, request{Action: "flow", Symbol: name}, file{"sample.sv", src})
		var decls []int
		for _, s := range g.Flow {
			if s.Kind == "declaration" {
				decls = append(decls, s.Line)
			}
		}
		if !slices.Equal(decls, []int{line}) {
			t.Errorf("wrong declaration for %s: %v", name, g.Flow)
		}
		if name == "second" && !slices.Contains(g.Flow, flowSite{0, 8, "sample", "second", "write"}) {
			t.Errorf("lost concatenated write: %v", g.Flow)
		}
		if name == "lanes" && !slices.Contains(g.Flow, flowSite{0, 8, "sample", "second", "depends on lanes"}) {
			t.Errorf("lost concatenation: %v", g.Flow)
		}
	}
}

func TestFlowRetention(t *testing.T) {
	for _, count := range []int{593, 1024, 1025} {
		var in, out bytes.Buffer
		text := "module pipe;\nlogic state_q;\ninitial begin\n" + strings.Repeat("state_q = 1;\n", count-1) + "end\nendmodule"
		json.NewEncoder(&in).Encode(map[string]string{"Action": "flow", "Symbol": "state_q", "Path": "pipe.sv", "Text": text})
		if err := run(&in, &out); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(out.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		n := min(count, 1024)
		if len(g.Flow) != n || g.Clipped != (count > 1024) {
			t.Fatalf("%d: got %d clipped=%v", count, len(g.Flow), g.Clipped)
		}
		if g.Flow[0].Kind != "declaration" || g.Flow[n-1].Kind != "write" || g.Flow[n-1].Line != n+2 {
			t.Fatalf("unexpected ends: %v %v", g.Flow[0], g.Flow[n-1])
		}
	}
}
