package main

import (
	"bytes"
	_ "embed"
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

//go:embed tool.json
var toolSchema []byte

const version = "1.4.6"
const usage = `sbgraph [options] outline [FILE] | dependencies | cycles | unresolved
sbgraph [options] references|implementations SYMBOL
sbgraph [options] affected FILE [FILE ...]
sbgraph [options] context "TASK"
sbgraph [options] instances [NAME]
sbgraph [options] [-top MODULE] [-primitive TYPE] locate HIERARCHY
sbgraph [options] macros [SYMBOL]
sbgraph [options] query|callers|callees|impact SYMBOL
sbgraph [options] [-offset N] [-page-bytes N] flow SYMBOL
sbgraph [options] search|explore QUERY
sbgraph --tool-schema    print the model function declaration as JSON
sbgraph --stream    read newline-separated JSON packets from stdin
Options: -root DIR  -bounded  -json  -cache DIR  -stats  -program NAME  -offset N  -limit N  -depth 1..12  -D NAME[=VALUE]  -U NAME  -I DIR  -version`

func cli(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sbgraph", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(out, usage) }
	root := fs.String("root", ".", "source directory")
	bounded := fs.Bool("bounded", false, "use sandbox graph limits")
	offset := fs.Int("offset", 0, "skip result rows")
	pageBytes := fs.Int("page-bytes", 0, "target text bytes per result page")
	raw := fs.Bool("json", false, "write JSON")
	schema := fs.Bool("tool-schema", false, "print the model function declaration")
	ver := fs.Bool("version", false, "print version")
	cacheDir := fs.String("cache", "", "private cache directory")
	stats := fs.Bool("stats", false, "report cache hits to stderr")
	req := request{Defines: map[string]bool{}}
	fs.StringVar(&req.Program, "program", "", "literal BSD Makefile PROG")
	fs.StringVar(&req.Top, "top", "", "enclosing top module for locate")
	fs.StringVar(&req.Primitive, "primitive", "", "Vivado REF_NAME of the terminal pin's parent for locate")
	fs.IntVar(&req.Limit, "limit", 0, "ranked result limit")
	fs.IntVar(&req.Depth, "depth", 0, "impact depth")
	fs.Func("D", "defined flag or identifier alias", func(v string) error {
		name, value, has := strings.Cut(v, "=")
		if has && (!simpleName(name) || value != "0" && value != "1" && !simpleName(value)) {
			return errors.New("expected NAME or NAME=identifier, NAME=0 or NAME=1")
		}
		req.Defines[name] = true
		delete(req.Values, name)
		if has {
			if req.Values == nil {
				req.Values = map[string]string{}
			}
			req.Values[name] = value
		}
		return nil
	})
	fs.Func("U", "undefined flag", func(v string) error { req.Defines[v] = false; delete(req.Values, v); return nil })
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
	if *schema {
		_, err := out.Write(toolSchema)
		return err
	}
	if *ver {
		_, err := fmt.Fprintln(out, "sbgraph", version)
		return err
	}
	req.Action = fs.Arg(0)
	if *offset < 0 || *offset > 1000000000 || *pageBytes < 0 || (*raw && *pageBytes > 0) || (req.Action == "flow" && *offset >= maxFlowSites) || (req.Action != "flow" && !pageable(req.Action) && (*offset != 0 || *pageBytes != 0)) {
		return errors.New("invalid pagination for this action")
	}
	req.Offset, req.pageBytes = *offset, *pageBytes
	if pageable(req.Action) && req.Limit == 0 && (*pageBytes > 0 || *offset > 0) && req.Action != "search" && req.Action != "explore" && req.Action != "context" {
		req.Limit = 50
	}
	req.Symbol = fs.Arg(1)
	if req.Top != "" && req.Action != "locate" {
		return errors.New("-top applies to locate")
	}
	if req.Primitive != "" && req.Action != "locate" {
		return errors.New("-primitive applies to locate")
	}
	if req.Limit < 0 || req.Limit > 50 {
		return errors.New("limit must be between 1 and 50")
	}
	if req.Depth < 0 || req.Depth > 12 {
		return errors.New("depth must be 1 to 12")
	}
	switch req.Action {
	case "locate":
		if fs.NArg() != 2 || req.Symbol == "" {
			return errors.New(usage)
		}
	case "instances":
		if fs.NArg() > 2 || len(req.Symbol) > 1024 {
			return errors.New(usage)
		}
	case "macros":
		req.Symbol = strings.TrimPrefix(req.Symbol, "`")
		if fs.NArg() > 2 || (fs.NArg() == 2 && !simpleName(req.Symbol)) {
			return errors.New("expected a macro name")
		}
		// Uses must come from the current text, not compressed graph facts.
		*cacheDir = ""
	case "affected", "context":
		if fs.NArg() < 2 {
			return errors.New(usage)
		}
		sep := " "
		if req.Action == "affected" {
			sep = ","
		}
		req.Symbol = strings.Join(fs.Args()[1:], sep)
		if req.Symbol == "" || len(req.Symbol) > 2048 {
			return errors.New(usage)
		}
	case "references", "implementations":
		if fs.NArg() != 2 || req.Symbol == "" || len(req.Symbol) > 256 {
			return errors.New(usage)
		}
		if req.Action == "references" {
			*cacheDir = ""
		}
	case "outline":
		if fs.NArg() > 2 || fs.NArg() == 2 && (req.Symbol == "" || filepath.Base(req.Symbol) != req.Symbol || !filepath.IsLocal(req.Symbol) || req.Symbol == "." || req.Symbol == ".git") {
			return errors.New("outline takes one file name under -root")
		}
	case "dependencies", "cycles", "unresolved":
		if fs.NArg() != 1 {
			return errors.New(usage)
		}
	case "search", "explore", "query", "callers", "callees", "impact", "flow":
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
	capFiles := 32768
	if *bounded {
		capFiles = maxFiles
	}
	var paths []string
	if req.Action == "outline" && req.Symbol != "" {
		if req.Program != "" {
			return errors.New("program requires a directory")
		}
		info, e := dir.Lstat(req.Symbol)
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return errors.New("outline requires a regular file")
		}
		if supported(req.Symbol) || outlineOnly(strings.ToLower(filepath.Ext(req.Symbol))) {
			paths = []string{req.Symbol}
		}
		req.Symbol = ""
	} else {
		paths, err = sources(dir, capFiles, req.Action == "outline", &req)
	}
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		if req.Action == "outline" && !*raw {
			_, err := fmt.Fprintln(out, "No supported source files. Use a text or binary reader for other formats.")
			return err
		}
		return errors.New("no supported files")
	}
	if req.Program != "" {
		paths, err = selectProgram(dir, paths, &req)
		if err != nil {
			return err
		}
	}
	var g graph
	if !*bounded && *cacheDir == "" && (req.Action == "query" || req.Action == "search") {
		g, err = definitions(dir, paths, req)
		if err != nil {
			return err
		}
	} else {
		// The bounded profile also enforces the stream output ceiling.
		cache, err := loadSnapshot(*cacheDir, *root, req)
		if err != nil {
			return err
		}
		g, err = directoryGraph(dir, paths, req, cache, *bounded)
		if err != nil {
			return err
		}
		if *bounded {
			// Retain the stream output ceiling without encoding source into a pipe.
			b, err := json.Marshal(g)
			if err != nil {
				return err
			}
			if len(b) > 4<<20 {
				return exceeded("output_json_bytes", len(b), 4<<20)
			}
		}
		if cache != nil {
			if err := cache.save(); err != nil {
				return err
			}
			if *stats {
				fmt.Fprintf(os.Stderr, "reused %d, parsed %d, compressed %d bytes\n", cache.hits, cache.misses, cache.used)
			}
		}
	}
	if req.Action == "explore" || req.Action == "context" {
		for i, m := range g.Matches {
			n := m.Definition
			data, err := readSource(dir, paths[n.File], maxBytes, 0)
			if err != nil {
				return err
			}
			lines := bytes.Split(data, []byte("\n"))
			var b strings.Builder
			for j := n.Line; j <= n.End && j <= len(lines); j++ {
				if j < 1 {
					return errors.New("invalid line")
				}
				if j-n.Line >= 48 || b.Len() > 3200 {
					b.WriteString("[truncated]\n")
					break
				}
				fmt.Fprintf(&b, "%d %.400s\n", j, lines[j-1])
			}
			g.Matches[i].Source = b.String()
		}
	}
	if req.Program != "" {
		g.Program = req.Program
		g.EffectiveFlags = req.profileFlags
		if !*raw {
			flags := strings.Join(req.profileFlags, ", ")
			if flags == "" {
				flags = "none"
			}
			if len(flags) > 512 {
				flags = flags[:512] + "..."
			}
			fmt.Fprintf(out, "Program %s (literal Makefile, effective flags %s)\n", req.Program, flags)
		}
	}
	if req.Action == "flow" {
		g.Flow = g.Flow[min(*offset, len(g.Flow)):]
		if *pageBytes > 0 {
			return flowPage(out, paths, &g, *offset, *pageBytes)
		}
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
	case ".c", ".h", ".go", ".js", ".jsx", ".mjs", ".cjs", ".cu", ".cuh", ".metal", ".cpp", ".cc", ".cxx", ".c++", ".hpp", ".hh", ".hxx", ".h++", ".ipp", ".tpp", ".inl", ".py", ".pyw", ".pyi", ".rb", ".rake", ".gemspec", ".pl", ".pm", ".t", ".psgi", ".ads", ".adb", ".ada", ".f", ".for", ".ftn", ".f77", ".f90", ".f95", ".f03", ".f08", ".f18", ".java", ".s", ".asm", ".nasm", ".masm", ".gas", ".inc", ".sx":
		return true
	}
	return false
}
func sources(root *os.Root, capFiles int, outline bool, r *request) ([]string, error) {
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
			return nil, exceeded("directory_entries", visited, 50000).at(path, 0)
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
			} else if r.Program != "" && e.Name() == "Makefile" && e.Type().IsRegular() {
				r.manifests = append(r.manifests, path)
			} else if e.Type().IsRegular() && (supported(name) || outline && outlineOnly(strings.ToLower(filepath.Ext(name)))) {
				paths = append(paths, name)
				if len(paths) > capFiles {
					return nil, exceeded("source_files", len(paths), capFiles).at(name, 0)
				}
			}
		}
	}
	slices.Sort(paths)
	return paths, nil
}
func readSource(root *os.Root, path string, remaining, total int) ([]byte, error) {
	limit := min(remaining, maxBytes)
	over := func(size int64) error {
		if size > maxBytes {
			return (&limitError{ID: "file_bytes", Observed: size, Limit: maxBytes}).at(path, 0)
		}
		return exceeded("source_bytes", total-remaining+int(size), total).at(path, 0)
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular source file: %q", path)
	}
	if info.Size() > int64(limit) {
		return nil, over(info.Size())
	}
	// Size is only a hint. Continue through EOF to catch concurrent growth.
	var buf bytes.Buffer
	buf.Grow(int(info.Size()) + bytes.MinRead)
	_, err = buf.ReadFrom(io.LimitReader(f, int64(limit)+1))
	data := buf.Bytes()
	if len(data) > limit {
		return nil, over(int64(len(data)))
	}
	return data, err
}

