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

func TestVivadoSynthesizedLogic(t *testing.T) {
	const parent = "u_tile/lane[1]/u_core"
	for _, cell := range []string{
		"busy_q_reg[0]_i_1", "busy_q[3][1]_i_24", "busy_q_reg[0]_rep_i_1",
		"busy_q_reg[2]_rep__4_i_6", "busy_q_reg[0]_i_1__0",
		"busy_q[valid]_INST_0_i_1", "busy_q[word][4]_INST_2",
		"addr_next_w3[-1111111106]", "addr_next_w3[-1111111106]_i_3",
	} {
		for _, suffix := range []string{"", "/I0", "/O"} {
			path := parent + "/" + cell + suffix
			result := scanRequest(t, request{Action: "locate", Symbol: path, Top: "board"}, file{"design.sv", hierarchySource})
			location := result.Location
			if location.Path != path || location.Pin != strings.TrimPrefix(suffix, "/") ||
				location.Matched != parent || location.Tail != cell || !location.Indexed || !location.Opaque ||
				len(location.Signals) != 0 || len(result.Flow) != 0 || location.Inferred {
				t.Fatalf("%s: %+v %+v", path, location, result.Flow)
			}
		}
	}
	for _, invalid := range []string{
		"word[2]_i_", "word[2]_i_1tail", "word[2]_i_1/child", "word[2]_INST_x",
		"word[2]_rep__x_i_1", "word[0:1]_i_1", "word[bad name]_i_1", "word[]_i_1",
		"word[-1]/u", "busy_q_reg[-1]", "word[-0]", "word[-0]_i_3", "word[2]_i_1[3]",
		strings.Repeat("a", 257) + "[1]_i_1",
	} {
		if _, err := parseEndpoint(parent+"/"+invalid+"/I0", "board"); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestVivadoCellPinPairs(t *testing.T) {
	for _, pair := range []string{
		"RAMC/WADR7", "RAMA/RADR5", "bank_q_reg_0_63_0_6/ADDRH[5]", "RAM64M/DOA",
		"data_reg_uram_2/BWE_B[8]", "URAM288/CAS_OUT_DBITERR_B", "URAM288_BASE/DIN_A[71]",
		"DSP_A_B_DATA_INST/B2_DATA[17]", "DSP_OUTPUT_INST/ALU_OUT[47]", "DSP_C_DATA_INST/C[47]",
		"DSP_ALU_INST/OPMODE[8]", "DSP_M_DATA_INST/V_DATA[44]", "DSP_MULTIPLIER_INST/A2A1[26]",
		"DSP_PREADD_INST/ADDSUB", "DSP_PREADD_DATA_INST/INMODE[4]", "DSP48E2/ACIN[29]",
		"xiphy_control/RIU_ADDR[5]", "xiphy_rxtx_bitslice/D[7]", "GTYE4_CHANNEL_PRIM_INST/DRPDI[15]",
		"GTYE4_COMMON_PRIM_INST/QPLL1LOCK", "pcie_4_0_e4_inst/PIPERX15EQLPNEWTXCOEFFORPRESET[17]",
		"pcie_4_0_e4_inst/PIPETX00EQCOEFF[17]", "pcie_4_0_e4_inst/SAXISCCTDATA[255]",
		"u_mmcme_adv_inst/CLKOUT5", "u_sys_clk_mmcm/LOCKED", "PLLE4_BASE_INST_OTHER/LOCKED",
		"bscan_inst/INTERNAL_TDI", "bscan_inst/TDO",
	} {
		path := "gen[0].unit/" + pair
		cell, pin, _ := strings.Cut(pair, "/")
		result := scanRequest(t, request{Action: "locate", Symbol: path}, file{"empty.sv", "module empty;\nendmodule\n"})
		location := result.Location
		if location.Path != path || location.Tail != "gen[0]/unit/"+cell || location.Pin != pin {
			t.Errorf("%s: %+v", path, location)
		}
	}
	for _, unrelated := range []string{
		"unrelated/ALU_OUT[0]", "not_DSP_OUTPUT_INST/ALU_OUT[0]", "DSP_C_DATA_INST/ALU_OUT[0]",
		"DSP_OUTPUT_INST/ALU_OUT[48]", "DSP_M_DATA_INST/U_DATA[0][1]", "DSP_ALU_INST/CEM[0]",
		"DSP_ALU_INST/OPMODE[9]", "data_reg_uram_2/CAS_IN_DBITERR_A[0]", "RAMD32/WADR7",
		"RAMA_D1/WADR5", "RAM64M/ADDRH[2]", "RAM64M8/ADDRA[6]", "bank/ADDRH[0]",
		"data_reg_1_2_3_4/ADDRA[3]", "vendor_DSP_ABC_INST/ALU_OUT[4]",
		"pcie_4_0_e4_inst/PIPERX16DATA[0]", "pcie_4_0_e4_inst/PIPERX00DATA[32]",
		"pcie_4_0_e4_inst/PIPETX00DATA[0][0]", "xiphy_control/RIU_ADDR[6]", "foo/LOCKED",
		"product_reg[0]/A[13]", "gen[1]/B[17]", "tile/P[0]", "tile/FIFO_RD_EN",
		"RAMB18E2/WEBWE[7]", "FDRE/CLR", "LUT4/I5", "unknown_mmcm/CE",
	} {
		parsed, err := parseEndpoint(unrelated, "")
		if err != nil || parsed.signalIndex != len(parsed.raw)-1 {
			t.Errorf("misread %q: %+v %v", unrelated, parsed, err)
		}
	}
}

func TestVivadoConnectedChildWins(t *testing.T) {
	const source = `module lane;
endmodule
module stage;
  lane ALU_OUT[47:0]();
endmodule
module board;
  stage DSP_OUTPUT_INST();
endmodule
`
	path := "DSP_OUTPUT_INST/ALU_OUT[3]"
	for _, primitive := range []string{"", "DSP_OUTPUT", "DSP_C_DATA"} {
		result := scanRequest(t, request{Action: "locate", Symbol: path, Top: "board", Primitive: primitive}, file{"design.sv", source})
		if !result.Location.Indexed || result.Location.Ambiguous != (primitive != "") {
			t.Errorf("inconsistent instance metadata: %+v", result.Location)
		}
		if result.Location.Pin != "" || result.Location.Matched != path || len(result.Instances) != 2 || len(result.Flow) != 0 {
			t.Fatalf("%+v %+v", result.Location, result.Instances)
		}
	}
}

func TestVivadoWrongPinDoesNotMatchUnrelatedSignal(t *testing.T) {
	const source = `module stage;
  reg CLR, P, busy_q, A;
  initial begin
    busy_q = 0;
    CLR = 1;
    P = 0;
  end
endmodule
module top;
  stage unit();
endmodule
`
	for _, test := range []struct{ primitive, path string }{
		{"FDRE", "unit/busy_q_reg[0]/CLR"}, {"DSP48E2", "unit/busy_q_reg[0]/P[48]"},
		{"DSP48E2", "unit/mac_inst/P[48]"},
		{"", "unit/FDRE/CLR"}, {"", "unit/DSP48E2/P[48]"}, {"", "unit/busy_q_reg[0]/A[13]"},
	} {
		result := scanRequest(t, request{Action: "locate", Top: "top", Primitive: test.primitive, Symbol: test.path}, file{"stage.sv", source})
		location := result.Location
		if location.Matched != "unit" || location.Pin != "" || len(location.Signals) != 0 || len(result.Flow) != 0 {
			t.Errorf("%+v: %+v %+v", test, location, result.Flow)
		}
	}
}

func TestVivadoFactsRequireText(t *testing.T) {
	packet := map[string]any{"Action": "locate", "Top": "board", "Path": "design.sv",
		"Symbol": "u_tile/lane[1]/u_core/busy_q_reg[0]/CE", "WantFacts": true, "Text": hierarchySource}
	runPacket := func() (graph, error) {
		var input, output bytes.Buffer
		var result graph
		if err := json.NewEncoder(&input).Encode(packet); err != nil {
			t.Fatal(err)
		}
		if err := run(&input, &output); err != nil {
			return graph{}, err
		}
		if err := json.Unmarshal(output.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result, nil
	}
	first, err := runPacket()
	if err != nil || len(first.Cache[0]) == 0 || len(first.Flow) != 2 {
		t.Fatal(err, first.Flow)
	}
	packet["Facts"] = first.Cache[0]
	delete(packet, "Text")
	if _, err := runPacket(); err == nil || !strings.Contains(err.Error(), "source text") {
		t.Fatalf("silent loss of declaration and write: %v", err)
	}
	packet["Text"] = hierarchySource
	if restored, err := runPacket(); err != nil || len(restored.Flow) != 2 || restored.Location.Pin != "CE" {
		t.Fatal(err, restored.Flow)
	}
	packet["Text"] = " " + hierarchySource
	if _, err := runPacket(); err == nil || !strings.Contains(err.Error(), "cached HDL facts") {
		t.Fatalf("mixed source and cached facts: %v", err)
	}
	packet["Text"] = hierarchySource
	packet["Defines"] = map[string]bool{"FLAG": true}
	if _, err := runPacket(); err == nil || !strings.Contains(err.Error(), "cached HDL facts") {
		t.Fatalf("mixed flags and cached facts: %v", err)
	}
	delete(packet, "Defines")
	if restored, err := runPacket(); err != nil || len(restored.Flow) != 2 {
		t.Fatal(err, restored.Flow)
	}
}

func TestVivadoScalarReplicas(t *testing.T) {
	const prefix = "u_tile/lane[1]/u_core/"
	for _, cell := range []string{"busy_q_reg_rep", "busy_q_reg_rep__0", "busy_q_reg_replica", "busy_q_reg_replica_4"} {
		for _, suffix := range []string{"", "/C", "/CE", "/D"} {
			path := prefix + cell + suffix
			result := scanRequest(t, request{Action: "locate", Top: "board", Symbol: path}, file{"design.sv", hierarchySource})
			location := result.Location
			if location.Path != path || location.Pin != strings.TrimPrefix(suffix, "/") || location.Tail != cell ||
				!location.Indexed || location.Inferred || location.Ambiguous || location.Opaque ||
				len(location.Signals) != 1 || location.Signals[0] != "busy_q" || len(result.Flow) != 2 {
				t.Errorf("%s: %+v %+v", path, location, result.Flow)
			}
		}
	}
	for _, cell := range []string{
		"busy_q_rep", "busy_q_reg_rep__X", "busy_q_reg_rep_", "busy_q_reg_rep_4",
		"busy_q_reg_replica__0", "busy_q_reg_replica_3_i_1", "busy_q_reg_rep__7extra",
	} {
		result := scanRequest(t, request{Action: "locate", Top: "board", Symbol: prefix + cell + "/Q"}, file{"design.sv", hierarchySource})
		if result.Location.Tail != cell || len(result.Flow) != 0 || len(result.Location.Signals) != 0 {
			t.Errorf("invented register for %s: %+v", cell, result.Location)
		}
	}
	source := strings.Replace(hierarchySource, "logic [7:0] busy_q;", "logic [7:0] busy_q; logic busy_q_reg_rep;", 1)
	result := scanRequest(t, request{Action: "locate", Top: "board", Symbol: prefix + "busy_q_reg_rep/D"}, file{"design.sv", source})
	if !result.Location.Ambiguous || strings.Join(result.Location.Signals, ",") != "busy_q_reg_rep,busy_q" {
		t.Errorf("lost literal or hid collision: %+v", result.Location)
	}
}

func TestVivadoGenerateLabelEndingInReg(t *testing.T) {
	source := file{"design.sv", hierarchySource}
	for _, suffix := range []string{"", "/CE"} {
		path := "u_tile/lane[1]/u_core/g_output_reg/busy_q_reg[1]" + suffix
		result := scanRequest(t, request{Action: "locate", Top: "board", Symbol: path}, source)
		if len(result.Flow) != 2 || result.Location.Signals[0] != "busy_q" {
			t.Errorf("lost generated register %s: %+v", path, result.Location)
		}
	}
}

func TestVivadoPrimitiveShapedGenerate(t *testing.T) {
	const source = `module stage(input logic clk, d);
  if (1) begin : g_mmcm
    logic busy_q;
    always_ff @(posedge clk) busy_q <= d;
  end
endmodule
module top(input logic clk, d);
  stage u(.clk(clk), .d(d));
endmodule
`
	for _, label := range []string{"g_mmcm", "g_mmcme_adv_inst", "RAMA", "DSP_OUTPUT_INST"} {
		design := file{"generate.sv", strings.Replace(source, "g_mmcm", label, 1)}
		for _, cell := range []string{"busy_q_reg", "busy_q_reg[0]_rep", "busy_q_reg_replica_3"} {
			for _, pin := range []string{"", "/D"} {
				path := "u/" + label + "/" + cell + pin
				result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: path}, design)
				location := result.Location
				if location.Pin != strings.TrimPrefix(pin, "/") || location.Matched != "u" ||
					location.Tail != label+"/"+cell || len(result.Flow) != 2 || strings.Join(location.Signals, ",") != "busy_q" {
					t.Errorf("%s: %+v", path, location)
				}
			}
		}
	}
}

func TestVivadoDisconnectedPinName(t *testing.T) {
	for _, top := range []string{"", "shell"} {
		for _, pair := range []struct{ cell, primitive, pin string }{
			{"busy_q_reg", "FDCE", ""}, {"busy_q_reg", "FDRE", "R"}, {"FDCE", "", ""}, {"FDRE", "", "R"},
		} {
			path := "DP/" + pair.cell + "/R"
			result := scanRequest(t, request{Action: "locate", Top: top, Primitive: pair.primitive, Symbol: path}, file{"pins.sv", pinCollisionRTL})
			location := result.Location
			tail := pair.cell
			if pair.pin == "" {
				tail += "/R"
			}
			if location.Pin != pair.pin || location.Matched != "DP" || location.Tail != tail ||
				len(result.Instances) != 1 || result.Instances[0].Name != "DP" || len(result.Flow) != 0 {
				t.Errorf("%s/%s: %+v %+v", top, pair.primitive, location, result.Instances)
			}
		}
	}
}

func TestVivadoGeneratedPinChild(t *testing.T) {
	const source = `module leaf; endmodule
module stage; if (1) begin : RAMA leaf WADR7(); end endmodule
module top; stage u(); endmodule
module other; leaf RAMA(); endmodule
`
	for _, prefix := range []string{"", "x/", "x/y/"} {
		path := "u/RAMA/WADR7"
		result := scanRequest(t, request{Action: "locate", Symbol: prefix + path}, file{"top.sv", source})
		location := result.Location
		if location.Matched != path || location.Prefix != strings.TrimSuffix(prefix, "/") || location.Pin != "" ||
			location.Ambiguous || len(result.Instances) != 2 || result.Instances[1].Owner != "stage" {
			t.Errorf("lost generated child: %+v %+v", location, result.Instances)
		}
	}
}

func TestVivadoBareGeneratedSignal(t *testing.T) {
	const source = `module stage;
  reg unrelated;
  initial unrelated = 1;
  if (1) begin : g_reg
    reg q;
    initial q = 0;
  end
endmodule
module top; stage u(); endmodule
`
	for _, label := range []string{"g_reg", "RAMA", "DSP_OUTPUT_INST"} {
		design := file{"top.sv", strings.Replace(source, "g_reg", label, 1)}
		for _, suffix := range []string{"", "/D"} {
			query := "u/" + label + "/q" + suffix
			result := scanRequest(t, request{Action: "locate", Symbol: query, Top: "top"}, design)
			if len(result.Flow) != 2 || strings.Join(result.Location.Signals, ",") != "q" {
				t.Errorf("%s: lost generated signal %+v", query, result.Location)
			}
		}
		for _, tail := range []string{label + "/unrelated", "missing_reg/q"} {
			result := scanRequest(t, request{Action: "locate", Symbol: "u/" + tail, Top: "top"}, design)
			if len(result.Flow) != 0 {
				t.Errorf("%s: invented owner %+v", tail, result.Flow)
			}
		}
	}
}

func TestVivadoGeneratedNeighbors(t *testing.T) {
	const source = `module stage;
  if (1) begin : g_reg reg q; initial q = 0; end if (1) begin : h_reg reg q; initial q = 1; end
  if (1) begin : k_reg
    reg q;
    initial q = 0;
  end
endmodule
module top; stage u(); endmodule
`
	for _, label := range []string{"g_reg", "h_reg", "k_reg"} {
		for _, suffix := range []string{"", "/D"} {
			query := "u/" + label + "/q" + suffix
			result := scanRequest(t, request{Action: "locate", Symbol: query, Top: "top"}, file{"top.sv", source})
			if len(result.Flow) != 2 || result.Flow[0].Kind != "declaration" || result.Flow[1].Kind != "write" ||
				(label == "k_reg") != (result.Flow[0].Line == 4 && result.Flow[1].Line == 5) {
				t.Errorf("%s: mixed neighboring blocks: %+v", query, result.Flow)
			}
		}
	}
}

func TestVivadoTypedAndReplicaScopes(t *testing.T) {
	const source = `module stage;
  if (1) begin : g_reg reg r; initial r = 0; end if (1) begin : h_reg reg q; initial q = 1; end
endmodule
module top; stage u(); endmodule
`
	for _, prefix := range []string{"", "top/"} {
		for _, labels := range [][2]string{{"g_reg", "h_reg"}, {"RAMA", "RAMB"}, {"low", "high"}} {
			body := strings.NewReplacer("g_reg", labels[0], "h_reg", labels[1]).Replace(source)
			for _, cell := range []string{"q", "q_reg", "q_reg[0]", "q_reg_replica_2", "q_reg[0]_rep"} {
				for _, form := range [][2]string{{}, {"/D", ""}, {"/D", "FDRE"}} {
					for sibling, label := range labels {
						query := prefix + "u/" + label + "/" + cell + form[0]
						req := request{Action: "locate", Symbol: query, Top: "top", Primitive: form[1]}
						result := scanRequest(t, req, file{"top.sv", body})
						if len(result.Flow) != sibling*2 || len(result.Location.Signals) != sibling || result.Location.Pin != strings.TrimPrefix(form[0], "/") {
							t.Fatalf("%s %q: wrong generate ownership %+v", query, form[1], result.Flow)
						}
					}
				}
			}
		}
	}
}

func TestVivadoNestedScopes(t *testing.T) {
	const source = `module stage;
  if (1) begin : outer
    if (1) begin : g_reg
      reg q;
      initial q = 0;
    end
    if (1) begin : h_reg
      reg q;
      initial q = 1;
    end
  end
endmodule
module top; stage u(); endmodule
`
	for _, owner := range [][2]string{{"top", "u/"}, {"stage", ""}, {"stage", "stage/"}, {"", "stage/"}} {
		for _, form := range []string{"q", "q_reg[0]_rep/D"} {
			query := owner[1] + "outer[0]/h_reg/" + form
			result := scanRequest(t, request{Action: "locate", Symbol: query, Top: owner[0]}, file{"top.sv", source})
			if len(result.Flow) != 2 || result.Flow[0].Line != 8 || result.Flow[1].Line != 9 {
				t.Errorf("%s: crossed nested generate blocks: %+v", query, result.Flow)
			}
		}
	}
}

func TestVivadoGenerateVisibility(t *testing.T) {
	const source = `module stage;
  reg shared_q;
  if (1) begin : outer
    reg head;
    if (1) begin : low
      initial head = 0;
      initial shared_q = 0;
    end else begin : high
      initial head = 1;
      initial shared_q = 1;
      reg foreign_q;
      initial foreign_q = 0;
    end
  end
endmodule
module top; stage u(); endmodule`
	for _, tc := range []struct {
		path string
		want []int
	}{
		{"outer/low/head_reg", []int{4, 6}},
		{"outer/low/shared_q_reg", []int{2, 7}},
		{"outer/high/shared_q_reg", []int{2, 10}},
		{"outer/low/foreign_q_reg", nil},
		{"missing_reg/foreign_q_reg", nil},
		{"outer/head_reg", []int{4, 6, 9}},
	} {
		for _, form := range [][2]string{{}, {"/D", ""}, {"/D", "FDRE"}} {
			query := "u/" + tc.path + form[0]
			result := scanRequest(t, request{Action: "locate", Symbol: query, Top: "top", Primitive: form[1]}, file{"top.sv", source})
			if len(result.Flow) != len(tc.want) {
				t.Fatalf("%s: incorrect scope: %+v", query, result.Flow)
			}
			for index, site := range result.Flow {
				if site.Line != tc.want[index] {
					t.Errorf("%s: sibling leaked: %+v", query, site)
				}
			}
		}
	}
}

func TestVivadoRecoveredScope(t *testing.T) {
	const branch = "module stage(input logic clk);\n" +
		"for (genvar group = 0; group < 7; group++) begin : selected\n" +
		"  `LOCAL_ATTR logic q;\n" +
		"  always_ff @(posedge clk) q <= 1'b0;\n" +
		"end\n" +
		"if (1) begin : other\n" +
		"  reg q; initial q = 1;\n" +
		"end\nendmodule\nmodule top; stage u(); endmodule\n"
	result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: "u/selected[4]/q_reg_rep/D"}, file{"top.sv", branch})
	if !result.Location.ScopeRecovered || len(result.Flow) != 2 || result.Flow[0].Line != 3 || result.Flow[1].Line != 4 {
		t.Errorf("truncated block or unrelated writer: %+v", result.Flow)
	}
}

