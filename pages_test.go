package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGraphPages(t *testing.T) {
	d := t.TempDir()
	var body strings.Builder
	body.WriteString("int called(void){return 1;}\n")
	for i := range 68 {
		fmt.Fprintf(&body, "int item%d(void){return %d > called();}\n", i, i)
	}
	body.WriteString("void real(void){ ops->callback(); }\n#define WRAP(a) ((a)+1)\nint wrapped(void){return WRAP(1);}\n")
	if err := os.WriteFile(filepath.Join(d, "input.c"), []byte(body.String()), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		var b bytes.Buffer
		if err := cli(append([]string{"-root", d, "-bounded"}, args...), &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	for _, pair := range [][2]string{{"callers", "called"}, {"search", "item"}, {"references", "called"}} {
		first := run("-limit", "50", pair[0], pair[1])
		second := run("-offset", "50", "-limit", "50", pair[0], pair[1])
		if !strings.Contains(first, "offset=50") || !strings.Contains(second, "input.c:") || strings.Contains(second, "offset=") {
			t.Fatal(first, second)
		}
	}
	first := run("-page-bytes", "189", "callers", "called")
	n := strings.Count(first, "(line ")
	if n < 1 || n >= 50 || !strings.Contains(first, fmt.Sprintf("offset=%d", n)) {
		t.Fatal(first)
	}
	if out := run("-offset", fmt.Sprint(n), "callers", "called"); !strings.Contains(out, fmt.Sprintf("item%d (line", n)) {
		t.Fatal(out)
	}
	if out := run("unresolved"); !strings.Contains(out, "2 unresolved") || !strings.Contains(out, "real -> .callback") || !strings.Contains(out, "wrapped -> WRAP") {
		t.Fatal(out)
	}
}
func TestLiteralProfile(t *testing.T) {
	d := t.TempDir()
	put := func(name, body string) {
		path := filepath.Join(d, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(t.TempDir(), "cache")
	run := func(name string, flags ...string) (string, error) {
		var out bytes.Buffer
		args := []string{"-root", d, "-cache", cache, "-program", name}
		err := cli(append(append(args, flags...), "outline"), &out)
		return out.String(), err
	}
	put("shared/common.c", "#ifdef B\nvoid b_only(void){}\n#endif\n#ifdef A\nvoid a_only(void){}\n#endif\n")
	if _, err := run("a"); err == nil {
		t.Fatal("missing Makefile accepted")
	}
	for _, name := range []string{"a", "b"} {
		put(name+"/Makefile", "PROG="+name+"\nSRCS=local.c common.c\n.PATH: ../shared\nCFLAGS+=-D"+strings.ToUpper(name)+"\n")
		put(name+"/local.c", "void local_"+name+"(void){}")
	}
	if out, err := run("a"); err != nil || !strings.Contains(out, "a_only") || strings.Contains(out, "b_only") || strings.Contains(out, "local_b") {
		t.Fatal(err, out)
	}
	if out, err := run("a", "-U", "A", "-D", "B"); err != nil || strings.Contains(out, "a_only") || !strings.Contains(out, "b_only") {
		t.Fatal(err, out)
	}
	put("a/Makefile", "PROG=a\nSRCS=local.c missing.c\n")
	if _, err := run("a"); err == nil {
		t.Fatal("missing source accepted")
	}
}
