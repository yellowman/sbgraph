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

const pinCollisionRTL = `module capture(input wire clk);
  reg word_q;
  always @(posedge clk) word_q <= 1'b1;
endmodule
module stage;
  capture CE(), R(), REGCEB(), ENARDEN(), WADR0(), A[15:0]();
  capture DINBDIN[7:0]();
endmodule
module shell;
  stage DP(), RAMA(), DSP_A_B_DATA_INST();
  for (genvar i=0; i<2; i++) begin : bank
    capture CE();
  end
  capture R();
endmodule
module other;
  capture dummy(), CE(), WADR0();
  reg word_q;
  initial word_q = 0;
endmodule
`

func TestLocateTerminalChild(t *testing.T) {
	f := file{"pins.sv", pinCollisionRTL}
	for _, path := range []string{
		"DP/CE", "DP/R", "DP/ENARDEN", "DP/REGCEB",
		"RAMA/CE", "RAMA/R", "RAMA/ENARDEN", "RAMA/REGCEB", "RAMA/WADR0",
		"shell/R", "shell.bank[1].CE", "DSP_A_B_DATA_INST|A[13]", "DP/DINBDIN[7]",
	} {
		g := scanRequest(t, request{Action: "locate", Top: "shell", Symbol: path}, f)
		p := g.Location
		want := strings.NewReplacer(".", "/", "|", "/").Replace(path)
		if p.Path != path || p.Matched != want || p.Tail != "" || p.Pin != "" || p.Prefix != "" ||
			p.Ambiguous || len(g.Instances) == 0 || len(g.Flow) != 0 || len(p.Signals) != 0 ||
			p.Indexed != strings.Contains(path, "[") {
			t.Errorf("%s: %+v chain=%+v", path, p, g.Instances)
		}
	}
	// A child named CE in another module cannot steal this pin. The nested
	// CE instance earlier in the path is part of the correct chain.
	path := "DP/CE/word_q_reg/CE"
	g := scanRequest(t, request{Action: "locate", Top: "shell", Symbol: path}, f)
	if p := g.Location; p.Pin != "CE" || p.Matched != "DP/CE" || p.Tail != "word_q_reg" || p.Ambiguous ||
		!slices.Equal(p.Signals, []string{"word_q"}) || len(g.Flow) != 2 || g.Flow[0].Scope != "capture" {
		t.Fatalf("lost register behind child: %+v %+v", p, g.Flow)
	}
}

func TestLocatePinRequiresConnectedAlternative(t *testing.T) {
	f := file{"pins.sv", pinCollisionRTL}
	for _, tc := range []struct{ path, top, pin string }{
		{"word_q_reg/CE", "", "CE"}, {"unknown/CE", "", "CE"},
		{"RAMA/WADR0", "other", "WADR0"}, {"unmatched/DSP_A_B_DATA_INST/A[13]", "shell", "A[13]"},
		{"DP/missing/CE", "shell", "CE"}, {"DP/word_q_reg/CE", "shell", "CE"},
	} {
		g := scanRequest(t, request{Action: "locate", Symbol: tc.path, Top: tc.top}, f)
		if g.Location.Pin != tc.pin || g.Location.Ambiguous {
			t.Errorf("unrelated child stole %s: %+v", tc.path, g.Location)
		}
	}
	g := scanRequest(t, request{Action: "locate", Symbol: "unknown/DP/CE"}, f)
	if p := g.Location; p.Matched != "DP/CE" || p.Prefix != "unknown" || p.Pin != "" || p.Ambiguous {
		t.Errorf("connected suffix: %+v", p)
	}
}

func TestLocateCompetingParents(t *testing.T) {
	const rtl = `module a; stage u(); endmodule
module b; capture u(); endmodule
`
	f := file{"design.sv", pinCollisionRTL + rtl}
	for _, tc := range []struct {
		top, pin  string
		ambiguous bool
	}{
		{"a", "", false}, {"b", "CE", false}, {"", "", true},
	} {
		g := scanRequest(t, request{Action: "locate", Symbol: "u/CE", Top: tc.top}, f)
		if p := g.Location; p.Pin != tc.pin || p.Ambiguous != tc.ambiguous {
			t.Errorf("top=%q: %+v", tc.top, p)
		}
	}
	alt := file{"another.v", "module stage; capture CE(); endmodule\n"}
	g := scanRequest(t, request{Action: "locate", Top: "a", Symbol: "u/CE"}, f, alt)
	if p := g.Location; !p.Ambiguous || p.Pin != "" || p.Matched != "u/CE" || len(g.Instances) != 3 {
		t.Fatalf("duplicate parents: %+v %+v", p, g.Instances)
	}
}

