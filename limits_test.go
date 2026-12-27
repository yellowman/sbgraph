package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConditionalSyntaxLimit(t *testing.T) {
	dir := t.TempDir()
	text := "module top;\n`ifdef CHECKS\nwire x = " + strings.Repeat("(", 300) + "1" + strings.Repeat(")", 300) + ";\n`endif\nendmodule\n"
	if err := os.WriteFile(filepath.Join(dir, "design.sv"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"-bounded"}, {"-cache", filepath.Join(t.TempDir(), "cache")}} {
		args := append(flags, "-root", dir)
		var out bytes.Buffer
		err := cli(append(args, "instances"), &out)
		var e *limitError
		if !errors.Is(err, tooLarge) || !errors.As(err, &e) || e.ID != "syntax_depth" || e.Path != "design.sv" || e.Line != 3 || e.Observed != 513 || e.Limit != 512 {
			t.Fatalf("%v: %v", flags, err)
		}
		t.Log(err)
		if err := cli(append(args, "-U", "CHECKS", "instances"), &out); err != nil {
			t.Fatal(err)
		}
	}
}
func TestSourceLimitDiagnostics(t *testing.T) {
	dir := t.TempDir()
	name := "large\nfile.c"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("12345"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_, err = readSource(root, name, 4, 100)
	if err == nil || err.Error() != `graph limit exceeded [source_bytes]: observed 101, limit 100 at "large\nfile.c"` {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, name), maxBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"-bounded"}} {
		err = cli(append(flags, "-root", dir, "outline"), &bytes.Buffer{})
		if !errors.Is(err, tooLarge) || !strings.Contains(err.Error(), "[file_bytes]") {
			t.Fatal(err)
		}
	}
}
func TestStreamFileLimitDiagnostic(t *testing.T) {
	var in, out bytes.Buffer
	for i := 0; i <= maxFiles; i++ {
		fmt.Fprintf(&in, "{\"Path\":\"%d.c\",\"Action\":\"macros\"}\n", i)
	}
	err := run(&in, &out)
	if !errors.Is(err, tooLarge) || !strings.Contains(err.Error(), "[source_files]") || out.Len() != 0 {
		t.Fatal(err)
	}
}

func TestDeepNamedSyntax(t *testing.T) {
	// The Python grammar adds one named parenthesized_expression per pair.
	// The RTL grammar adds several named nodes per parenthesized expression.
	for _, tc := range []struct {
		path, pre, post string
		count           int
	}{
		{"deep.py", "x = ", "\n", 300},
		{"deep.sv", "module top;\nwire x = ", ";\nendmodule\n", 100},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var g graph
			text := tc.pre + strings.Repeat("(", tc.count) + "1" + strings.Repeat(")", tc.count) + tc.post
			if err := g.parse(file{tc.path, text}, request{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
