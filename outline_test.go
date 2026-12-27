package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopedOutline(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"worker.c":  "void\nrun(void) { }",
		"parse.y":   "%{\nint init(void) {return 0;}\n%}\n%%\nstart : TOKEN { switch (x) { default: cb(); } };\n%%\nint lex(void) {return 1;}",
		"driver.py": "class Driver:\n    def start(self, count): pass",
		"board.sv":  "module top(input wire clk); child u_child(); endmodule",
		"check.ksh": "check() { echo hi; }",
		"a.diff":    "--- a\n+++ b\n@@ -1 +1 @@\n",
		"worker.8":  ".Sh NAME\n",
	}
	for path, body := range files {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("worker.c", filepath.Join(dir, "link.c")); err != nil {
		t.Fatal(err)
	}
	for _, cache := range []string{"", filepath.Join(t.TempDir(), "cache")} {
		for name, wants := range map[string][]string{"worker.c": {"worker.c:2 run"}, "parse.y": {"parse.y:2 init", "parse.y:5 rule start", "parse.y:7 lex"}, "driver.py": {"class Driver", "def start(self, count)"}, "board.sv": {"input wire clk", "instance u_child : child"}, "check.ksh": {"check.ksh:1 check"}, "a.diff": {"+++ b", "@@ -1"}, "worker.8": {".Sh NAME"}, "": {"worker.c:2 run", "parse.y:5 rule start", "check.ksh:1 check"}} {
			args := []string{"-root", dir, "-bounded", "-cache", cache, "outline"}
			if name != "" {
				args = append(args, name)
			}
			var out bytes.Buffer
			if err := cli(args, &out); err != nil {
				t.Fatal(name, err)
			}
			for _, want := range wants {
				if !strings.Contains(out.String(), want) {
					t.Errorf("%s: missing %s in %s", name, want, out.String())
				}
			}
			if strings.Contains(out.String(), "rule default") {
				t.Fatal("action became production")
			}
			if name != "" && name != "worker.c" && strings.Contains(out.String(), "worker.c:") {
				t.Fatal("sibling exposed")
			}
		}
	}
	for _, name := range []string{"../worker.c", "link.c", "/worker.c", "a/b.c", ".git"} {
		if cli([]string{"-root", dir, "outline", name}, &bytes.Buffer{}) == nil {
			t.Fatal(name)
		}
	}
}
