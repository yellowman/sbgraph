package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestFlowBoundaries(t *testing.T) {
	cases := []struct{ path, source, want, avoid string }{
		{"test.c", "int first(int x){int y=\n x+1; /* x */ return y;} int second(){return y;}", "first y return", "second y"},
		{"x.c", "int f(int x){int y=0; int *p=&y; int *q=p; *q=x; return y;}", "f y return", "q depends on x"},
		{"x.c", "int f(int x){int y=x; if(ok){y=0;}return y;}", "f y possible return", "f y return"},
		{"x.py", "def f(x):\n    y = (\n        x + 1\n    )\n    # z = x\n    if ok:\n        y = 0\n    return y", "f y possible return", "z depends"},
		{"x.js", "function a(x){let y=x; return y;} function b(){return y;}", "a y return", "b y"},
	}
	for _, tc := range cases {
		var in, out bytes.Buffer
		json.NewEncoder(&in).Encode(map[string]string{"Action": "flow", "Path": tc.path, "Symbol": "x", "Text": tc.source})
		if err := run(&in, &out); err != nil {
			t.Fatal(err)
		}
		var g graph
		if err := json.Unmarshal(out.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		text := ""
		for _, s := range g.Flow {
			text += s.Scope + " " + s.Name + " " + s.Kind + "\n"
		}
		if !strings.Contains(text, tc.want) || strings.Contains(text, tc.avoid) {
			t.Errorf("%s: %s", tc.path, text)
		}
	}
}
