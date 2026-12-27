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
	Signals                         []string `json:",omitempty"`
	raw, parts                      []string
	signalIndex                     int
	signalClipped                   bool
	registerBase, fsmSignal         string
}

var indexSuffix = regexp.MustCompile(`(\[[0-9]+\])+$`)
var pinName = regexp.MustCompile(`^(C|CE|D|Q|R|S|CLR|PRE|CLK|RST|SET|EN|WE|I[0-9]*|O|DI|DO|EN_[AB]|CLKARDCLK|CLKBWRCLK)$`)

// Vivado RAMB36E2 ports. Only bus pins accept a bit select. A generic
// indexed identifier could just as easily be a generate scope or cell.
var ramPin = regexp.MustCompile(`^(?:(?:DINADIN|DINBDIN|DINPADINP|DINPBDINP|DOUTADOUT|DOUTBDOUT|DOUTPADOUTP|DOUTPBDOUTP|ADDRARDADDR|ADDRBWRADDR|WEA|WEBWE)(?:\[[0-9]+\])?|` +
	`ADDRENA|ADDRENB|ENARDEN|ENBWREN|REGCEAREGCE|REGCEB|RSTRAMARSTRAM|RSTRAMB|RSTREGARSTREG|RSTREGB)$`)

// These short port names can also be instance arrays. Require a matching
// primitive cell spelling immediately before the final component.
var (
	lutRAMCell      = regexp.MustCompile(`^(?:RAM[A-H](?:_D1)?|RAM[DS]32)$`)
	lutRAMAddress   = regexp.MustCompile(`^[RW]?ADR[0-4]$`)
	ultraRAMCell    = regexp.MustCompile(`(?:_reg_uram_[0-9]+|^URAM288(?:_BASE)?)$`)
	ultraRAMAddress = regexp.MustCompile(`^ADDR_[AB](?:\[[0-9]+\])?$`)
	dspDataPin      = regexp.MustCompile(`^(?:CE[AB][12]|[AB]\[[0-9]+\])$`)
)

func endpointPin(cell, pin string) bool {
	return pinName.MatchString(pin) || ramPin.MatchString(pin) ||
		lutRAMAddress.MatchString(pin) && lutRAMCell.MatchString(cell) ||
		ultraRAMAddress.MatchString(pin) && ultraRAMCell.MatchString(cell) ||
		cell == "DSP_A_B_DATA_INST" && dspDataPin.MatchString(pin)
}

// Decorations belong to the synthesized terminal cell, never an instance
// or generate label. Keep the cell verbatim for the hierarchy join.
var decoratedRegister = regexp.MustCompile(`^([A-Za-z_][A-Za-z_0-9$]*)_reg(?:\[(?:[0-9]+|[A-Za-z_][A-Za-z_0-9$]*)\])+(?:_rep(?:__[0-9]+)?|_replica(?:_[0-9]+)?)?$`)

var fsmRegister = regexp.MustCompile(`^FSM_sequential_([A-Za-z_][A-Za-z_0-9$]*)_reg(?:_rep(?:__[0-9]+)?|_replica(?:_[0-9]+)?)?$`)

var regSuffix = regexp.MustCompile(`_reg(_rep__[0-9]+|_(bram|uram)_[0-9]+)?$`)

func parseEndpoint(path, top string) (*endpoint, error) {
	if len(path) > 4096 || top != "" && !simpleName(top) {
		return nil, errors.New("invalid endpoint or top module")
	}
	p := &endpoint{Path: path, Top: top}
	p.raw = strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '.' || r == '|' })
	if len(p.raw) == 0 || len(p.raw) > 128 {
		return nil, errors.New("expected a hierarchy path with 1 to 128 components")
	}
	// Files are scanned before instance types are joined. Collect the
	// possible register's sites now, but leave the whole path for locate.
	p.signalIndex = len(p.raw) - 1
	if last := p.signalIndex; last > 0 && endpointPin(p.raw[last-1], p.raw[last]) {
		p.signalIndex--
	}
	for i, s := range p.raw {
		name := indexSuffix.ReplaceAllString(s, "")
		if !simpleName(name) {
			if i == p.signalIndex {
				if match := decoratedRegister.FindStringSubmatch(s); match != nil && simpleName(match[1]) {
					p.Indexed = true
					p.registerBase = match[1]
					p.parts = append(p.parts, s)
					continue
				}
			}
			return nil, errors.New("expected numeric indices outside the terminal register, and valid field, bit or replica suffixes on it")
		}
		p.Indexed = p.Indexed || i <= p.signalIndex && name != s
		p.parts = append(p.parts, name)
	}
	terminal := p.parts[p.signalIndex]
	if p.registerBase != "" {
		terminal = p.registerBase + "_reg"
	}
	if match := fsmRegister.FindStringSubmatch(terminal); match != nil {
		p.fsmSignal = match[1]
	}
	return p, nil
}

// The register spelling is a hypothesis. Keep only source declarations
// and writes, and restrict these to the selected child after the join.
func (g *graph) endpointSignals(i int, f file, r request, source *graph) error {
	ext := strings.ToLower(filepath.Ext(f.Path))
	if extensions[ext] != verilogLang {
		return nil
	}
	p := g.Location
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
		if err := part.trace(i, text, symbol, source.Nodes, source.units[0].VerilogDecls); err != nil {
			return err
		}
		p.signalClipped = p.signalClipped || part.Clipped
		for _, s := range part.Flow {
			if s.Name != symbol || (s.Kind != "declaration" && s.Kind != "write") {
				continue
			}
			if len(g.Flow) >= g.edgeLimit() {
				return exceeded("signal_candidates", len(g.Flow)+1, g.edgeLimit()).at(f.Path, s.Line)
			}
			g.Flow = append(g.Flow, s)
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

func (g *graph) locate(m macroIndex) error {
	p := g.Location
	byName := map[string][]int{}
	for i, s := range g.Instances {
		byName[s.Name] = append(byName[s.Name], i)
	}
	layers := make([]map[string]*chainGroup, len(p.parts)+1)
	start, end, budget := 0, 0, g.edgeLimit()*4
	for i, name := range p.parts {
		// A terminal spelling such as CE must extend the resolved parent.
		// Do not let a disconnected child elsewhere win a suffix tie.
		possiblePin := i > p.signalIndex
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
			scopeStart := from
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
				if from != 0 && (parent == nil || scopeStart != parentEnd || from != parentStart) {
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
			p.Ambiguous = p.Ambiguous || owners > 1
		}
	}
	limit := len(p.parts)
	if p.signalIndex < limit-1 {
		if end == limit {
			p.Indexed = p.Indexed || p.raw[limit-1] != p.parts[limit-1]
		} else {
			limit--
			p.Pin = p.raw[limit]
		}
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
	g.Clipped = g.Clipped || p.signalClipped
	// Hold FSM hints apart until every ordinary match has been considered.
	// A missing intermediate instance must not shift the search to its parent.
	allowHint := p.fsmSignal != "" && !p.Ambiguous && !g.Clipped &&
		(end > 0 && end == limit-1 || end == 0 && (p.Top != "" || limit == 2))
	const maxCandidates = 400
	var signals, hints []flowSite
	for _, s := range g.Flow {
		scope, _ := m.resolve(s.File, s.Line, s.Scope, true, false)
		standalone := end == 0 && (p.Top == "" || scope == p.Top) && (limit == 1 || limit == 2 && p.parts[0] == scope)
		if !terminals[scope] && !standalone {
			continue
		}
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
