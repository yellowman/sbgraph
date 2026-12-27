package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		{"-bounded query leaf", "return x+1"}, {"-bounded search LEAF", "a.py:1 leaf"}, {"callers leaf", "b.py:2 top"}, {"callees top", "a.py:1 leaf"}, {"query leaf", "return x+1"}, {"dependencies", "b.py -> a.py"}, {"-json impact leaf", `"Paths":["a.py","b.py"]`}, {"outline", "a.py:1 leaf"}, {"flow x", "[return]"},
	} {
		var buf bytes.Buffer
		if err := cli(append([]string{"-root", dir}, strings.Fields(tc.args)...), &buf); err != nil || !strings.Contains(buf.String(), tc.want) || strings.Contains(buf.String(), "ignored.py") {
			t.Fatalf("%s: %v %s", tc.args, err, buf.String())
		}
	}
}

func TestDirectoryBeyondTwoHundredFiles(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 350; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("src%03d.py", i)), []byte("# comment"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "z.py"), []byte("def last(): pass"), 0600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := cli([]string{"-root", dir, "query", "last"}, &buf); err != nil || !strings.Contains(buf.String(), "z.py:1") {
		t.Fatalf("%v: %s", err, buf.String())
	}
}

func TestIncrementalDiscovery(t *testing.T) {
	root := t.TempDir()
	cache := t.TempDir()
	os.Chmod(cache, 0700)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.py", "def save_row(): return 1\ndef save_row_copy(): pass")
	write("b.py", "def mid(): return save_row()\ndef top(): return mid()")
	runCLI := func(action, query string) string {
		var buf bytes.Buffer
		if err := cli([]string{"-root", root, "-cache", cache, action, query}, &buf); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if text := runCLI("search", "save row"); !strings.HasPrefix(text, "a.py:1 save_row [rank 90]") {
		t.Fatal(text)
	}
	cold := runCLI("explore", "save_row")
	if !strings.Contains(cold, "return 1") || !strings.Contains(cold, "b.py:2 top") || cold != runCLI("explore", "save_row") {
		t.Fatal(cold)
	}
	stamp := time.Unix(1, 0)
	b := filepath.Join(root, "b.py")
	os.Chtimes(b, stamp, stamp)
	write("b.py", "def mid(): return save_row()\ndef alt(): return mid()")
	os.Chtimes(b, stamp, stamp)
	if text := runCLI("explore", "save_row"); !strings.Contains(text, "b.py:2 alt") || strings.Contains(text, "b.py:2 top") {
		t.Fatal(text)
	}
	os.Remove(b)
	if text := runCLI("explore", "save_row"); strings.Contains(text, "b.py") {
		t.Fatal(text)
	}
	if err := os.WriteFile(filepath.Join(cache, "sbgraph.cache"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if text := runCLI("query", "save_row"); !strings.Contains(text, "return 1") {
		t.Fatal(text)
	}
}

func TestToolSchema(t *testing.T) {
	var out bytes.Buffer
	if err := cli([]string{"-root", "missing", "--tool-schema"}, &out); err != nil {
		t.Fatal(err)
	}
	var tool struct {
		Name, Description string
		Parameters        struct {
			Properties map[string]struct {
				Enum        []string
				Description string
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &tool); err != nil {
		t.Fatal(err)
	}
	props := tool.Parameters.Properties
	if tool.Name != "code_map" || tool.Description == "" || strings.Join(props["action"].Enum, " ") != "outline query callers callees impact dependencies flow search explore macros instances locate" {
		t.Fatal(out.String())
	}
	for _, key := range []string{"symbol", "path", "top", "depth", "limit", "defines", "include_paths"} {
		if props[key].Description == "" {
			t.Errorf("missing guidance for %s", key)
		}
	}
}
