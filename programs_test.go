package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProgramScopes(t *testing.T) {
	root := t.TempDir()
	put := func(path, body string) {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, prog := range []string{"one", "two"} {
		put(prog+"/Makefile", "PROG= "+prog+"\n.PATH: ${.CURDIR}/../shared\nSRCS= client.c \\\n  worker.c util.c\nCFLAGS+= -D"+strings.ToUpper(prog)+"\n")
		put(prog+"/client.c", "void client(void){serve(); helper();}")
		put(prog+"/worker.c", "void serve(void){client();}")
	}
	put("shared/util.c", "void helper(void){}")
	cache := filepath.Join(t.TempDir(), "cache")
	run := func(args ...string) string {
		var b bytes.Buffer
		if err := cli(append([]string{"-root", root, "-cache", cache, "-D", "ONE"}, args...), &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	got := run("dependencies")
	for _, bad := range []string{"one/client.c -> two/", "two/worker.c -> one/"} {
		if strings.Contains(got, bad) {
			t.Fatal(got)
		}
	}
	for _, s := range []string{"one/client.c -> one/worker.c", "two/client.c -> shared/util.c", "one/client.c -> shared/util.c"} {
		if !strings.Contains(got, s) {
			t.Fatal(got)
		}
	}
	if got := run("callers", "serve"); strings.Count(got, " -> ") != 2 || !strings.Contains(got, "[program one]") {
		t.Fatal(got)
	}
	if got := run("cycles"); strings.Contains(got, "one/client.c [cycle group 1] -> two/") || !strings.Contains(got, "cycle group 2") {
		t.Fatal(got)
	}
	// A Makefile edit must take effect on a warm source cache.
	put("two/Makefile", "PROG= two\nSRCS= client.c worker.c ../one/client.c\n")
	if got := run("dependencies"); !strings.Contains(got, "one/client.c -> two/worker.c") {
		t.Fatal(got)
	}
}
func TestPartialTaskSearch(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.c"), []byte("void reservation(void){}\nvoid reservation_sharing(void){}\nvoid other(void){}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"-bounded"}, {"-cache", filepath.Join(t.TempDir(), "cache")}} {
		var out bytes.Buffer
		if err := cli(append(flags, "-root", root, "search", "reservation sharing patherr cspf"), &out); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.HasPrefix(got, "index.c:2 reservation_sharing ") || !strings.Contains(got, "index.c:1 reservation ") || strings.Contains(got, "other") {
			t.Fatal(got)
		}
	}
}

func TestCallbackDiagnostics(t *testing.T) {
	g := graph{}
	if err := g.readC(0, "int test(void){if (check(x)) return (sizeof(x)); return obj->cb(x);}"); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.calls {
		if cNonCallee(c.name) {
			t.Fatal(c)
		}
	}
	for i := 0; i <= maxCallbackTargets; i++ {
		g.bind("unused", string(rune(1000+i)))
		g.bind(".cb", string(rune(1000+i)))
	}
	if g.Unresolved != 0 {
		t.Fatal(g.Unresolved)
	}
	n := len(g.calls)
	if err := g.expandBindings(); err != nil || g.Unresolved != 1 || len(g.calls) != n+maxCallbackTargets {
		t.Fatal(err, g.Unresolved, len(g.calls), n)
	}
}

func TestProgramSameFile(t *testing.T) {
	root := t.TempDir()
	for path, src := range map[string]string{
		"Makefile": "PROG=demo\nSRCS=ipc.c\n",
		"ipc.c":    "static void now(void){}\nvoid send_msg(void){now();}\nvoid record(void){send_msg();}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []string{"callers", "explore", "callees"} {
		var buf bytes.Buffer
		name := "send_msg"
		if action == "callees" {
			name = "record"
		}
		if err := cli([]string{"-root", root, "-program", "demo", action, name}, &buf); err != nil || !strings.Contains(buf.String(), "[program demo]") {
			t.Fatal(err, buf.String())
		}
	}
}
