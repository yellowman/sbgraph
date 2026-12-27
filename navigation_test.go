package main

import (
	"strings"
	"testing"
)

func TestApplicationNavigation(t *testing.T) {
	fs := []file{
		{"lib/api.py", "from .worker import run\nclass Handler: pass\ndef start(): run()\n"},
		{"lib/worker.py", "from .api import start, Handler\nclass Worker(Handler): pass\ndef run():\n    return schedule(start)\n"},
		{"other.py", "from lib.api import start\ndef outer(): start()\n"},
	}
	for _, tc := range []struct {
		action, symbol, kind string
		count                int
	}{
		{"implementations", "Handler", "declared base", 1},
		{"cycles", "", "cycle group 1", 2},
		{"affected", "lib/api.py", "dependent hop 1", 2},
		{"references", "start", "argument", 1},
	} {
		g := appGraph(t, tc.action, tc.symbol, fs...)
		count := 0
		for _, f := range g.Findings {
			if f.Kind == tc.kind {
				count++
			}
		}
		if count != tc.count {
			t.Errorf("%s: %+v", tc.action, g.Findings)
		}
	}
	g := appGraph(t, "callers", "start", fs...)
	if len(g.Edges) != 2 || g.Hints[0] != "argument reference" {
		t.Fatal(g.Edges, g.Hints)
	}
	g = appGraph(t, "callees", "run", fs...)
	if len(g.Edges) != 0 {
		t.Fatal(g.Edges)
	}
	g = appGraph(t, "context", "where does the worker start processing messages", fs...)
	if len(g.Matches) == 0 || g.Matches[0].Definition.Name != "start" || len(g.Matches[0].Incoming) == 0 {
		t.Fatal(g.Matches)
	}
}
func TestImplementations(t *testing.T) {
	for _, tc := range []struct{ file, text, want string }{
		{"impl.go", "package ex;type Sink interface{Put(int)};type Writer struct{};func(Writer)Put(int){};type Bad struct{};func(Bad)Put(string){}", "Writer"},
		{"impl.ts", "interface Sink {} class Writer implements Sink {}", "Writer"},
		{"Impl.java", "interface Sink {} class Writer implements Sink {}", "Writer"},
		{"lib.rs", "trait Sink {} struct Writer; impl Sink for Writer {}", "Writer"},
		{"impl.cpp", "class Writer: public Sink {};", "Writer"},
	} {
		g := appGraph(t, "implementations", "Sink", file{tc.file, tc.text})
		if len(g.Findings) != 1 || !strings.HasPrefix(g.Findings[0].Detail, tc.want) {
			t.Errorf("%s: %v", tc.file, g.Findings)
		}
	}
}
func TestChangedFiles(t *testing.T) {
	fs := []file{{"a/lib.py", "def hook(): pass"}, {"b/lib.py", "def hook(): pass"}, {"a/client.py", "from .lib import hook"}, {"a/app.py", "from .client import hook"}}
	g := appGraph(t, "affected", "lib.py", fs...)
	if len(g.Findings) != 1 || g.Findings[0].File != -1 {
		t.Fatal(g.Findings)
	}
	g = appGraph(t, "affected", "a/lib.py,a/client.py", fs...)
	if len(g.Findings) != 3 || g.Findings[2].Kind != "dependent hop 1" {
		t.Fatal(g.Findings)
	}
	g = appGraph(t, "affected", "a/lib.py", fs...)
	if len(g.Findings) != 3 || g.Findings[2].Kind != "dependent hop 2" {
		t.Fatal(g.Findings)
	}
	if g := appGraph(t, "cycles", "", fs...); len(g.Findings) > 0 {
		t.Fatal(g.Findings)
	}
}
func TestReferenceSpelling(t *testing.T) {
	g := appGraph(t, "references", "READY", file{"lib.py", "READY = True\n# READY\nprint('READY')\nif READY: pass\nNOT_READY = 0"})
	if len(g.Findings) != 2 || g.Findings[1].Line != 4 {
		t.Fatal(g.Findings)
	}
}
func TestRecoveredTag(t *testing.T) {
	g := appGraph(t, "callers", "Entry", file{"Entry.tsx", "export function Entry(){return null}"}, file{"Test.tsx", `vi.mock('src',async (original) => {
 const actual = await original<typeof import('src')>()
 return {...actual}
})
import { Entry } from './Entry'
function use(){return <Entry/>}`})
	if len(g.Edges) != 1 || !strings.HasPrefix(g.Hints[0], "jsx") {
		t.Fatal(g.Edges, g.Hints)
	}
}

func TestCalleeValueEvidence(t *testing.T) {
	g := appGraph(t, "callees", "ready", file{"lib.py", "FLAGS = set()\nclass Start: pass\ndef ready(op): return isinstance(op, Start) and op in FLAGS"})
	if len(g.Edges) != 2 || g.Hints[0] != "argument reference" || g.Hints[1] != "value reference" {
		t.Fatal(g.Edges, g.Hints)
	}
}
