package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const hierarchySource = `module leaf(input logic clk);
 logic [7:0] busy_q;
 always_ff @(posedge clk) busy_q <= 0;
endmodule
module tile(input logic clk);
 for(genvar i=0;i<2;i++) begin : lane
  leaf u_core(.clk(clk));
 end
endmodule
module board(input logic clk);
 tile u_tile(.clk(clk));
endmodule
module other(input logic clk);
 tile u_tile(.clk(clk));
 logic [7:0] busy_q;
endmodule
module unrelated;
 leaf u_core();
endmodule
`

func TestLocatePath(t *testing.T) {
	for _, q := range []string{"u_tile/lane[1].u_core/busy_q_reg[7]/CE", "u_tile|lane[1]|u_core|busy_q_reg[7]|CE", "board.u_tile.lane[1].u_core.busy_q_reg[7].CE"} {
		g := scanRequest(t, request{Action: "locate", Symbol: q, Top: "board"}, file{"design.sv", hierarchySource})
		p := g.Location
		if len(g.Instances) != 2 || g.Instances[0].Owner != "board" || g.Instances[1].Owner != "tile" || g.Instances[1].NameLine != 7 || g.Instances[1].Scope != "lane" || p.Ambiguous || !p.Indexed || p.Path != q || p.Pin != "CE" || p.Tail != "busy_q_reg[7]" {
			t.Fatalf("join %+v %+v", p, g.Instances)
		}
		if len(g.Flow) != 2 || g.Flow[0].Line != 2 || g.Flow[1].Line != 3 || g.Flow[0].Scope != "leaf" || !slices.Equal(p.Signals, []string{"busy_q"}) {
			t.Fatalf("crossed a module boundary %+v %+v", p, g.Flow)
		}
	}
}

func TestLocateAlternatives(t *testing.T) {
	f := file{"design.sv", hierarchySource}
	r := request{Action: "locate", Symbol: "unknown/u_tile/lane[0].u_core/busy_q_reg_rep__4/C"}
	g := scanRequest(t, r, f)
	if len(g.Instances) != 3 || !g.Location.Ambiguous || g.Location.Prefix != "unknown" || len(g.Flow) != 2 || g.Location.Matched != "u_tile/lane[0]/u_core" {
		t.Fatalf("lost alternatives: %+v %+v", g.Location, g.Instances)
	}
	r.Top = "different"
	g = scanRequest(t, r, f)
	if len(g.Instances) != 0 || len(g.Flow) != 0 || g.Location.Matched != "" {
		t.Fatal("ignored explicit root")
	}
	r.Top = "board"
	r.Symbol = "u_tile/bad[0].u_core/busy_q_reg/C"
	g = scanRequest(t, r, f)
	if len(g.Instances) != 1 || len(g.Flow) != 0 || g.Location.Matched != "u_tile" || g.Location.Tail != "bad[0]/u_core/busy_q_reg" {
		t.Fatal("crossed an unknown scope")
	}
	r.Symbol = "u_tile/lane[0].u_core/nonexistent_reg/D"
	g = scanRequest(t, r, f)
	if len(g.Flow) != 0 || len(g.Instances) != 2 {
		t.Fatal("synthesized name invented a signal")
	}
}

func TestLocateCLI(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "top.sv"), []byte(hierarchySource), 0600); err != nil {
		t.Fatal(err)
	}
	const path = "u_tile/lane[0].u_core/busy_q_reg[4]/D"
	var prev string
	for _, mode := range [][]string{nil, {"-bounded"}, {"-cache", cache}, {"-bounded", "-cache", cache}} {
		args := append([]string{"-json", "-root", root, "-top", "board"}, mode...)
		var buf bytes.Buffer
		if err := cli(append(args, "locate", path), &buf); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(buf.Bytes(), &g); err != nil || len(g.Flow) != 2 || len(g.Instances) != 2 || g.Location.Top != "board" {
			t.Fatal(err, buf.String())
		}
		if prev != "" && prev != buf.String() {
			t.Fatal("different cache result")
		}
		prev = buf.String()
	}
	var buf bytes.Buffer
	if err := cli([]string{"-root", root, "-top", "board", "locate", path}, &buf); err != nil || !strings.Contains(buf.String(), "leaf.busy_q [candidate write]") {
		t.Fatal(err, buf.String())
	}
	for _, p := range []string{"...", "u*", "broken[foo]", "u[1", "/", strings.Repeat("a/", 130)} {
		if _, err := parseEndpoint(p, ""); err == nil {
			t.Errorf("invalid path %q", p)
		}
	}
}

