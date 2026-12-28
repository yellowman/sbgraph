package main

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type endpoint struct {
	Path                            string
	Top, Pin, Prefix, Matched, Tail string   `json:",omitempty"`
	Indexed, Ambiguous, Inferred    bool     `json:",omitempty"`
	Opaque                          bool     `json:",omitempty"`
	ScopeRecovered                  bool     `json:",omitempty"`
	SitesRecovered                  bool     `json:",omitempty"`
	Primitive                       string   `json:",omitempty"`
	Signals                         []string `json:",omitempty"`
	raw, parts                      []string
	signalIndex                     int
	signalClipped                   bool
	registerBase, fsmSignal         string
	generated                       []string
	recovered                       map[int]bool
}

var indexSuffix = regexp.MustCompile(`(\[[0-9]+\])+$`)
var pinName = regexp.MustCompile(`^(C|CE|D|Q|R|S|CLR|PRE|CLK|RST|SET|EN|WE|I[0-9]*|O|DI|DO|EN_[AB]|CLKARDCLK|CLKBWRCLK)$`)

// Vivado RAMB36E2 ports. Only bus pins accept a bit select. A generic
// indexed identifier could just as easily be a generate scope or cell.
var ramPin = regexp.MustCompile(`^(?:(?:DINADIN|DINBDIN|DINPADINP|DINPBDINP|DOUTADOUT|DOUTBDOUT|DOUTPADOUTP|DOUTPBDOUTP|ADDRARDADDR|ADDRBWRADDR|WEA|WEBWE)(?:\[[0-9]+\])?|` +
	`ADDRENA|ADDRENB|ENARDEN|ENBWREN|REGCEAREGCE|REGCEB|RSTRAMARSTRAM|RSTRAMB|RSTREGARSTREG|RSTREGB)$`)

// These short port names can also be instance arrays. Require a matching
// primitive cell spelling immediately before the final component.
var lutRAMCell = regexp.MustCompile(`^RAM[A-H](?:_D1)?$`)
var lutRAMAddress = regexp.MustCompile(`^[RW]?ADR[0-4]$`)

func endpointPin(cell, pin string) bool {
	if lutRAMAddress.MatchString(pin) && lutRAMCell.MatchString(cell) {
		return true
	}
	if primitive := vivadoPrimitive(cell); primitive != "" {
		return vivadoPin(primitive, pin)
	}
	return pinName.MatchString(pin) || ramPin.MatchString(pin)
}

// Decorations belong to the synthesized terminal cell, never an instance
// or generate label. Keep the cell verbatim for the hierarchy join.
const replicaSuffix = `(?:_rep(?:__[0-9]+)?|_replica(?:_[0-9]+)?)`

var decoratedRegister = regexp.MustCompile(`^([A-Za-z_][A-Za-z_0-9$]*)_reg(?:\[(?:[0-9]+|[A-Za-z_][A-Za-z_0-9$]*)\])+` + replicaSuffix + `?$`)
var packedMember = regexp.MustCompile(`\[([A-Za-z_][A-Za-z_0-9$]*)\]`)

var logicCell = regexp.MustCompile(`^([A-Za-z_][A-Za-z_0-9$]*)(?:\[(?:[0-9]+|-[1-9][0-9]*|[A-Za-z_][A-Za-z_0-9$]*)\])+` +
	`(?:(?:_rep(?:__[0-9]+)?|_INST_[0-9]+)?_i_[0-9]+(?:__[0-9]+)?|_INST_[0-9]+)$`)
var negativeCell = regexp.MustCompile(`^([A-Za-z_][A-Za-z_0-9$]*)\[-[1-9][0-9]*\]$`)

func opaqueCell(cell string) bool {
	if match := logicCell.FindStringSubmatch(cell); match != nil {
		return simpleName(match[1])
	}
	match := negativeCell.FindStringSubmatch(cell)
	return match != nil && simpleName(match[1]) && !strings.HasSuffix(match[1], "_reg")
}

var fsmRegister = regexp.MustCompile(`^FSM_sequential_([A-Za-z_][A-Za-z_0-9$]*)_reg` + replicaSuffix + `?$`)