func TestVivadoShadowedScope(t *testing.T) {
	const source = `module stage;
  reg addr;
  if (1) begin : outer
    if (1) begin : inner
      reg addr;
      initial addr = 1;
    end
  end
  initial addr = 0;
endmodule
module top; stage u(); endmodule`
	for _, form := range [][2]string{{}, {"/D", ""}, {"/D", "FDRE"}} {
		for _, name := range []string{"addr", "addr_reg", "addr_reg[1]_rep"} {
			for _, group := range []string{"outer", "outer/inner"} {
				query := "u/" + group + "/" + name + form[0]
				req := request{Action: "locate", Top: "top", Symbol: query, Primitive: form[1]}
				result := scanRequest(t, req, file{"top.sv", source})
				if group == "outer" && len(result.Flow) != 0 ||
					group != "outer" && (len(result.Flow) != 2 || result.Flow[0].Line != 5 || result.Flow[1].Line != 6) {
					t.Errorf("%s: wrong lexical owner %+v", query, result.Flow)
				}
			}
		}
	}
}

func TestVivadoMacroShadow(t *testing.T) {
	const source = "`define LOCAL_ATTR (* keep = \"true\" *)\n" +
		"module stage;\n reg addr;\n" +
		" if (1) begin : outer\n  if (1) begin : inner\n" +
		"   `LOCAL_ATTR logic addr;\n   initial addr = 1;\n  end\n end\n" +
		" initial addr = 0;\nendmodule\nmodule top; stage u(); endmodule"
	for _, form := range [][2]string{{}, {"/D", ""}, {"/D", "FDRE"}} {
		for _, label := range []string{"outer/inner/", "outer/", ""} {
			query := "u/" + label + "addr_reg" + form[0]
			req := request{Action: "locate", Top: "top", Symbol: query, Primitive: form[1]}
			result := scanRequest(t, req, file{"top.sv", source})
			switch label {
			case "":
				if !result.Location.Ambiguous || len(result.Flow) != 4 {
					t.Errorf("missing collision: %+v", result.Flow)
				}
			case "outer/":
				if len(result.Flow) > 0 {
					t.Errorf("incorrect shadow fallback: %+v", result.Flow)
				}
			default:
				if !result.Location.SitesRecovered || len(result.Flow) != 2 || result.Flow[0].Line != 6 || result.Flow[1].Line != 7 {
					t.Errorf("macro declaration: %+v", result.Flow)
				}
			}
		}
	}
}

