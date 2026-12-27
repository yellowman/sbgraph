package main

import "regexp"

// Blank GPU qualifiers and launch configurations that the C++ grammar
// otherwise misreads as types and shift expressions. Keep byte and line offsets.
var gpuSyntax = regexp.MustCompile(`(?s)//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b(?:kernel|vertex|fragment|device|constant|threadgroup|thread|__global__|__device__|__host__|__shared__|__constant__|__forceinline__|__noinline__|__restrict__)\b|<<<[^;{}]*?>>>`)

func gpuSource(text string, metal bool) string {
	b := []byte(text)
	for _, m := range gpuSyntax.FindAllStringIndex(text, -1) {
		s := text[m[0]:m[1]]
		if s[0] == '/' || s[0] == '"' || s[0] == '\'' || metal == (s[0] == '_' || s[0] == '<') {
			continue
		}
		for i := m[0]; i < m[1]; i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	return string(b)
}