var regSuffix = regexp.MustCompile(`_reg(?:` + replicaSuffix + `|_(?:bram|uram)_[0-9]+)?$`)

func parseEndpoint(path, top string) (*endpoint, error) {
	return parseLocation(path, top, "")
}

func parseLocation(path, top, primitive string) (*endpoint, error) {
	if top != "" && !simpleName(top) {
		return nil, errors.New("invalid top module")
	}
	if len(path) > 4096 {
		return nil, errors.New("endpoint exceeds 4096 bytes")
	}
	p := &endpoint{Path: path, Top: top, Primitive: primitive}
	p.raw = strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '.' || r == '|' })
	if len(p.raw) == 0 || len(p.raw) > 128 {
		return nil, errors.New("expected a hierarchy path with 1 to 128 components")
	}
	// Files are scanned before instance types are joined. Collect the
	// possible register's sites now, but leave the whole path for locate.
	p.signalIndex = len(p.raw) - 1
	if primitive != "" && primitivePorts[primitive] == nil {
		return nil, errors.New("unsupported Vivado primitive type")
	}
	if primitive != "" && p.signalIndex == 0 {
		return nil, errors.New("expected a parent cell and a terminal pin for -primitive")
	}
	if last := p.signalIndex; last > 0 {
		if primitive != "" && vivadoPin(primitive, p.raw[last]) ||
			primitive == "" && endpointPin(p.raw[last-1], p.raw[last]) {
			p.signalIndex--
		}
	}
	cellIndex := p.signalIndex
	if primitive != "" {
		cellIndex = len(p.raw) - 2
	}
	for i, s := range p.raw {
		name := indexSuffix.ReplaceAllString(s, "")
		if !simpleName(name) {
			if i == cellIndex {
				if match := decoratedRegister.FindStringSubmatch(s); match != nil && simpleName(match[1]) {
					p.Indexed = true
					p.registerBase = match[1]
					p.parts = append(p.parts, s)
					continue
				}
				if opaqueCell(s) {
					p.Indexed, p.Opaque = true, true
					p.parts = append(p.parts, s)
					continue
				}
			}
			return nil, errors.New("expected numeric indices outside the terminal register, and valid field, bit or replica suffixes on it")
		}
		p.Indexed = p.Indexed || i <= cellIndex && name != s
		p.parts = append(p.parts, name)
	}
	terminal := p.parts[cellIndex]
	if p.registerBase != "" {
		terminal = p.registerBase + "_reg"
	}
	if match := fsmRegister.FindStringSubmatch(terminal); match != nil {
		p.fsmSignal = match[1]
	}
	if cellIndex > 0 && !p.Opaque {
		p.generated = []string{}
	}
	return p, nil
}

func (g *graph) generateScopes(blocks []generateBlock) []string {
	scopes := make([]string, len(g.Flow))
	var stack []generateBlock
	for index, offset := range g.flowOffsets {
		for len(stack) > 0 && stack[len(stack)-1].End <= offset {
			stack = stack[:len(stack)-1]
		}
		for len(blocks) > 0 && blocks[0].Start <= offset {
			if blocks[0].End > offset {
				stack = append(stack, blocks[0])
			}
			blocks = blocks[1:]
		}
		if len(stack) > 0 {
			scopes[index] = stack[len(stack)-1].Scope
		}
	}
	return scopes
}

