package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const version = "1.0.0"
const usage = `sbgraph [options] outline|dependencies
sbgraph [options] query|callers|callees|impact|flow SYMBOL
sbgraph --stream    read newline-separated JSON packets from stdin
Options: -root DIR  -json  -depth 1..12  -D NAME  -U NAME  -I DIR  -version`

func cli(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sbgraph", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(out, usage) }
	root := fs.String("root", ".", "source directory")
	raw := fs.Bool("json", false, "write JSON")
	ver := fs.Bool("version", false, "print version")
	req := request{Defines: map[string]bool{}}
	fs.IntVar(&req.Depth, "depth", 5, "impact depth")
	fs.Func("D", "defined flag", func(v string) error { req.Defines[v] = true; return nil })
	fs.Func("U", "undefined flag", func(v string) error { req.Defines[v] = false; return nil })
	fs.Func("I", "include directory", func(v string) error {
		if !filepath.IsLocal(v) || len(req.IncludePaths) >= 16 {
			return errors.New("expected up to 16 local include paths")
		}
		req.IncludePaths = append(req.IncludePaths, v)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *ver {
		_, err := fmt.Fprintln(out, "sbgraph", version)
		return err
	}
	req.Action = fs.Arg(0)
	req.Symbol = fs.Arg(1)
	if req.Depth < 1 || req.Depth > 12 {
		return errors.New("depth must be 1 to 12")
	}
	switch req.Action {
	case "outline", "dependencies":
		if fs.NArg() != 1 {
			return errors.New(usage)
		}
	case "query", "callers", "callees", "impact", "flow":
		if fs.NArg() != 2 || req.Symbol == "" || len(req.Symbol) > 256 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	dir, err := os.OpenRoot(*root)
	if err != nil {
		return err
	}
	defer dir.Close()
	paths, err := sources(dir)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("no supported files")
	}
	// Keep the directory reader and the stream protocol on the same index path.
	reader, writer := io.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); writer.CloseWithError(feed(dir, paths, req, writer)) }()
	var buf bytes.Buffer
	err = run(reader, &buf)
	reader.Close()
	<-done
	if err != nil {
		return err
	}
	var g graph
	if err = json.Unmarshal(buf.Bytes(), &g); err != nil {
		return err
	}
	if *raw {
		return json.NewEncoder(out).Encode(struct {
			Paths []string
			*graph
		}{paths, &g})
	}
	return render(out, dir, paths, &g, req)
}

func supported(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if _, ok := extensions[ext]; ok {
		return true
	}
	switch ext {
	case ".c", ".h", ".go", ".js", ".jsx", ".mjs", ".cjs", ".cpp", ".cc", ".cxx", ".c++", ".hpp", ".hh", ".hxx", ".h++", ".ipp", ".tpp", ".inl", ".py", ".pyw", ".pyi", ".rb", ".rake", ".gemspec", ".pl", ".pm", ".t", ".psgi", ".ads", ".adb", ".ada", ".f", ".for", ".ftn", ".f77", ".f90", ".f95", ".f03", ".f08", ".f18", ".java", ".s", ".asm", ".nasm", ".masm", ".gas", ".inc", ".sx":
		return true
	}
	return false
}
func sources(root *os.Root) ([]string, error) {
	var paths []string
	dirs := []string{"."}
	visited := 0
	for len(dirs) > 0 {
		path := dirs[0]
		dirs = dirs[1:]
		dir, err := root.Open(path)
		if err != nil {
			return nil, err
		}
		entries, err := dir.ReadDir(50001 - visited)
		dir.Close()
		if err != nil && err != io.EOF {
			return nil, err
		}
		visited += len(entries)
		if visited > 50000 {
			return nil, tooLarge
		}
		for _, e := range entries {
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			name := filepath.Join(path, e.Name())
			if e.IsDir() {
				switch e.Name() {
				case ".git", ".hg", ".svn", "vendor", "node_modules", "__pycache__", ".venv", "venv", "dist", "build", "target", ".next":
					continue
				}
				dirs = append(dirs, name)
			} else if e.Type().IsRegular() && supported(name) {
				paths = append(paths, name)
				if len(paths) > maxFiles {
					return nil, tooLarge
				}
			}
		}
	}
	slices.Sort(paths)
	return paths, nil
}
func readSource(root *os.Root, path string, limit int) ([]byte, error) {
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return nil, tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(data) > limit {
		return nil, tooLarge
	}
	return data, err
}
func feed(root *os.Root, paths []string, req request, w io.Writer) error {
	enc := json.NewEncoder(w)
	remaining := maxBytes
	for _, path := range paths {
		data, err := readSource(root, path, remaining)
		if err != nil {
			return err
		}
		remaining -= len(data)
		if err = enc.Encode(struct {
			file
			request
		}{file{path, string(data)}, req}); err != nil {
			return err
		}
		req = request{}
	}
	return nil
}
func render(out io.Writer, root *os.Root, paths []string, g *graph, r request) error {
	for _, i := range g.Skipped {
		fmt.Fprintln(out, "Skipped malformed source", paths[i])
	}
	for _, i := range g.Excluded {
		fmt.Fprintln(out, "Excluded by build flags", paths[i])
	}
	if g.Unresolved > 0 {
		fmt.Fprintln(out, "Unresolved or ambiguous sites:", g.Unresolved)
	}
	label := func(n node) string {
		name := n.Name
		if n.Owner != "" {
			name = n.Owner + "." + name
		}
		return fmt.Sprintf("%s:%d %s", paths[n.File], n.Line, name)
	}
	found := false
	switch r.Action {
	case "dependencies":
		for _, e := range g.Dependencies {
			fmt.Fprintln(out, paths[e[0]], "->", paths[e[1]])
			found = true
		}
	case "flow":
		for _, s := range g.Flow {
			fmt.Fprintf(out, "%s:%d %s %s [%s]\n", paths[s.File], s.Line, s.Scope, s.Name, s.Kind)
			found = true
		}
		if g.Clipped {
			fmt.Fprintln(out, "[flow truncated]")
		}
	case "outline", "query":
		previous := -1
		var lines [][]byte
		for _, n := range g.Nodes {
			if r.Action == "query" && !(n.Name == r.Symbol || n.Name == "__init__" && n.Owner == r.Symbol || caseFolded(paths[n.File]) && strings.EqualFold(n.Name, r.Symbol)) {
				continue
			}
			fmt.Fprintln(out, label(n))
			found = true
			if r.Action == "query" {
				if previous != n.File {
					data, err := readSource(root, paths[n.File], maxBytes)
					if err != nil {
						return err
					}
					lines = bytes.Split(data, []byte("\n"))
					previous = n.File
				}
				for i := n.Line; i <= n.End && i <= len(lines); i++ {
					fmt.Fprintf(out, "%d %s\n", i, lines[i-1])
				}
			}
		}
	default:
		for i, e := range g.Edges {
			hint := g.Hints[i]
			if hint == "" {
				hint = "by name"
			}
			fmt.Fprintf(out, "%s (line %d) -> %s [%s]\n", label(g.Nodes[e[0]]), e[2], label(g.Nodes[e[1]]), hint)
			found = true
		}
	}
	if !found {
		fmt.Fprintln(out, "No matching indexed sites. Check the source for indirect or unresolved references.")
	}
	return nil
}

func caseFolded(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ads", ".adb", ".ada", ".f", ".for", ".ftn", ".f77", ".f90", ".f95", ".f03", ".f08", ".f18", ".vhd", ".vhdl", ".sql":
		return true
	}
	return false
}