func TestLocateExternalAndDuplicate(t *testing.T) {
	f := file{"top.v", "module top;\n fifo u_q();\nendmodule\n"}
	r := request{Action: "locate", Symbol: "u_q/mem_reg_bram_8/CLKBWRCLK", Top: "top"}
	g := scanRequest(t, r, f)
	if len(g.Instances) != 1 || g.Instances[0].Type != "fifo" || g.Location.Pin != "CLKBWRCLK" || len(g.Flow) != 0 || len(g.Nodes) != 1 {
		t.Fatalf("external: %+v", g)
	}
	src := "module fifo;\nwire mem;\nendmodule\n"
	g = scanRequest(t, r, f, file{"f1.v", src}, file{"f2.v", src})
	if !g.Location.Ambiguous || len(g.Flow) != 2 || len(g.Nodes) != 3 {
		t.Fatalf("duplicates: %+v", g)
	}
}

func TestLocateRAMPin(t *testing.T) {
	f := file{"ram.sv", "module ram;\n logic [7:0] a_word_cache_q;\n initial a_word_cache_q = 0;\nendmodule\n"}
	for _, pin := range []string{"DINBDIN[7]", "DINADIN[0]", "DINPBDINP[1]", "DOUTADOUT[3]", "DOUTPBDOUTP[0]", "ADDRARDADDR[14]", "ADDRBWRADDR[2]", "WEA[1]", "WEBWE[7]", "ENARDEN", "RSTRAMB"} {
		path := "a_word_cache_q_reg/" + pin
		g := scanRequest(t, request{Action: "locate", Symbol: path}, f)
		p := g.Location
		if p.Path != path || p.Pin != pin || p.Tail != "a_word_cache_q_reg" || !slices.Equal(p.Signals, []string{"a_word_cache_q"}) || len(g.Flow) != 2 || g.Flow[1].Kind != "write" {
			t.Errorf("%s: %+v %+v", path, p, g.Flow)
		}
	}
	for _, name := range []string{"lane[7]", "DINBDIN_extra[7]", "DINBDIN[1][2]", "ENARDEN[0]", "DINBDIN[7]/u_ram"} {
		p, err := parseEndpoint("top/"+name, "")
		if err != nil || p.Pin != "" || p.signalIndex != len(p.raw)-1 {
			t.Errorf("misread hierarchy %q: %+v %v", name, p, err)
		}
	}
}