func TestVivadoImplicitBlockOwners(t *testing.T) {
	const source = `module stage;
  if (1) begin reg addr; initial addr = 1; end
  if (1) begin reg addr; initial addr = 0; end
endmodule
module top; stage u(); endmodule`
	for _, label := range []string{"genblk1", "genblk2"} {
		result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: "u/" + label + "/addr_reg/D"}, file{"top.sv", source})
		if !result.Location.Ambiguous || len(result.Flow) != 4 {
			t.Errorf("incorrect implicit resolution: %+v", result.Flow)
		}
	}
}

func TestVivadoConcatenation(t *testing.T) {
	const source = `module stage(input clk, input [3:0] bus);
  reg hi, lo, tag, index;
  reg [7:0] data;
  always @(posedge clk) begin
    if (index) {tag, hi,
      {data[index], lo}} <= bus;
    if ({index, tag} <= bus) hi <= index;
    lo = {index, tag};
  end
endmodule
module top; stage u(); endmodule`
	for _, tc := range []struct {
		name string
		want []int
	}{{"tag", []int{5}}, {"hi", []int{5, 7}}, {"lo", []int{5, 8}}, {"data", []int{5}}, {"index", nil}, {"bus", nil}} {
		path := "u/" + tc.name + "_reg/D"
		result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: path}, file{"top.sv", source})
		var writes []int
		for _, site := range result.Flow {
			if site.Kind == "write" {
				writes = append(writes, site.Line)
			}
		}
		if !slices.Equal(writes, tc.want) {
			t.Errorf("%s: writes %v, want %v", path, writes, tc.want)
		}
	}
}

