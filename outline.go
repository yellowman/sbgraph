package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/scanner"
)

// These formats contribute outline entries only. A patch or grammar cannot
// introduce definitions into the program's call graph.
func outlineOnly(ext string) bool {
	return ext == ".y" || ext == ".patch" || ext == ".diff" || (len(ext) == 2 && ext[0] == '.' && ext[1] >= '1' && ext[1] <= '9')
}

// Ignore labels (including switch defaults) inside C actions.
func (g *graph) productions(text string, offset int) error {
	var s scanner.Scanner
	s.Init(strings.NewReader(text))
	s.Mode = scanner.ScanIdents | scanner.ScanChars | scanner.ScanStrings | scanner.ScanComments | scanner.SkipComments
	s.Error = func(*scanner.Scanner, string) {}
	depth, line := 0, 0
	var name string
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		switch tok {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case scanner.Ident:
			if depth == 0 {
				name = s.TokenText()
				line = offset + s.Line
				continue
			}
		case ':':
			if depth == 0 && name != "" {
				if len(g.Nodes) >= maxSymbols {
					return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols)
				}
				g.Nodes = append(g.Nodes, node{Name: "rule " + name, Line: line, End: line, Kind: "section"})
			}
		}
		name = ""
	}
	return nil
}

func (g *graph) outlineDocument(f file, ext string) error {
	g.units = append(g.units, unit{})
	section, line, start, end, offset := 0, 0, 0, len(f.Text), 0
	var c strings.Builder
	offsetLine := 0
	inC := false
	for raw := range strings.SplitAfterSeq(f.Text, "\n") {
		line++
		offset += len(raw)
		s := strings.TrimSpace(raw)
		name := ""
		switch ext {
		case ".y":
			// Blank grammar actions, preserving source lines for the C scanner.
			switch s {
			case "%%":
				section++
				if section == 1 {
					start = offset
					offsetLine = line
				} else if section == 2 {
					end = offset - len(raw)
				}
				inC = section == 2
			case "%{":
				inC = true
			case "%}":
				inC = false
			default:
				if inC {
					c.WriteString(raw)
					continue
				}

			}
			c.WriteByte('\n')
		case ".diff", ".patch":
			if strings.HasPrefix(raw, "+++ ") || strings.HasPrefix(raw, "@@ ") {
				name = s
			}
		default:
			if strings.HasPrefix(raw, ".Sh ") || strings.HasPrefix(raw, ".Ss ") || strings.HasPrefix(raw, ".SH ") || strings.HasPrefix(raw, ".SS ") {
				name = s
			}
		}
		if name != "" {
			if len(g.Nodes) >= maxSymbols {
				return exceeded("file_definitions", len(g.Nodes)+1, maxSymbols).at(f.Path, line)
			}
			g.Nodes = append(g.Nodes, node{Name: strings.Clone(name[:min(len(name), 200)]), Line: line, End: line, Kind: "section"})
		}
	}
	if ext == ".y" {
		if start > 0 {
			if err := g.productions(f.Text[start:end], offsetLine); err != nil {
				return err
			}
		}
		return g.readC(0, c.String())
	}
	return nil
}

var parameterEnd = regexp.MustCompile(`\)\s*(?::|->)`)

// Include the original declaration without copying the function body.
func outlineHeader(n node, data []byte) string {
	if n.begin < 0 || n.begin >= len(data) || n.stop <= n.begin {
		return ""
	}
	b := data[n.begin:min(n.stop, len(data), n.begin+2048)]
	if n.lang == python {
		if !bytes.HasPrefix(b, []byte("def ")) && !bytes.HasPrefix(b, []byte("async def ")) {
			return ""
		}
		// A return annotation can separate ')' from the colon.
		if i := parameterEnd.FindIndex(b); i != nil {
			b = b[:i[0]+1]
		} else {
			return ""
		}
	} else if n.lang == verilogLang && n.Kind == "module_declaration" {
		if i := bytes.IndexByte(b, ';'); i >= 0 {
			b = b[:i]
		} else {
			return ""
		}
	} else {
		return ""
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func renderOutline(out io.Writer, root *os.Root, paths []string, g *graph, label func(node) string) error {
	previous := -1
	var data []byte
	found := false
	for _, n := range g.Nodes {
		if n.File != previous {
			previous = n.File
			data = nil
			ext := strings.ToLower(filepath.Ext(paths[n.File]))
			if extensions[ext] == verilogLang || ext == ".py" || ext == ".pyi" || ext == ".pyw" {
				var err error
				data, err = readSource(root, paths[n.File], maxBytes, 0)
				if err != nil {
					return err
				}
			}
		}
		if n.Name == "<module>" {
			continue
		}
		found = true
		if n.lang == python && n.Kind == "class" {
			fmt.Fprintf(out, "%s:%d class %s\n", paths[n.File], n.Line, n.Name)
		} else if detail := outlineHeader(n, data); detail != "" {
			fmt.Fprintf(out, "%s  %s\n", label(n), detail)
		} else {
			fmt.Fprintln(out, label(n))
		}
	}
	for i, u := range g.units {
		for _, v := range u.Instances {
			fmt.Fprintf(out, "%s:%d instance %s : %s\n", paths[i], v.NameLine, (instanceSite{instanceFact: v}).localPath(), v.Type)
		}
	}
	if !found {
		fmt.Fprintf(out, "No indexed definitions in %d file(s).\n", len(paths))
	}
	return nil
}
