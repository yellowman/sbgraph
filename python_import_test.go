package main

import "testing"

func TestPythonPackageMembers(t *testing.T) {
	for _, statement := range []string{
		"from pkg import jobs",
		"from pkg import other, jobs",
		"from pkg import (jobs as api,)",
		"from . import jobs as api",
		"import pkg.jobs as api",
		"import pkg.jobs",
	} {
		t.Run(statement, func(t *testing.T) {
			alias := "jobs"
			switch statement {
			case "from pkg import (jobs as api,)", "from . import jobs as api", "import pkg.jobs as api":
				alias = "api"
			case "import pkg.jobs":
				alias = "pkg.jobs"
			}
			files := []file{
				{"pkg/jobs.py", "def task(): pass"},
				{"other/jobs.py", "def task(): pass"},
				{"pkg/client.py", statement + "\ndef call(): " + alias + ".task()\ndef enqueue(): submit(" + alias + ".task)\ndef keyword(): submit(work=" + alias + ".task)"},
			}
			for _, action := range []string{"callers", "impact", "callees"} {
				sym, want := "task", 3
				if action == "callees" {
					sym, want = "call", 1
				}
				g := appGraph(t, action, sym, files...)
				if len(g.Edges) != want {
					t.Errorf("%s: %v %v", action, g.Edges, g.Hints)
					continue
				}
				for i, e := range g.Edges {
					if g.Nodes[e[1]].File != 0 || (e[2] > 2 && g.Hints[i] != "argument reference") {
						t.Errorf("%s: %v %v", action, g.Nodes, g.Hints)
					}
				}
			}
		})
	}
}
func TestPythonQualifiedCallbackScope(t *testing.T) {
	g := appGraph(t, "callers", "task",
		file{"pkg/jobs.py", "def task(): pass"},
		file{"other/jobs.py", "def task(): pass"},
		file{"lib.py", "def submit(cb): cb()"},
		file{"pkg/client.py", "from . import jobs\nfrom lib import submit\ndef enqueue(): submit(jobs.task)\ndef shadow(jobs): submit(jobs.task)"})
	if len(g.Edges) != 2 {
		t.Fatal(g.Edges, g.Hints)
	}
	for _, e := range g.Edges {
		if g.Nodes[e[1]].File != 0 || g.Nodes[e[0]].Name == "shadow" {
			t.Fatal(g.Nodes, g.Edges)
		}
	}
}

func TestPythonImportedClassAndModule(t *testing.T) {
	fs := []file{
		{"pkg/jobs.py", "class Worker:\n @staticmethod\n def task(): pass\ndef task(): pass"},
		{"pkg/__init__.py", "def task(): pass"},
		{"run.py", "from pkg import jobs\nfrom pkg.jobs import Worker as W\ndef use(): jobs.task(); W.task()\ndef callback(): call(jobs.task)"},
	}
	g := appGraph(t, "callers", "task", fs...)
	if len(g.Edges) != 3 {
		t.Fatal(g.Nodes, g.Edges)
	}
	for i, e := range g.Edges {
		n := g.Nodes[e[1]]
		if n.File != 0 || (n.Owner == "Worker") != (i == 1) {
			t.Fatal(g.Nodes, g.Edges)
		}
	}
}
func TestPythonShadowedReceiver(t *testing.T) {
	g := appGraph(t, "callers", "task", file{"pkg/jobs.py", "def task(): pass"}, file{"main.py", "from pkg import jobs\ndef inner(jobs): jobs.task()"})
	if len(g.Edges) != 0 {
		t.Fatal(g.Nodes, g.Edges)
	}
}
