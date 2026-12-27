package main

import (
	"bytes"
	"fmt"
	"io"
	"strings"
)

func pageable(action string) bool {
	switch action {
	case "cycles", "references", "implementations", "affected", "unresolved", "callers", "callees", "impact", "dependencies", "macros", "instances", "search", "context", "explore":
		return true
	}
	return false
}

// Skip rows while counting, without retaining preceding pages.
func (g *graph) take(r request, retained, defaultLimit int) bool {
	g.Total++
	if g.Total <= r.Offset {
		return false
	}
	limit := r.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > 0 && retained >= limit {
		g.Clipped = true
		g.NextOffset = r.Offset + retained
		return false
	}
	return true
}

// Text pages stop between logical results, including multi-line context hits.
type textPage struct {
	dst                        io.Writer
	row                        bytes.Buffer
	budget, used, start, count int
	stopped                    bool
}

func (p *textPage) Write(b []byte) (int, error) {
	if p.stopped {
		return len(b), nil
	}
	return p.row.Write(b)
}
func (p *textPage) flush() {
	if p.stopped || p.row.Len() == 0 {
		return
	}
	if p.used+p.row.Len() > p.budget && p.count > 0 {
		p.stopped = true
		return
	}
	if p.row.Len() > p.budget-p.used {
		fmt.Fprintln(p.dst, strings.ToValidUTF8(string(p.row.Bytes()[:max(0, p.budget-p.used)]), "")+" [row truncated]")
		p.used = p.budget
	} else {
		p.used += p.row.Len()
		p.dst.Write(p.row.Bytes())
	}
	p.count++
	p.row.Reset()
}
func (p *textPage) finish(next, total int) {
	p.flush()
	if p.stopped {
		next = p.start + p.count
	}
	if next > 0 {
		fmt.Fprintf(p.dst, "[More results. Repeat with offset=%d (%d recorded)]\n", next, total)
	}
}

func (g *graph) unresolvedSite(c callSite, reason string) {
	g.Unresolved++
	if g.diagnostics == nil {
		return
	}
	n := g.Nodes[c.from]
	name := c.name
	if strings.HasPrefix(name, "@cb:") {
		parts := strings.Split(name, ":")
		if len(parts) == 4 && parts[3] != "" {
			name = fmt.Sprintf("%s argument %d", parts[2], []rune(parts[3])[0]-'a'+1)
		}
	}
	g.report(*g.diagnostics, n.File, c.line, reason, n.Name+" -> "+name)
}

func window[T any](g *graph, r request, rows []T) []T {
	g.Total = len(rows)
	rows = rows[min(len(rows), r.Offset):]
	if r.Limit > 0 && len(rows) > r.Limit {
		g.NextOffset = r.Offset + r.Limit
		g.Clipped = true
		rows = rows[:r.Limit]
	}
	return rows
}