func TestVivadoContinuedComparison(t *testing.T) {
	for _, op := range []string{"&&", "||", "?", "&", "^"} {
		source := "module stage;\n logic hi, lo;\n assign ready = enable " + op + "\n  {hi, lo} <= lim"
		if op == "?" {
			source += " : idle"
		}
		source += ";\nendmodule\nmodule top; stage u(); endmodule"
		for _, cell := range []string{"hi_reg", "lo_reg", "FSM_sequential_hi_reg[0]"} {
			for _, typ := range []string{"", "FDRE"} {
				query := "u/" + cell + "/D"
				result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: query, Primitive: typ}, file{"top.sv", source})
				for _, site := range result.Flow {
					if site.Kind != "declaration" || result.Location.Inferred {
						t.Errorf("%s %s: comparison became write %+v", query, op, result.Flow)
					}
				}
			}
		}
	}
}

func TestVivadoPackedMember(t *testing.T) {
	const source = `module stage(input logic clk);
  logic [31:0] size, stride;
  typedef struct packed {
    logic [31:0] size, stride;
  } packet_t;
  packet_t packet;
  always_ff @(posedge clk) begin
    packet.size <= size;
    packet.stride <= stride;
    packet <= incoming;
  end
endmodule
module top; stage u(); endmodule`
	for _, tc := range []struct {
		cell string
		want []int
	}{{"packet_reg[size][3]", []int{6, 8, 10}}, {"packet_reg[stride][1]", []int{6, 9, 10}},
		{"packet_reg[missing]", []int{6, 10}}, {"size_reg", []int{2}}, {"stride_reg", []int{2}}} {
		result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: "u/" + tc.cell + "/D"}, file{"top.sv", source})
		var lines []int
		for _, site := range result.Flow {
			lines = append(lines, site.Line)
		}
		if !slices.Equal(lines, tc.want) || result.Location.Ambiguous {
			t.Errorf("%s: got %+v, want %v", tc.cell, result.Flow, tc.want)
		}
	}
}

