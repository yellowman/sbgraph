package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"a.py": "def leaf(x): return x+1", "b.py": "from a import leaf\ndef top(): return leaf(1)"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("a.py", filepath.Join(dir, "ignored.py")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ args, want string }{
		{"callers leaf", "b.py:2 top"}, {"callees top", "a.py:1 leaf"}, {"query leaf", "return x+1"}, {"dependencies", "b.py -> a.py"}, {"-json impact leaf", `"Paths":["a.py","b.py"]`}, {"outline", "a.py:1 leaf"}, {"flow x", "[return]"},
	} {
		var buf bytes.Buffer
		if err := cli(append([]string{"-root", dir}, strings.Fields(tc.args)...), &buf); err != nil || !strings.Contains(buf.String(), tc.want) || strings.Contains(buf.String(), "ignored.py") {
			t.Fatalf("%s: %v %s", tc.args, err, buf.String())
		}
	}
}
