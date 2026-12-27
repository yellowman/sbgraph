package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

var examples = map[string]string{
	"input.metal": "float leaf(float x){return x;} kernel void top(device float *x [[buffer(0)]], uint i [[thread_position_in_grid]]) { x[i]=leaf(x[i]); }",
	"input.cu":    "__global__ void leaf(int *x){x[threadIdx.x]=2;} void top(int *x){leaf<<<1,32>>>(x);}",
	"input.cuh":   "__device__ float leaf(float x){return x;} __global__ void top(float *x){*x=leaf(*x);}",
	"input.js":    "export const leaf=()=>42; function top(){ return leaf(); }",
	"input.cpp":   "namespace lib { struct A { int leaf(){ return 1; } int top() const {return this->leaf();} }; }",
	"input.java":  "class T { int leaf(){return 1;} int top() { return leaf(); } }",
	"input.adb":   "procedure Leaf is begin null; end Leaf;\nprocedure Top is begin LEAF; end Top;",
	"input.f90":   "subroutine Leaf()\nend subroutine\nsubroutine Top()\ncall LEAF()\nend subroutine\n",
	"input.pl":    "sub leaf { 1; } sub top { leaf(); }",
	"input.rb":    "class A\n def leaf\n 1\n end\n def top\n leaf()\n end\nend",
	"input.py":    "def leaf(): return 1\ndef top(): return leaf()",
	"input.asm":   "leaf PROC\n ret\nleaf ENDP\ntop PROC\n call leaf\n call rax\ntop ENDP",
	"input.S":     ".text\nleaf:\n ret\ntop:\n.Lloop:\n callq leaf@PLT\n call *%rax\n",
	"input.nasm":  "global top\nleaf:\n ret\ntop:\n.loop:\n call leaf ; call leaf\n",
	"arm.s":       "leaf: ret\ntop: bl leaf\n blr x0",
	"riscv.s":     "leaf: ret\ntop: jal ra, leaf\n",
	"plan9.s":     "TEXT ·leaf(SB),$0\n RET\nTEXT ·top(SB),$0\n CALL ·leaf(SB)",
}