// The register spelling is a hypothesis. Keep only source declarations
// and writes, and restrict these to the selected child after the join.
func (g *graph) endpointSignals(i int, f file, r request, source *graph) error {
	ext := strings.ToLower(filepath.Ext(f.Path))
	p := g.Location
	if extensions[ext] != verilogLang || p.Opaque || p.Primitive != "" && p.signalIndex == len(p.raw)-1 {
		return nil
	}
	name := p.parts[p.signalIndex]
	base := regSuffix.ReplaceAllString(name, "")
	if p.registerBase != "" {
		name, base = p.registerBase, p.registerBase
	}
	// Short state names like "st" appear in nearly every RTL file. Only
	// trace a hint where a declaration can start at an indexed offset.
	hint := ""
	if p.fsmSignal != "" {
		for _, off := range source.units[0].VerilogDecls {
			if off >= 0 && off < len(f.Text) && strings.HasPrefix(f.Text[off:], p.fsmSignal) {
				hint = p.fsmSignal
				break
			}
		}
	}
	if base == "" || hint == "" && !strings.Contains(f.Text, base) {
		return nil
	}
	var u unit
	text := u.preprocess(ext, f.Text, r)
	for _, symbol := range slices.Compact([]string{name, base, hint}) {
		if symbol == "" || !strings.Contains(text, symbol) {
			continue
		}
		part := graph{paths: g.paths}
		part.flowOffsets = []int{}
		if symbol == p.registerBase {
			for _, field := range packedMember.FindAllStringSubmatch(p.raw[p.signalIndex], -1) {
				part.flowFields = append(part.flowFields, field[1])
			}
		}
		if err := part.trace(i, text, symbol, source.Nodes, source.units[0].VerilogDecls); err != nil {
			return err
		}
		var scopes []string
		if p.generated != nil {
			scopes = part.generateScopes(source.units[0].GenerateBlocks)
		}
		p.signalClipped = p.signalClipped || part.Clipped
		for index, s := range part.Flow {
			if s.Name != symbol || (s.Kind != "declaration" && s.Kind != "write") {
				continue
			}
			if len(g.Flow) >= g.edgeLimit() {
				return exceeded("signal_candidates", len(g.Flow)+1, g.edgeLimit()).at(f.Path, s.Line)
			}
			if source.units[0].recoveredSite(part.flowOffsets[index]) {
				if p.recovered == nil {
					p.recovered = make(map[int]bool)
				}
				p.recovered[len(g.Flow)] = true
			}
			g.Flow = append(g.Flow, s)
			if scopes != nil {
				p.generated = append(p.generated, scopes[index])
			}
		}
	}
	return nil
}

// A group represents all equally long chains ending at a path position
// with one child type. Keep shared parents instead of enumerating paths.
type chainGroup struct {
	start   int
	choices []chainChoice
}
type chainChoice struct {
	site   int
	parent *chainGroup
}

func inBlock(scope, outer string) bool {
	return outer == "" || scope == outer || strings.HasPrefix(scope, outer+".")
}