func TestVivadoNestedMemberWrites(t *testing.T) {
	const source = `module stage(input logic clk);
  typedef struct packed { logic [1:0] bank; logic signbit; } operand_t;
  typedef struct packed { operand_t a_operand, b_operand; } command_t;
  command_t load_cmd_q [2];
  logic tag;
  always_ff @(posedge clk) begin
    load_cmd_q[slot] <= incoming;
    load_cmd_q[slot].b_operand <= packet;
    load_cmd_q[slot].a_operand.bank <= first;
    load_cmd_q[slot].b_operand.bank[bit_no] <= second;
    load_cmd_q[slot].b_operand.signbit <= signbit;
    {tag, load_cmd_q[select[1]].b_operand.bank} <= merged;
    {load_cmd_q[slot].a_operand, tag} <= more;
    tag <= load_cmd_q[slot].b_operand.bank[0];
    if (load_cmd_q[slot].b_operand.bank <= limit) tag <= 1;
  end
endmodule
module top; stage u(); endmodule`
	for _, example := range []struct {
		cell string
		want []int
	}{
		{"load_cmd_q_reg[0][b_operand][bank][1]", []int{4, 7, 8, 10, 12}},
		{"load_cmd_q_reg[b_operand][signbit]_replica_1", []int{4, 7, 8, 11}},
		{"load_cmd_q_reg[a_operand][bank]", []int{4, 7, 9, 13}},
		{"load_cmd_q_reg[b_operand][unknown]", []int{4, 7, 8}},
		{"load_cmd_q_reg[bank]", []int{4, 7}},
		{"load_cmd_q_reg[0]", []int{4, 7}},
		{"bank_reg", nil},
	} {
		result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: "u/" + example.cell + "/D"}, file{"top.sv", source})
		var lines []int
		for _, site := range result.Flow {
			lines = append(lines, site.Line)
		}
		if !slices.Equal(lines, example.want) || result.Location.Ambiguous {
			t.Errorf("%s: got %v, want %v", example.cell, lines, example.want)
		}
	}
}

