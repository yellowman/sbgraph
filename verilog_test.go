package main

import (
	"slices"
	"testing"
)

func TestVerilogAttributeRecovery(t *testing.T) {
	// The grammar can lose the whole parent under an ERROR even though
	// the attribute and both instances are valid after macro expansion.
	src := "module leaf #(parameter P=0)(input d); endmodule\n" +
		"`define STYLE (* keep = \"true\" *)\n" +
		"module top #(parameter N=1)(input clk,d);\n" +
		"  if (N > 0) begin : lane\n" +
		"    `STYLE logic [3:0] x;\n" +
		"    leaf u(.d(d));\n" +
		"    leaf #(.P(N)) v(.d(x[1]));\n" +
		"  end\n" +
		"endmodule\n"
	g := check(t, file{"top.sv", src})
	want := [][3]int{{1, 0, 6}, {1, 0, 7}}
	if len(g.Nodes) != 2 || g.Nodes[1].Name != "top" || g.Nodes[1].Line != 3 || g.Nodes[1].End != 9 || !slices.Equal(g.Edges, want) {
		t.Fatalf("nodes %+v edges %v, want top and %v", g.Nodes, g.Edges, want)
	}
}

func TestVerilogRecoveryBoundaries(t *testing.T) {
	src := "module leaf(); endmodule\n" +
		"module top;\n" +
		"initial begin : leaf\n  foo();\nend\n" +
		"// leaf comment();\n" +
		"initial $display(\"leaf message();\");\n" +
		"`define BODY \\\n   leaf macro_body();\n" +
		"leaf a(); leaf b();\n" +
		"`ATTR logic [6:0] w;\nendmodule"
	g := check(t, file{"top.sv", src})
	want := [][3]int{{1, 0, 10}, {1, 0, 10}}
	if !slices.Equal(g.Edges, want) {
		t.Fatalf("got edges %v, want %v", g.Edges, want)
	}
}

func TestVerilogRecoveryAlternatives(t *testing.T) {
	src := "module a #(parameter P=0)(); endmodule\nmodule b(); endmodule\n" +
		"module top;\n`ifdef NETLIST\n" +
		"`ifdef FIRST\na u_net (\n`else\nb u_net (\n`endif\n" +
		"`else\na #(.P(0)) dut (\n`endif\n);\nendmodule"
	g := check(t, file{"test.sv", src})
	if !slices.Contains(g.Edges, [3]int{2, 0, 11}) {
		t.Fatalf("missing complete site: %+v", g)
	}
}

func TestVerilogRecoveryPreservesAttributedDefinition(t *testing.T) {
	src := "module leaf(); endmodule\n(* keep=\"yes\" *)\nmodule top;\n leaf u();\nendmodule\n" +
		"`define STYLE (* keep = \"true\" *)\nmodule other;\n" +
		"if (1) begin : lane\n `STYLE logic [3:0] x;\n leaf v();\n end\nendmodule\n"
	g := check(t, file{"top.sv", src})
	if len(g.Nodes) != 3 || len(g.Edges) != 2 || g.Nodes[1].Name != "top" || g.Nodes[1].Line != 2 {
		t.Fatalf("duplicate module or lost parser span: %+v %v", g.Nodes, g.Edges)
	}
}
