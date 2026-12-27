package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInstanceNames(t *testing.T) {
	const src = `module leaf #(parameter N=1)(input d); endmodule
module top(input [3:0] d);
  generate
    for (genvar i=0; i<2; i++) begin : bank
      if (1) begin: path
        leaf #(.N(i))
          u_path (.d(d[i]));
        leaf u_other (.d(d[0]));
      end : path
    end : bank
  endgenerate
  leaf a(.d(d[0])), b(.d(d[2]));
  leaf p[3:0] (.d(d));
endmodule
`
	g := scanRequest(t, request{Action: "instances"}, file{"top.sv", src})
	var names []string
	for _, s := range g.Instances {
		if s.Owner != "top" || s.OwnerLine != 2 || s.Type != "leaf" || s.Recovered {
			t.Fatalf("%+v", s)
		}
		names = append(names, s.localPath())
	}
	if !slices.Equal(names, []string{"bank.path.u_path", "bank.path.u_other", "a", "b", "p"}) || len(g.Nodes) != 2 || g.SourceSHA256[0] != fmt.Sprintf("%x", sha256.Sum256([]byte(src))) {
		t.Fatalf("%v %+v", names, g.Nodes)
	}
	s := g.Instances[0]
	if s.Line != 6 || s.NameLine != 7 || s.Column != 11 {
		t.Fatalf("locations: %+v", s)
	}
}

func TestInstanceRecovery(t *testing.T) {
	const src = "`define STYLE (* keep = \"true\" *)\nmodule top;\n" +
		"if (1) begin : lane\n`STYLE logic [3:0] x;\nleaf a(), b();\n" +
		"initial begin do tick(); while(!x); end\nend\nendmodule"
	g := scanRequest(t, request{Action: "instances"}, file{"top.sv", src})
	if len(g.Instances) != 2 || g.Instances[0].localPath() != "lane.a" || g.Instances[1].localPath() != "lane.b" {
		t.Fatalf("%+v", g.Instances)
	}
	// Exercise the fallback independently if a newer grammar already
	// accepts the complete syntax above.
	raw := graph{units: []unit{{}}}
	if err := raw.recoverVerilog(0, src, nil); err != nil || len(raw.units[0].Instances) != 2 || !raw.units[0].Instances[1].Recovered {
		t.Fatalf("recovered %v %v", raw.units, err)
	}
}

func TestInstanceMacroFacts(t *testing.T) {
	root := t.TempDir()
	cache := t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for path, s := range map[string]string{
		"top.v":   "`include \"cfg.vh\"\nmodule `TOP;\n `TYPE `INST();\nendmodule\n",
		"cfg.vh":  "`define TOP shell\n`define TYPE fifo\n`define INST u0\n",
		"child.v": "module fifo(); endmodule\n",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var prev string
	for _, m := range [][]string{nil, {"-bounded"}, {"-cache", cache}, {"-cache", cache, "-bounded"}} {
		args := append([]string{"-root", root, "-json"}, m...)
		var b bytes.Buffer
		if err := cli(append(args, "instances", "u0"), &b); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(b.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		if len(g.Instances) != 1 || len(g.Nodes) != 2 {
			t.Fatal(b.String())
		}
		s := g.Instances[0]
		if s.Name != "u0" || s.Type != "fifo" || s.Owner != "shell" || s.TypeMacro.Name != "`TYPE" ||
			s.OwnerMacro.Line != 1 || s.TypeMacro.Line != 2 || s.NameMacro.Line != 3 || s.Column != 8 {
			t.Fatalf("%+v", s)
		}
		if prev != "" && prev != b.String() {
			t.Fatal("cache or bounded lookup differs")
		}
		prev = b.String()
	}
	var b bytes.Buffer
	if err := cli([]string{"-root", root, "instances", "fifo"}, &b); err != nil || !strings.Contains(b.String(), "top.v:3:8 shell.u0 -> fifo") {
		t.Fatalf("%v %s", err, b.String())
	}
}