func TestVivadoSplitPortsAndPackedWrites(t *testing.T) {
	const source = `module stage #(parameter W=8)
  (input logic clk,
   input logic [W-1:0] src,
   input logic index);
  typedef struct packed {
    logic flag;
    logic [W-1:0] second;
  } data_t;
  data_t packet;
  reg tag, hi, lo;
  always_ff @(posedge clk) begin
    packet.second[3] <= src[index];
    {packet.flag, tag} <= src;
    {hi, lo}
      <= src[3:2];
  end
endmodule
module top; stage u(); endmodule`
	for _, tc := range []struct {
		cell string
		want []int
	}{{"clk_reg", []int{2}}, {"src_reg", []int{3}}, {"index_reg", []int{4}},
		{"flag_reg", nil}, {"second_reg", nil}, {"packet_reg[second][3]", []int{9, 12}},
		{"packet_reg[flag]", []int{9, 13}}, {"tag_reg", []int{10, 13}},
		{"hi_reg", []int{10, 14}}, {"lo_reg", []int{10, 14}}} {
		result := scanRequest(t, request{Action: "locate", Top: "top", Symbol: "u/" + tc.cell + "/D"}, file{"top.sv", source})
		var lines []int
		for _, site := range result.Flow {
			lines = append(lines, site.Line)
		}
		if !slices.Equal(lines, tc.want) || result.Location.Ambiguous {
			t.Errorf("%s: got %+v, want %v", tc.cell, result.Flow, tc.want)
		}
	}
}