func (g *graph) locate(m macroIndex) error {
	p := g.Location
	byName := map[string][]int{}
	for i, s := range g.Instances {
		byName[s.Name] = append(byName[s.Name], i)
	}
	layers := make([]map[string]*chainGroup, len(p.parts)+1)
	start, end, budget := 0, 0, g.edgeLimit()*4
	last := len(p.raw) - 1
	pinCandidate := p.signalIndex < last || p.Primitive != "" || last > 0 && vivadoPrimitive(p.raw[last-1]) != ""
	for i, name := range p.parts {
		// A terminal spelling such as CE must extend the resolved parent.
		// Do not let a disconnected child elsewhere win a suffix tie.
		possiblePin := i == last && pinCandidate
		parentStart, parentEnd := start, end
		layer := map[string]*chainGroup{}
		layers[i+1] = layer
		for _, j := range byName[name] {
			budget--
			if budget < 0 {
				return exceeded("hierarchy_comparisons", g.edgeLimit()*4-budget, g.edgeLimit()*4).at(g.paths[g.Instances[j].File], g.Instances[j].NameLine)
			}
			s := g.Instances[j]
			from := i
			if s.Scope != "" {
				scope := strings.Split(s.Scope, ".")
				from -= len(scope)
				if from < 0 || !slices.Equal(scope, p.parts[from:i]) {
					continue
				}
			}
			parent := layers[from][s.Owner]
			if strings.HasPrefix(s.Owner, "`") {
				parent = nil
			}
			if parent != nil {
				from = parent.start
			} else {
				if from == 1 && p.parts[0] == s.Owner {
					from = 0
				}
				if p.Top != "" && (from != 0 || p.Top != s.Owner) {
					continue
				}
			}
			if possiblePin {
				if from != 0 && (parent == nil || i+1-from <= parentEnd-parentStart) {
					continue
				}
				// An explicit module or generate scope at the root can
				// also spell a previously matched instance (u/CE).
				if parent == nil && parentEnd > 0 && parentStart == 0 {
					p.Ambiguous = true
				}
				// A recovered terminal or an unresolved type is evidence to
				// report, but is insufficient to overrule a pin on its own.
				if s.Recovered || strings.HasPrefix(s.Type, "`") || strings.HasPrefix(s.Owner, "`") {
					p.Ambiguous = true
					continue
				}
			}
			group := layer[s.Type]
			if group == nil || from < group.start {
				group = &chainGroup{start: from}
				layer[s.Type] = group
			}
			if group.start != from {
				continue
			}
			group.choices = append(group.choices, chainChoice{j, parent})
			// Prefer the longest contiguous type-checked chain, then the
			// nearest endpoint. Keep the unmatched parts visible.
			if i+1-from >= end-start {
				start, end = from, i+1
			}
		}
		if possiblePin && end == i+1 {
			// A child may exist in only one of two equally good parents.
			// Choosing the longer chain must not erase that ambiguity.
			owners := 0
			for _, group := range layers[parentEnd] {
				if group.start == parentStart {
					owners++
				}
			}
			p.Ambiguous = p.Ambiguous || owners > 1 || p.Primitive != ""
		}
	}
	limit := len(p.parts)
	if end == limit {
		p.Indexed = p.Indexed || p.raw[last] != p.parts[last]
	} else if p.signalIndex < last {
		limit--
		p.Pin = p.raw[last]
	}
	terminals := map[string]bool{}
	seen := map[*chainGroup]bool{}
	var chain []instanceSite
	var visit func(*chainGroup)
	visit = func(group *chainGroup) {
		if group == nil || seen[group] {
			return
		}
		seen[group] = true
		p.Ambiguous = p.Ambiguous || len(group.choices) > 1
		for _, c := range group.choices {
			visit(c.parent)
			s := g.Instances[c.site]
			p.Ambiguous = p.Ambiguous || strings.HasPrefix(s.Owner, "`") || strings.HasPrefix(s.Type, "`")
			chain = append(chain, s)
		}
	}
	// Visit the terminal alternatives in input order.
	for i, s := range g.Instances {
		group := layers[end][s.Type]
		if group != nil && group.start == start && group.choices[0].site == i {
			terminals[s.Type] = true
			visit(group)
		}
	}
	p.Ambiguous = p.Ambiguous || len(terminals) > 1
	p.Prefix = strings.Join(p.raw[:start], "/")
	p.Matched = strings.Join(p.raw[start:end], "/")
	p.Tail = strings.Join(p.raw[end:limit], "/")
	g.Instances = chain
	if end == limit {
		// An instance consumes the last component. No provisional signal
		// or truncation from its parent belongs to this result.
		g.Flow = nil
		return nil
	}
	var visible, writes map[flowSite]string
	var shadowed map[int]bool
	var labels map[flowSite]generateBlock
	var strict bool
	if end+1 < limit && p.generated != nil {
		tail := strings.Join(p.parts[end:limit-1], ".")
		strict = p.Pin == "" && p.registerBase == "" && !regSuffix.MatchString(p.parts[limit-1]) &&
			(vivadoPrimitive(p.raw[limit-2]) != "" || regSuffix.MatchString(p.parts[limit-2]))
		labels = make(map[flowSite]generateBlock)
		for file, unit := range g.units {
			for _, block := range unit.GenerateBlocks {
				if block.Scope == tail || end == 0 && block.Owner+"."+block.Scope == tail {
					labels[flowSite{File: file, Scope: block.Owner}] = block
				}
			}
		}
		visible = make(map[flowSite]string)
		writes = make(map[flowSite]string)
		shadowed = make(map[int]bool)
		declarations := make(map[flowSite]map[string]bool)
		for index, site := range g.Flow {
			label := labels[flowSite{File: site.File, Scope: site.Scope}].Scope
			if site.Kind != "declaration" || label == "" {
				continue
			}
			signal := flowSite{File: site.File, Scope: site.Scope, Name: site.Name}
			local := p.generated[index]
			if declarations[signal] == nil {
				declarations[signal] = make(map[string]bool)
			}
			declarations[signal][local] = true
			if prior, ok := visible[signal]; inBlock(label, local) && (!ok || len(local) > len(prior)) {
				visible[signal] = local
			}
		}
		for index, site := range g.Flow {
			label := labels[flowSite{File: site.File, Scope: site.Scope}].Scope
			local := p.generated[index]
			if site.Kind != "write" || label == "" || !inBlock(local, label) {
				continue
			}
			signal := flowSite{File: site.File, Scope: site.Scope, Name: site.Name}
			for local != label {
				if declarations[signal][local] {
					shadowed[index] = true
					break
				}
				local = local[:strings.LastIndexByte(local, '.')]
			}
			if !shadowed[index] {
				writes[signal] = label
			}
		}
	}
	g.Clipped = g.Clipped || p.signalClipped
	// Hold FSM hints apart until every ordinary match has been considered.
	// A missing intermediate instance must not shift the search to its parent.
	allowHint := p.fsmSignal != "" && !p.Ambiguous && !g.Clipped &&
		(end > 0 && end == limit-1 || end == 0 && (p.Top != "" || limit == 2))
	const maxCandidates = 400
	var signals, hints []flowSite
	declarations := make(map[string]bool)
	for index, s := range g.Flow {
		block := labels[flowSite{File: s.File, Scope: s.Scope}]
		if labels != nil {
			local := p.generated[index]
			if block.Scope == "" {
				if strict || local != "" && !(end == 0 && limit == 2 && p.parts[0] == s.Scope) {
					continue
				}
			} else {
				signal := flowSite{File: s.File, Scope: s.Scope, Name: s.Name}
				owner, found := visible[signal]
				if s.Kind == "declaration" && (!found || local != owner || local != block.Scope && writes[signal] != block.Scope) {
					continue
				}
				if s.Kind == "write" && (!inBlock(local, block.Scope) || shadowed[index]) {
					continue
				}
			}
		}
		scope, _ := m.resolve(s.File, s.Line, s.Scope, true, false)
		standalone := end == 0 && (p.Top == "" || scope == p.Top) && (block.Scope != "" || limit == 1 || limit == 2 && p.parts[0] == scope)
		if !terminals[scope] && !standalone {
			continue
		}
		p.ScopeRecovered = p.ScopeRecovered || block.Recovered
		p.SitesRecovered = p.SitesRecovered || p.recovered[index]
		s.Scope = scope
		if s.Name == p.fsmSignal {
			if allowHint && len(hints) <= maxCandidates {
				hints = append(hints, s)
			}
			continue
		}
		if !slices.Contains(p.Signals, s.Name) {
			p.Signals = append(p.Signals, s.Name)
		}
		if s.Kind == "declaration" {
			p.Ambiguous = p.Ambiguous || declarations[scope]
			declarations[scope] = true
		}
		if len(signals) >= maxCandidates {
			g.Clipped = true
			break
		}
		signals = append(signals, s)
	}
	if len(signals) == 0 && len(hints) > 0 && len(hints) <= maxCandidates && g.uniqueFSMState(hints) {
		p.Inferred = true
		p.Signals = []string{p.fsmSignal}
		signals = hints
	}
	p.Ambiguous = p.Ambiguous || len(p.Signals) > 1
	g.Flow = signals
	return nil
}

// Synthesis can recode the state. This identifies a possible source
// variable only, never a correspondence between individual state bits.
func (g *graph) uniqueFSMState(sites []flowSite) bool {
	first := sites[0]
	declarations, writes, modules := 0, 0, 0
	for _, s := range sites {
		if s.Scope != first.Scope || s.File != first.File {
			return false
		}
		if s.Kind == "declaration" {
			declarations++
		} else if s.Kind == "write" {
			writes++
		}
	}
	for _, n := range g.Nodes {
		if n.Kind == "module_declaration" && n.Name == first.Scope {
			if n.File != first.File {
				return false
			}
			modules++
		}
	}
	return modules == 1 && declarations == 1 && writes > 0
}