func TestLocatePinChildCacheModes(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pins.sv"), []byte(pinCollisionRTL), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"RAMA/WADR0", "DP/CE/word_q_reg/CE", "DSP_A_B_DATA_INST/A[13]"} {
		var first []byte
		for _, mode := range [][]string{nil, {"-bounded"}, {"-cache", cache}, {"-cache", cache}, {"-bounded", "-cache", cache}} {
			args := append([]string{"-json", "-root", root, "-top", "shell"}, mode...)
			var out bytes.Buffer
			if err := cli(append(args, "locate", path), &out); err != nil {
				t.Fatal(err)
			}
			var g graph
			if err := json.Unmarshal(out.Bytes(), &g); err != nil {
				t.Fatal(err)
			}
			if (g.Location.Pin != "") != (path == "DP/CE/word_q_reg/CE") || g.Location.Path != path {
				t.Fatalf("unexpected match: %+v", g.Location)
			}
			if first != nil && !bytes.Equal(first, out.Bytes()) {
				t.Fatalf("cache changed %q with %v", path, mode)
			}
			first = out.Bytes()
		}
	}
}

func TestLocateTerminalRecovery(t *testing.T) {
	// Build an explicit recovery case rather than relying on a particular
	// grammar revision to reject a particular piece of source.
	raw := graph{units: []unit{{}}}
	if err := raw.recoverVerilog(0, "module shell; stage u(); endmodule", nil); err != nil {
		t.Fatal(err)
	}
	if len(raw.units[0].Instances) != 1 || !raw.units[0].Instances[0].Recovered {
		t.Fatal("missing recovered parent")
	}
	parent := instanceSite{instanceFact: raw.units[0].Instances[0]}
	terminal := instanceSite{instanceFact: instanceFact{Owner: "stage", Type: "capture", Name: "CE"}}
	for _, tc := range []struct {
		path  string
		weak  bool
		pin   string
		count int
	}{
		{"u/CE", false, "", 2},
		{"u/CE", true, "CE", 1},
		{"u/word_q_reg/CE", true, "CE", 1},
	} {
		terminal.Recovered = tc.weak
		p, err := parseEndpoint(tc.path, "shell")
		if err != nil {
			t.Fatal(err)
		}
		g := graph{Location: p, Instances: []instanceSite{parent, terminal}}
		if err := g.locate(macroIndex{}); err != nil {
			t.Fatal(err)
		}
		if p.Pin != tc.pin || len(g.Instances) != tc.count || !g.Instances[0].Recovered ||
			p.Ambiguous != (tc.weak && tc.path == "u/CE") {
			t.Fatalf("recovery %+v: %+v %+v", tc, p, g.Instances)
		}
	}
}

func TestLocatePinSignalIsolation(t *testing.T) {
	// Both spellings can gather sites before the hierarchy is resolved.
	// The register has declaration and write evidence in either module.
	const rtl = `module capture; endmodule
module stage; capture CE(); endmodule
module as_child;
  reg word_q;
  initial word_q = 1;
  stage word_q_reg();
endmodule
module as_pin;
  reg word_q;
  initial word_q = 0;
endmodule
`
	f := file{"word.v", rtl}
	for _, tc := range []struct {
		top, pin string
		n        int
	}{
		{"as_child", "", 0}, {"as_pin", "CE", 2},
	} {
		g := scanRequest(t, request{Action: "locate", Symbol: "word_q_reg/CE", Top: tc.top}, f)
		if p := g.Location; p.Pin != tc.pin || len(g.Flow) != tc.n || p.Ambiguous || p.Inferred ||
			(tc.n == 0 && (p.Matched != "word_q_reg/CE" || len(p.Signals) != 0)) ||
			(tc.n != 0 && (g.Flow[0].Scope != tc.top || !slices.Equal(p.Signals, []string{"word_q"}))) {
			t.Fatalf("provisional sites escaped: %+v %+v", p, g.Flow)
		}
	}
}