func TestVivadoEndpointLimit(t *testing.T) {
	path := strings.Repeat(strings.Repeat("x", 63)+"/", 63) + strings.Repeat("x", 64)
	if _, err := parseEndpoint(path, "top"); err != nil {
		t.Fatal(err)
	}
	for top, message := range map[string]string{"top": "endpoint exceeds 4096 bytes", "bad top": "invalid top module"} {
		if _, err := parseEndpoint(path+"x", top); err == nil || err.Error() != message {
			t.Errorf("%q: %v", top, err)
		}
	}
}

func TestVivadoWrongPinWithDecoratedCell(t *testing.T) {
	for _, cell := range []string{"word_q_reg[3]_rep", "word_q_reg[field][5]", "word_q_reg[7]_i_1"} {
		path := "DP/" + cell + "/R"
		result := scanRequest(t, request{Action: "locate", Primitive: "FDCE", Symbol: path}, file{"pins.sv", pinCollisionRTL})
		location := result.Location
		if location.Path != path || location.Pin != "" || location.Tail != cell+"/R" ||
			location.Matched != "DP" || len(result.Instances) != 1 || len(result.Flow) != 0 {
			t.Errorf("%s: %+v", path, location)
		}
	}
}

func TestVivadoPrimitiveHint(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	source := file{"design.sv", hierarchySource}
	if err := os.WriteFile(filepath.Join(root, source.Path), []byte(source.Text), 0600); err != nil {
		t.Fatal(err)
	}
	const parent = "u_tile/lane[1]/u_core/busy_q_reg[0]"
	for _, test := range []struct{ primitive, port, pin string }{
		{"", "A[13]", ""}, {"DSP48E2", "A[13]", "A[13]"}, {"FDRE", "A[13]", ""},
		{"DSP48E2", "P[47]", "P[47]"}, {"DSP48E2", "P[48]", ""}, {"DSP48E2", "CEM[0]", ""},
		{"DSP48E2", "P[18446744073709551616]", ""}, {"RAM64M", "ADDRH[0]", ""},
		{"RAMB36E2", "WEBWE[7]", "WEBWE[7]"}, {"RAMB18E2", "WEBWE[7]", ""},
		{"FDRE", "CLR", ""}, {"FDCE", "CLR", "CLR"}, {"", "A[13]", ""},
	} {
		path := parent + "/" + test.port
		stream := scanRequest(t, request{Action: "locate", Top: "board", Primitive: test.primitive, Symbol: path}, source)
		var output bytes.Buffer
		args := []string{"-root", root, "-cache", cache, "-top", "board", "-json", "-primitive", test.primitive, "locate", path}
		if err := cli(args, &output); err != nil {
			t.Fatal(err)
		}
		var cached graph
		if err := json.Unmarshal(output.Bytes(), &cached); err != nil {
			t.Fatal(err)
		}
		for _, result := range []graph{stream, cached} {
			location := result.Location
			if location.Path != path || location.Pin != test.pin ||
				test.pin == "" && len(result.Flow) != 0 ||
				test.pin != "" && (location.Tail != "busy_q_reg[0]" || len(result.Flow) != 2) {
				t.Errorf("%+v: %+v %+v", test, location, result.Flow)
			}
		}
	}
	for _, args := range [][]string{
		{"-primitive", "not_a_primitive", "locate", parent + "/CE"},
		{"-primitive", "FDRE", "instances"},
		{"-primitive", "FDRE", "locate", "CE"},
	} {
		if err := cli(append([]string{"-root", root}, args...), &bytes.Buffer{}); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