// Page by whole rows. Include at least one row so the caller can advance.
func flowPage(out io.Writer, paths []string, g *graph, offset, budget int) error {
	if len(g.Skipped)+len(g.Excluded) > 0 {
		fmt.Fprintf(out, "Skipped %d malformed files, excluded %d by build flags.\n", len(g.Skipped), len(g.Excluded))
	}
	if g.Clipped {
		fmt.Fprintf(out, "[flow truncated at %d sites]\n", maxFlowSites)
	}
	if len(g.Flow) == 0 {
		fmt.Fprintln(out, "No matching flow sites at this offset.")
		return nil
	}
	for i, s := range g.Flow {
		row := flowRow(paths, s)
		if i > 0 && len(row) > budget {
			_, err := fmt.Fprintf(out, "[More flow rows. Repeat with offset=%d]\n", offset+i)
			return err
		}
		if _, err := io.WriteString(out, row); err != nil {
			return err
		}
		budget -= len(row)
	}
	return nil
}

func flowRow(paths []string, s flowSite) string {
	return fmt.Sprintf("%s:%d %s %s [%s]\n", paths[s.File], s.Line, s.Scope, s.Name, s.Kind)
}

func render(out io.Writer, root *os.Root, paths []string, g *graph, r request) error {
	if r.pageBytes > 0 && len(g.Skipped)+len(g.Excluded) > 0 {
		fmt.Fprintf(out, "Skipped %d malformed files, excluded %d by build flags.\n", len(g.Skipped), len(g.Excluded))
	} else {
		for _, i := range g.Skipped {
			fmt.Fprintln(out, "Skipped malformed source", paths[i])
		}
		for _, i := range g.Excluded {
			fmt.Fprintln(out, "Excluded by build flags", paths[i])
		}
	}
	if len(g.programs.unknown) > 0 {
		flags := g.programs.unknown
		fmt.Fprintf(out, "Unspecified Makefile flags (%.512s): both branches considered. Select NAME or !NAME (CLI -D or -U).\n", strings.Join(flags[:min(len(flags), 8)], ", "))
	}
	if g.Unresolved > 0 && r.Action != "search" && r.Action != "query" && r.Action != "outline" {
		fmt.Fprintf(out, "Whole graph: %d unresolved (%d unresolved macro sites, %d unbound callbacks, %d other)\n", g.Unresolved, g.unexpanded, g.missingBindings, g.Unresolved-g.unexpanded-g.missingBindings)
	}
	label := func(n node) string {
		name := n.Name
		if n.Owner != "" {
			name = n.Owner + "." + name
		}
		return fmt.Sprintf("%s:%d %s", paths[n.File], n.Line, name)
	}
	found := false
	flush := func() {}
	if pageable(r.Action) {
		if r.pageBytes > 0 {
			page := &textPage{dst: out, start: r.Offset, budget: r.pageBytes}
			out = page
			flush = page.flush
			defer page.finish(g.NextOffset, g.Total)
		} else if g.NextOffset > 0 {
			defer fmt.Fprintf(out, "[More results. Repeat with offset=%d (%d recorded)]\n", g.NextOffset, g.Total)
		}
	}
	switch r.Action {
	case "locate":
		p := g.Location
		fmt.Fprintf(out, "Path %s\n", p.Path)
		if p.Prefix != "" {
			fmt.Fprintf(out, "Unmatched prefix %s\n", p.Prefix)
		}
		if p.Matched != "" {
			fmt.Fprintf(out, "Matched hierarchy %s\n", p.Matched)
		}
		if p.Tail != "" {
			fmt.Fprintf(out, "Remaining %s\n", p.Tail)
		}
		if p.Pin != "" {
			fmt.Fprintf(out, "Pin %s\n", p.Pin)
		}
		if p.Opaque {
			fmt.Fprintln(out, "Synthesized cell (no RTL signal inferred)")
		}
		if p.ScopeRecovered {
			fmt.Fprintln(out, "Recovered named block scope")
		}
		if p.SitesRecovered {
			fmt.Fprintln(out, "Recovered source site or boundary")
		}
		if p.Inferred {
			fmt.Fprintln(out, "Inferred FSM state candidate (bit mapping unknown)")
		}
		if p.Ambiguous {
			fmt.Fprintln(out, "Ambiguous source candidates")
		}
		for _, s := range g.Instances {
			found = true
			printInstance(out, paths, s)
		}
		for _, s := range g.Flow {
			found = true
			fmt.Fprintf(out, "%s:%d %s.%s [candidate %s]\n", paths[s.File], s.Line, s.Scope, s.Name, s.Kind)
		}
		if g.Clipped {
			fmt.Fprintln(out, "[additional candidates omitted]")
		}
	case "instances":
		for _, s := range g.Instances {
			flush()
			found = true
			printInstance(out, paths, s)
		}
	case "macros":
		for _, s := range g.Macros {
			flush()
			found = true
			fmt.Fprintf(out, "%s:%d:%d %s %s", paths[s.File], s.Line, s.Column, s.Kind, s.Name)
			if s.Body != "" {
				fmt.Fprintf(out, " %s", s.Body)
			}
			if s.Conditional && (s.Origin == nil || s.Origin.Status != "conditional") {
				fmt.Fprint(out, " [conditional]")
			}
			if s.Origin != nil {
				if s.Target != "" {
					fmt.Fprintf(out, " -> %s", s.Target)
				}
				fmt.Fprintf(out, " [%s", s.Origin.Status)
				if s.Origin.File >= 0 {
					fmt.Fprintf(out, " %s:%d", paths[s.Origin.File], s.Origin.Line)
				} else if s.Origin.Status == "resolved" {
					fmt.Fprint(out, " build flag")
				}
				fmt.Fprint(out, "]")
			}
			fmt.Fprintln(out)
		}

	case "references", "implementations", "cycles", "affected", "unresolved":
		for _, row := range g.Findings {
			flush()
			found = true
			if row.File >= 0 {
				fmt.Fprint(out, paths[row.File])
				if row.Line > 0 {
					fmt.Fprintf(out, ":%d", row.Line)
				}
			}
			fmt.Fprintf(out, " [%s] %s\n", row.Kind, row.Detail)
		}

	case "search", "explore", "context":
		for _, m := range g.Matches {
			flush()
			found = true
			fmt.Fprintf(out, "%s [rank %d]\n", label(m.Definition), m.Score)
			fmt.Fprint(out, m.Source)
			for _, group := range [][][]hop{m.Incoming, m.Outgoing} {
				for _, route := range group {
					fmt.Fprint(out, label(route[0].From))
					for _, h := range route {
						fmt.Fprintf(out, " --%d [%s]--> %s", h.Line, h.Evidence, label(h.To))
					}
					fmt.Fprintln(out)
				}
			}
		}

		if g.Clipped {
			fmt.Fprintln(out, "[additional paths omitted]")
		}
	case "dependencies":
		for _, e := range g.Dependencies {
			flush()
			fmt.Fprintln(out, paths[e[0]], "->", paths[e[1]])
			found = true
		}
	case "flow":
		for _, s := range g.Flow {
			io.WriteString(out, flowRow(paths, s))
			found = true
		}
		if g.Clipped {
			fmt.Fprintf(out, "[flow truncated at %d sites]\n", maxFlowSites)
		}
	case "outline":
		return renderOutline(out, root, paths, g, label)
	case "query":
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
					data, err := readSource(root, paths[n.File], maxBytes, 0)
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
			flush()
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