func check(t *testing.T, fs ...file) graph {
	t.Helper()
	var in, out bytes.Buffer
	for _, f := range fs {
		if err := json.NewEncoder(&in).Encode(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(&in, &out); err != nil {
		t.Fatal(err)
	}
	var graph graph
	if err := json.Unmarshal(out.Bytes(), &graph); err != nil {
		t.Fatal(err)
	}
	return graph
}
func TestLanguages(t *testing.T) {
	for path, text := range examples {
		t.Run(path, func(t *testing.T) {
			g := check(t, file{path, text})
			if len(g.Nodes) != 2 || len(g.Edges) != 1 || g.Edges[0][0] != 1 || g.Edges[0][1] != 0 {
				t.Fatalf("%+v", g)
			}
		})
	}
}
func TestStaticInline(t *testing.T) {
	g := check(t, file{"src.h", "static inline int dual(int i){return i;}"}, file{"src.c", "int top(int i){if(dual(i)) return dual(i);return 0;}"})
	if len(g.Edges) != 2 {
		t.Fatalf("%+v", g)
	}
}

func TestResolution(t *testing.T) {
	for _, tt := range []struct {
		name     string
		files    []file
		expected [][2]int
	}{
		{"Python import", []file{{"a.py", "def leaf(): pass"}, {"b.py", "def leaf(): pass"}, {"c.py", "from a import leaf as chosen\ndef top(): return chosen()"}}, [][2]int{{2, 0}}},
		{"JS import", []file{{"a.js", "export function leaf(){}"}, {"b.js", "function leaf(){}"}, {"c.js", "import {leaf as run} from './a.js'; function top(){run()}"}}, [][2]int{{2, 0}}},
		{"Python type", []file{{"a.py", "class A:\n def run(self): pass\nclass B:\n def run(self): pass\ndef top(a:A): a.run()"}}, [][2]int{{2, 0}}},
		{"Java type", []file{{"A.java", "class A { void run(){} } class B { void run(){} void top(A arg){ arg.run(); } }"}}, [][2]int{{2, 0}}},
		{"C++ type", []file{{"a.cc", "struct A{void run(){}}; struct B{void run(){}}; void top(A arg){arg.run();}"}}, [][2]int{{2, 0}}},
		{"JS callback", []file{{"a.js", "function invoke(fn){fn()} function leaf(){} function top(){invoke(leaf)}"}}, [][2]int{{2, 0}, {0, 1}}},
		{"C pointer", []file{{"a.c", "static int leaf(void){return 0;} struct ops a={.go=leaf};"}, {"b.c", "int invoke(struct ops *p){return p->go();}"}}, [][2]int{{1, 0}}},
		{"C local pointer", []file{{"a.c", "int leaf(void){return 1;} int top(void){int (*cb)(void)=leaf; return (*cb)();}"}}, [][2]int{{1, 0}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := check(t, tt.files...)
			if len(g.Edges) != len(tt.expected) {
				t.Fatalf("%+v", g)
			}
			for i, e := range g.Edges {
				if [2]int{e[0], e[1]} != tt.expected[i] {
					t.Fatalf("%+v", g)
				}
			}
		})
	}
}

func TestCompactAnswers(t *testing.T) {
	for _, tt := range []struct {
		action       string
		nodes, edges int
	}{
		{"query", 1, 0}, {"callers", 2, 1}, {"impact", 3, 2}, {"callees", 2, 1},
	} {
		var in, out bytes.Buffer
		input := map[string]string{"Action": tt.action, "Symbol": "mid", "Path": "test.js", "Text": "function unrelated(){} function leaf(){} function mid(){leaf()} function top(){mid()} function outer(){top()}"}
		if err := json.NewEncoder(&in).Encode(input); err != nil {
			t.Fatal(err)
		}
		if err := run(&in, &out); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(out.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		if len(g.Nodes) != tt.nodes || len(g.Edges) != tt.edges {
			t.Fatalf("%s: %+v", tt.action, g)
		}
		for _, e := range g.Edges {
			if e[0] >= len(g.Nodes) || e[1] >= len(g.Nodes) {
				t.Fatal("dangling edge")
			}
		}
	}
}

func TestBSDAssembly(t *testing.T) {
	g := check(t, file{"a.S", "ENTRY(one)\n ret\nEND(one)\nENTRY(two)\n call _C_LABEL(one)\nEND(two)\n"})
	if len(g.Nodes) != 2 || len(g.Edges) != 1 || g.Edges[0][2] != 5 {
		t.Fatalf("%+v", g)
	}
}
func init() {
	examples["input.ts"] = "function leaf(): void {} function top(){leaf()}"
	examples["input.tsx"] = "function leaf(){} function top(){leaf()}"
	examples["input.rs"] = "fn leaf() {} fn top(){leaf();}"
	examples["input.cs"] = "class Cat {void leaf(){} void top(){leaf();}}"
	examples["input.php"] = "<?php function leaf(){} function top(){leaf();}"
	examples["input.swift"] = "func leaf() {}\nfunc top(){leaf()}"
	examples["input.kt"] = "fun leaf() {}\nfun top(){leaf()}"
	examples["input.lua"] = "function leaf() end\nfunction top() leaf() end"
	examples["input.sh"] = "leaf(){ true; }\ntop(){ leaf; }"
	examples["input.sql"] = "CREATE FUNCTION leaf() RETURNS integer AS $$ SELECT 1 $$ LANGUAGE SQL; CREATE FUNCTION top() RETURNS integer AS $$ SELECT leaf() $$ LANGUAGE SQL;"
	examples["input.zig"] = "fn leaf() void {} fn top() void {leaf();}"
	examples["input.sv"] = "module leaf(); endmodule\nmodule top(); leaf u(); endmodule"
	examples["input.vhd"] = "entity leaf is end entity; architecture rtl of leaf is begin end architecture; entity top is end entity; architecture rtl of top is begin u: entity work.leaf; end architecture;"
}

func TestStructuralLanguages(t *testing.T) {
	for _, f := range []file{
		{"hdl.v", "module leaf(); endmodule\nmodule top(input x); leaf #(.W(1)) u(.x(x)); endmodule"},
		{"task.sv", "module top(); function automatic int add(int a); add=a+1; endfunction task show(); x=add(2); endtask endmodule"},
		{"hdl.vhdl", "entity leaf is end leaf; architecture rtl of leaf is function plus(a:integer) return integer is begin return a+1; end function; begin y <= plus(1); end rtl;"},
		{"x.sql", "create table items(id int);create view products as select * from items;"},
		{"x.cs", "class Cat {void leaf(){} void top(){this.leaf();}}"},
		{"x.rs", "struct X; impl X {fn run(&self) {self.test()} fn test(&self) {}}"},
	} {
		t.Run(f.Path, func(t *testing.T) {
			if g := check(t, f); len(g.Edges) != 1 {
				t.Fatalf("%+v", g)
			}
		})
	}
}

func TestVerilogGenerateInstances(t *testing.T) {
	const source = `module top #(parameter N=2) (input wire [N-1:0] bits);
  genvar i;
  leaf direct(.x(bits[0]));
  generate
    for (i=0; i<N; i=i+1) begin : lane
      leaf indexed(.x(bits[i]));
      if (i == 0) begin : first
        leaf #(.P(i)) configured(.x(bits[i]));
      end
    end
  endgenerate
  if (N > 0) leaf simple(.x(bits[0]));
  // leaf comment(.x(bits[0]));
  initial $display("leaf string_instance();");
endmodule
module other(input wire x);
  task automatic leaf(input integer value);
    $display("%0d", value);
  endtask
  always @* begin
    case (x)
      1'b0: leaf(x);
      default: leaf(42);
    endcase
  end
endmodule`
	// One edge per source site, even when the loop elaborates several copies.
	// Procedural calls bind to the task, instances to the module.
	want := [][3]int{{1, 0, 3}, {1, 0, 6}, {1, 0, 8}, {1, 0, 12}, {2, 3, 22}, {2, 3, 23}}
	for _, path := range []string{"top.v", "top.sv", "top.vh", "top.svh"} {
		g := check(t, file{"leaf.v", "module leaf #(parameter P=0) (input x); endmodule"}, file{path, source})
		if !slices.Equal(g.Edges, want) {
			t.Errorf("%s: edges %v, want %v (nodes %+v)", path, g.Edges, want, g.Nodes)
		}
	}
}

func TestSwiftScannerAndReceivers(t *testing.T) {
	g := check(t, file{"model.swift", `struct Cat {
 func leaf() {}
 func top(){self.leaf()}
}
struct Dog {func leaf() {}}
extension Cat {func run(){leaf()}}
func send(_ animal: Cat) {
 let text = ##"animal.leaf()"##
 // animal.leaf()
 animal.leaf()
}`})
	if len(g.Nodes) != 5 || len(g.Edges) != 3 {
		t.Fatalf("%+v", g)
	}
	for i, e := range g.Edges {
		if e[1] != 0 || e[2] != []int{3, 6, 10}[i] {
			t.Fatalf("%+v", g)
		}
	}
}

func TestGPUCrossFile(t *testing.T) {
	g := check(t, file{"helpers.cuh", "__host__ __device__ inline float scale(float x){return x*2;}"}, file{"gpu.cu", "#include \"helpers.cuh\"\n__global__ void fill(float *x){x[0]=scale(1);}\nvoid run(float *x){fill<<<1,\n32>>>(x);}"})
	if len(g.Nodes) != 3 || len(g.Edges) != 2 || g.Nodes[2].Line != 3 {
		t.Fatalf("%+v", g)
	}
	g = check(t, file{"draw.metal", "#include <metal_stdlib>\nusing namespace metal;\nfloat4 tint(float4 c){return c;}\nvertex float4 pos(uint vid [[vertex_id]]){return tint(float4(1));}\nfragment float4 color(float4 p [[stage_in]]){return tint(p);}"})
	if len(g.Nodes) != 3 || len(g.Edges) != 2 || g.Nodes[2].Line != 5 {
		t.Fatalf("%+v", g)
	}
}