func TestLocatePinNamesStayScoped(t *testing.T) {
	const rtl = `module stage; endmodule
module shell; stage x(); endmodule
module elsewhere; other y(); endmodule
module other; stage CE(); endmodule
`
	// The unrelated y/CE suffix must not displace the longer known
	// shell/x prefix when the intermediate name is missing.
	g := scanRequest(t, request{Action: "locate", Symbol: "shell/x/y/CE"}, file{"partial.v", rtl})
	if p := g.Location; p.Pin != "CE" || p.Matched != "shell/x" || p.Tail != "y" || p.Ambiguous {
		t.Fatalf("disconnected chain replaced resolved parent: %+v", p)
	}
}

func TestLocateRecoveredChainFromParser(t *testing.T) {
	// The attribute macro currently exercises token recovery in lane.
	// Compare with the scanner itself so this test remains useful if the
	// grammar learns to parse the entire construct directly.
	f := file{"top.sv", "`define STYLE (* keep = \"true\" *)\n" +
		"module capture; reg q; initial q = 1; endmodule\n" +
		"module bank; capture CE(); endmodule\n" +
		"module uncertain;\n if (1) begin : lane\n" +
		"  `STYLE logic [3:0] x;\n  capture CE();\n  bank child();\n end\nendmodule\n" +
		"module board; uncertain box(); endmodule\n"}
	scan := scanRequest(t, request{Action: "instances"}, f)
	lane := map[string]instanceSite{}
	for _, s := range scan.Instances {
		if s.Owner == "uncertain" && s.Scope == "lane" {
			lane[s.Name] = s
		}
	}
	if lane["child"].Type != "bank" || lane["CE"].Type != "capture" {
		t.Fatalf("missing lane: %+v", scan.Instances)
	}
	for _, suffix := range []string{"", "/q_reg/D"} {
		const base = "box/lane/child/CE"
		g := scanRequest(t, request{Action: "locate", Top: "board", Symbol: base + suffix}, f)
		if p := g.Location; p.Matched != base || p.Ambiguous || len(g.Instances) != 3 ||
			g.Instances[1].instanceFact != lane["child"].instanceFact || g.Instances[2].Name != "CE" ||
			(suffix == "" && (p.Pin != "" || len(g.Flow) != 0)) ||
			(suffix != "" && (p.Pin != "D" || len(g.Flow) != 2 || !slices.Equal(p.Signals, []string{"q"}))) {
			t.Fatalf("changed evidence: %+v %+v %+v", p, g.Instances, g.Flow)
		}
	}
	g := scanRequest(t, request{Action: "locate", Top: "board", Symbol: "box/lane/CE"}, f)
	weak := lane["CE"].Recovered
	if p := g.Location; p.Ambiguous != weak || (p.Pin == "CE") != weak || (p.Matched == p.Path) == weak {
		t.Fatalf("terminal recovery: %+v %+v", p, g.Instances)
	}
}

func TestLocateProvisionalClipping(t *testing.T) {
	f := file{"word.v", "module capture; endmodule\nmodule stage; capture CE(); endmodule\n" +
		"module parent; stage word_q_reg(); endmodule\nmodule pins; reg word_q;\n" +
		strings.Repeat("initial word_q = 1;\n", maxFlowSites+1) + "endmodule\n"}
	for _, top := range []string{"parent", "pins"} {
		g := scanRequest(t, request{Action: "locate", Top: top, Symbol: "word_q_reg/CE"}, f)
		pin := top == "pins"
		if g.Clipped != pin || (len(g.Flow) > 0) != pin || (g.Location.Pin == "CE") != pin {
			t.Errorf("top=%s: clipped=%t flow=%d location=%+v", top, g.Clipped, len(g.Flow), g.Location)
		}
	}
}

func TestLocateExplicitOwnerAndInstance(t *testing.T) {
	const src = "module cell_type; endmodule\nmodule shell; cell_type u(); endmodule\nmodule u; cell_type CE(); endmodule\n"
	f := file{"top.v", src}
	for _, tc := range []struct {
		top, pin  string
		ambiguous bool
	}{
		{"u", "", false}, {"shell", "CE", false}, {"", "", true},
	} {
		g := scanRequest(t, request{Action: "locate", Top: tc.top, Symbol: "u/CE"}, f)
		if p := g.Location; p.Ambiguous != tc.ambiguous || p.Pin != tc.pin {
			t.Errorf("top=%q: %+v", tc.top, p)
		}
	}
}
