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
	if tool.Name != "code_map" || tool.Description == "" || strings.Join(props["action"].Enum, " ") != "outline query callers callees impact dependencies flow search explore macros instances locate references implementations cycles affected context unresolved" {
		t.Fatal(out.String())
	}
	for _, key := range []string{"symbol", "path", "top", "primitive", "depth", "limit", "offset", "program", "defines", "include_paths"} {
		if props[key].Description == "" {
			t.Errorf("missing guidance for %s", key)
		}
	}
}

func TestFlowPage(t *testing.T) {
	dir := t.TempDir()
	text := "module pipe;\nlogic state_q;\ninitial begin\n" + strings.Repeat("state_q = 1;\n", 592) + "end\nendmodule"
	if err := os.WriteFile(filepath.Join(dir, "pipe.sv"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	var all []string
	for len(all) < 593 {
		var out bytes.Buffer
		if err := cli([]string{"-bounded", "-root", dir, "-offset", fmt.Sprint(len(all)), "-page-bytes", "10000", "flow", "state_q"}, &out); err != nil {
			t.Fatal(err)
		}
		rows := strings.Split(strings.TrimSpace(out.String()), "\n")
		if strings.HasPrefix(rows[len(rows)-1], "[More") {
			if len(rows) < 2 || rows[len(rows)-1] != fmt.Sprintf("[More flow rows. Repeat with offset=%d]", len(all)+len(rows)-1) {
				t.Fatal("wrong continuation")
			}
			rows = rows[:len(rows)-1]
		} else if len(all)+len(rows) != 593 {
			t.Fatal("early end")
		}
		all = append(all, rows...)
	}
	for i, row := range all[1:] {
		if row != fmt.Sprintf("pipe.sv:%d pipe state_q [write]", i+4) {
			t.Fatal(row)
		}
	}
}

func TestAppSnapshot(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for _, bounded := range []bool{true, false} {
		for _, name := range []string{"serve", "serve", "other"} {
			for path, source := range map[string]string{"a.py": "class Mount: pass", "b.py": "from .a import Mount\ndef " + name + "(): return Mount()"} {
				if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var reference string
			for _, dir := range []string{"", cache} {
				args := []string{"-root", root, "-cache", dir, "impact", "Mount"}
				if bounded {
					args = append([]string{"-bounded"}, args...)
				}
				var out bytes.Buffer
				if err := cli(args, &out); err != nil {
					t.Fatal(err)
				}
				if dir == "" {
					reference = out.String()
				}
				if out.String() != reference || !strings.Contains(reference, name+" (line 2)") || !strings.Contains(reference, "[import]") {
					t.Fatal(out.String(), reference)
				}
			}
		}
	}
}

func TestNavigationCLI(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for path, src := range map[string]string{"a.py": "from b import run\nclass Base: pass\ndef start(): run()", "b.py": "from a import start, Base\nclass Child(Base): pass\ndef run(): return invoke(start)"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []struct {
		args []string
		want string
	}{
		{[]string{"callers", "start"}, "[argument reference]"},
		{[]string{"implementations", "Base"}, "Child -> Base"},
		{[]string{"cycles"}, "cycle group"},
		{[]string{"affected", "a.py"}, "b.py [dependent hop 1]"},
		{[]string{"context", "how does start work"}, "def start()"},
		{[]string{"references", "start"}, "b.py:3 [argument]"},
	} {
		for _, base := range [][]string{{"-root", root}, {"-root", root, "-bounded", "-cache", cache}} {
			var out bytes.Buffer
			if err := cli(append(base, q.args...), &out); err != nil || !strings.Contains(out.String(), q.want) {
				t.Fatal(q, err, out.String())
			}
		}
	}
}

func TestCachedPythonModuleCallback(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := os.Chmod(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"pkg", "other"} {
		if err := os.Mkdir(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, source := range map[string]string{"pkg/jobs.py": "def task(): pass", "other/jobs.py": "def task(): pass", "queue.py": "def submit(cb): cb()", "pkg/main.py": "from . import jobs\nfrom queue import submit\ndef enqueue(): submit(jobs.task)"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"", cache, cache} {
		var out bytes.Buffer
		if err := cli([]string{"-bounded", "-root", root, "-cache", dir, "callers", "task"}, &out); err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.String(), "-> pkg/jobs.py:1 task") != 2 || strings.Contains(out.String(), "other/jobs.py") {
			t.Fatal(out.String())
		}
	}
}