func TestDecoratedRegister(t *testing.T) {
	for _, tail := range []string{
		"busy_q_reg[0]_rep", "busy_q_reg[3]_replica", "busy_q_reg[1]_replica_1",
		"busy_q_reg[3]_rep__6", "busy_q_reg[epoch][10]", "busy_q_reg[epoch][10]_rep__4", "busy_q_reg[3][2]_rep__0",
	} {
		path := "u_tile/lane[1]/u_core/" + tail + "/D"
		g := scanRequest(t, request{Action: "locate", Symbol: path, Top: "board"}, file{"design.sv", hierarchySource})
		p := g.Location
		if p.Path != path || p.Pin != "D" || p.Tail != tail || !p.Indexed || p.Matched != "u_tile/lane[1]/u_core" || !slices.Equal(p.Signals, []string{"busy_q"}) || len(g.Flow) != 2 || g.Flow[1].Kind != "write" {
			t.Fatalf("%s: %+v %+v", path, p, g.Flow)
		}
	}
	for _, bad := range []string{
		"busy_q_reg[0]_rep_5", "busy_q_reg[3]_replica_", "busy_q_reg[1]_replica__5",
		"busy_q_reg[1]_replica_1/u", "busy_q_reg[3]_replica_1tail",
		"bad[epoch][10]", "busy_q_reg[3]_rep__", "busy_q_reg[3]_rep__-1", "busy_q_reg[3]_rep__1tail", "busy_q_reg[][3]", "busy_q_reg[3:0]", "busy_q_reg[-1]", "busy_q_reg[bad name][2]", "busy_q_reg[epoch][3", "busy_q_reg[3]_rep__2/u", "busy_q_reg[field]/u", "busy_q_reg[0]_rep__3[2]",
	} {
		if _, err := parseEndpoint("core/"+bad+"/D", ""); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestPlainVerilogBuildSelectsRegisterWrite(t *testing.T) {
	header := file{"select.vh", "`ifdef FPGA\n`define CORE fpga_impl\n`else\n`define CORE sim_impl\n`endif\n"}
	board := file{"board.v", "`include \"select.vh\"\nmodule board;\n `CORE u();\nendmodule\n"}
	impl := file{"impl.v", "module fpga_impl;\n reg word_q;\n initial word_q = 1;\nendmodule\nmodule sim_impl;\n reg word_q;\n initial word_q = 0;\nendmodule\n"}
	for _, tc := range []struct {
		fpga          bool
		module        string
		define, write int
	}{{true, "fpga_impl", 2, 3}, {false, "sim_impl", 4, 7}} {
		g := scanRequest(t, request{Action: "locate", Top: "board", Symbol: "u/word_q_reg[0]/Q", Defines: map[string]bool{"FPGA": tc.fpga}}, header, board, impl)
		if len(g.Instances) != 1 || g.Instances[0].Type != tc.module {
			t.Fatalf("FPGA=%v: %+v", tc.fpga, g.Instances)
		}
		origin := g.Instances[0].TypeMacro
		if origin == nil || origin.File != 0 || origin.Line != tc.define {
			t.Fatalf("FPGA=%v: %+v", tc.fpga, origin)
		}
		want := []flowSite{{2, tc.write - 1, tc.module, "word_q", "declaration"}, {2, tc.write, tc.module, "word_q", "write"}}
		if !slices.Equal(g.Flow, want) {
			t.Fatalf("FPGA=%v: %+v", tc.fpga, g.Flow)
		}
	}
}

func TestLocateFSMHint(t *testing.T) {
	const cell = "FSM_sequential_st_reg[1]_rep"
	const src = "module top;\n engine u();\nendmodule\nmodule other;\n logic st;\n initial st = 1;\nendmodule\nmodule engine;\n"
	lookup := func(path, body, top string) *graph {
		g := scanRequest(t, request{Action: "locate", Symbol: path, Top: top, Defines: map[string]bool{"DISABLED": false}}, file{"fsm.sv", src + body + "\nendmodule\n"})
		return &g
	}
	const active = " logic [2:0] st;\n always_ff @(posedge clk) st <= 0;\n"
	for _, tail := range []string{cell, "FSM_sequential_st_reg[0]", "FSM_sequential_st_reg[2]_replica_3"} {
		path := "u/" + tail + "/D"
		g := lookup(path, active, "top")
		p := g.Location
		if !p.Inferred || p.Path != path || p.Tail != tail || p.Pin != "D" || !slices.Equal(p.Signals, []string{"st"}) || len(g.Flow) != 2 || g.Flow[0].Scope != "engine" || g.Flow[1].Kind != "write" {
			t.Fatalf("%s: %+v %+v", path, p, g.Flow)
		}
	}
	g := lookup("u/"+cell+"/D", active+" logic FSM_sequential_st;", "top")
	if g.Location.Inferred || !slices.Equal(g.Location.Signals, []string{"FSM_sequential_st"}) {
		t.Fatalf("exact match: %+v", g.Location)
	}
	for _, tc := range []struct{ path, body, top string }{
		{"u/" + cell, " logic st;", "top"},
		{"u/" + cell, " initial st = 0;", "top"},
		{"u/" + cell, " logic st;\n`ifdef DISABLED\n initial st = 0;\n`endif", "top"},
		{"u/" + cell, active + "endmodule\nmodule engine;", "top"},
		{"u/missing/" + cell, active, "top"},
		{cell, active, ""},
		{"u/FSM_other_st_reg[0]", active, "top"},
	} {
		g := lookup(tc.path, tc.body, tc.top)
		if g.Location.Inferred || len(g.Flow) != 0 {
			t.Errorf("%+v: %+v %+v", tc, g.Location, g.Flow)
		}
	}
}

func TestFSMConditionalWrite(t *testing.T) {
	root := t.TempDir()
	const src = "module engine;\n logic [2:0] st;\n`ifdef FLAG\n initial st = 0;\n`endif\nendmodule\n"
	if err := os.WriteFile(filepath.Join(root, "state.sv"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags []string
		want  bool
	}{
		{[]string{"-U", "FLAG"}, false},
		{[]string{"-D", "FLAG=0"}, true},
		{nil, true}, // Without a build selection both branches remain visible.
	} {
		args := append([]string{"-json", "-root", root, "-top", "engine"}, tc.flags...)
		var buf bytes.Buffer
		if err := cli(append(args, "locate", "FSM_sequential_st_reg[1]_rep/D"), &buf); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(buf.Bytes(), &g); err != nil || g.Location == nil || g.Location.Inferred != tc.want || (len(g.Flow) == 2) != tc.want {
			t.Fatalf("%v: %v %s", tc.flags, err, buf.String())
		}
	}
}

func TestVivadoPrimitivePins(t *testing.T) {
	f := file{"mem.sv", "module top;\n logic [7:0] mem;\n initial mem = 0;\nendmodule\n"}
	for _, tc := range []struct{ cell, pin string }{
		{"RAMA", "WADR0"}, {"RAMH", "ADR0"}, {"RAMB", "RADR4"},
		{"RAMA_D1", "WADR0"}, {"RAMB_D1", "WADR0"}, {"RAMC_D1", "WADR0"}, {"RAMD_D1", "WADR0"},
		{"RAME_D1", "WADR0"}, {"RAMF_D1", "WADR0"}, {"RAMG_D1", "WADR0"}, {"RAMH_D1", "ADR0"},
		{"mem_reg_uram_8", "ADDR_A[0]"}, {"mem_reg_uram_8", "ADDR_B[22]"},
		{"mul/DSP_A_B_DATA_INST", "CEB2"},
		{"offset_reg/DSP_A_B_DATA_INST", "A[13]"},
		{"stride_reg/DSP_A_B_DATA_INST", "B[0]"},
	} {
		path := tc.cell + "/" + tc.pin
		g := scanRequest(t, request{Action: "locate", Symbol: path, Top: "top"}, f)
		p := g.Location
		if p.Path != path || p.Tail != tc.cell || p.Pin != tc.pin {
			t.Errorf("%s: %+v", path, p)
		}
		if tc.cell == "mem_reg_uram_8" && (!slices.Equal(p.Signals, []string{"mem"}) || len(g.Flow) != 2) {
			t.Errorf("%s: %+v", path, g.Flow)
		}
	}
	for _, path := range []string{
		"RAMA_D2/WADR0", "RAMH_D10/ADR0", "RAMI_D1/WADR0", "RAMD32_D1/WADR0",
		"tile/A[13]", "tile/B[0]", "tile/CEB2", "RAMA/WADR0/u", "RAMA/WADR0[1]", "RAMH/ADR5", "DSP_A_B_DATA_INST/A[1][0]", "DSP_A_B_DATA_INST/B[0]/core", "other_DSP_A_B_DATA_INST/A[13]", "tile/ADDR_A[0]", "tile/ADR0", "mem_reg_uram_8/ADDR_A[0][1]",
	} {
		p, err := parseEndpoint(path, "")
		if err != nil || p.Pin != "" || p.signalIndex != len(p.raw)-1 {
			t.Errorf("misread hierarchy %q: %+v %v", path, p, err)
		}
	}
}
