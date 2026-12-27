#!/usr/bin/env python3
"""Find candidate RTL declarations and writes for Vivado timing paths with sbgraph.

Run with --root rtl timing.rpt for a table or --root rtl --select all --json
timing.rpt for source locations, instance chains and the routed data nets.
"""

import argparse
import csv
import hashlib
import json
import re
import subprocess
import sys
import tempfile
from collections import Counter
from pathlib import Path


# The original pins remain in the report. Only adjust the final cell name
# for locate. Generate indices are significant to the person reading it.
def lookup_name(cell):
    field = re.search(r'_reg((?:\[\w+\])+)(?:_rep(?:lica)?(?:_{1,2}\d+)?)?$', cell)
    if field is None:
        return cell
    indices = field[1]
    if not re.fullmatch(r'(?:\[\d+\])+', indices):
        indices = ''  # A named packed field identifies at most its parent.
    return cell[:field.start(1)] + indices


def source_candidate(command, cell, hashes):
    """Run one sbgraph lookup and preserve file indices used by its JSON."""
    query = lookup_name(cell)
    result = {'query': query, 'status': 'unresolved'}
    if not query or '<hidden>' in query:
        return result

    proc = subprocess.run([*command, '--', 'locate', query], text=True, capture_output=True)
    if proc.returncode:
        if 'expected hierarchy names' in proc.stderr or 'expected a hierarchy path' in proc.stderr:
            result['status'] = 'unsupported'
            return result
        raise ValueError(f'sbgraph locate {query}: {proc.stderr.strip()}')

    try:
        graph = json.loads(proc.stdout)
        location = graph['Location']
        sites = graph.get('Flow', [])
        chain = graph.get('Instances', [])
        files = {i: graph['Paths'][int(i)] for i in graph.get('SourceSHA256', {})}
        for site in [*chain, *sites]:
            if str(site['File']) not in files:
                raise ValueError(f'unbound source site for {query}')
        declarations = sum(s['Kind'] == 'declaration' for s in sites)
        has_write = any(s['Kind'] == 'write' for s in sites)
    except (KeyError, IndexError, TypeError, json.JSONDecodeError) as exc:
        raise ValueError(f'incompatible sbgraph locate JSON for {query}: {exc}') from exc

    for i, path in files.items():
        digest = graph['SourceSHA256'][i]
        if hashes.setdefault(path, digest) != digest:
            raise ValueError(f'source changed between lookups: {path}')

    if graph.get('Clipped'):
        result['status'] = 'clipped'
    elif location.get('Ambiguous') or declarations > 1:
        result['status'] = 'ambiguous'
    elif sites:
        if not (declarations and has_write):
            result['status'] = 'partial'
        elif location.get('Inferred'):
            result['status'] = 'inferred FSM state (bit unknown)'
        else:
            result['status'] = 'candidate' if query == cell else 'normalized'
    result.update(location=location, files=files, instances=chain, sites=sites)
    return result


def trace(args):
    if not args.root.is_dir():
        raise ValueError(f'no source directory at {args.root}')
    reports = [select_paths(r, args.top, args.limit, args.select) for r in args.report]
    tops = {r['design'] for r in reports}
    if len(tops) != 1:
        raise ValueError('run reports for different top modules separately')
    try:
        version = subprocess.check_output([args.sbgraph, '-version'], text=True).strip()
    except FileNotFoundError as exc:
        raise ValueError('sbgraph is required. Install it or pass --sbgraph PATH') from exc

    # Cache the source index for this invocation only. Shared endpoints get
    # the same lookup regardless of how often they occur in the reports.
    command = [args.sbgraph, '-root', str(args.root), '-json', '-top', tops.pop(), *args.flags]
    hashes, cells = {}, {}
    with tempfile.TemporaryDirectory(prefix='vivado-locate-') as cache:
        for report in reports:
            for path in report['paths']:
                for cell in (path['source_cell'], path['destination_cell']):
                    if cell not in cells:
                        cells[cell] = source_candidate([*command, '-cache', cache], cell, hashes)
    for file, digest in hashes.items():
        if hashlib.sha256((args.root / file).read_bytes()).hexdigest() != digest:
            raise ValueError(f'source changed since lookup: {file}')
    return dict(tool=version, command=command, selection=args.select, source_sha256=hashes,
                reports=reports, cells=cells, lookup_counts=Counter(c['status'] for c in cells.values()))


# Read full timing paths, including the resource column. A clock tree can
# cross a region even when the data stays local.
NUMBER = r'[+-]?\d+(?:\.\d+)?'
SLACK = re.compile(rf'\s*Slack\s+\(([^)]+)\)\s*:\s*({NUMBER})\s*ns')
DESIGN = re.compile(r'\s*\|?\s*Design\s*:\s*([^\s|]+)')
NET = re.compile(rf'\s*net\s+\(fo=\s*(\d+),\s*routed\)\s+({NUMBER})\s+{NUMBER}\s+(\S+)\s*$')
CROSSING = re.compile(r'SLR Crossing\s*\[\s*(\d+)\s*->\s*(\d+)\s*\]')
RESOURCE = re.compile(r'\s{2,}([a-zA-Z_][\w.$<>:\[\]/-]*/[\w.$<>:\[\]-]+)(?:\s+\(IS_INVERTED\))?\s*$')


def cell_name(pin):
    return pin.rsplit('/', 1)[0]


def parse_path(slack, start, lines):
    """Parse one Slack block. No observed crossing requires both data endpoints."""
    row = dict(status=slack[1], slack_ns=float(slack[2]), report_line=start, resources=[])
    nets, route = [], []
    launched = captured = False
    consistent = True
    for number, text in enumerate(lines, start + 1):
        label, sep, value = text.strip().partition(':')
        if sep and label in ('Source', 'Destination', 'Path Group', 'Path Type') and value.strip():
            row[label.lower().replace(' ', '_')] = value.split()[0]
        elif label == 'Logic Levels':
            count = re.match(r'\s*(\d+)', value)
            if count:
                row['logic_levels'] = int(count[1])
                row['logic_level_detail'] = {k: int(v) for k, v in re.findall(r'(\w+)=(\d+)', value)}
        elif label == 'Data Path Delay':
            delays = re.findall(rf'({NUMBER})\s*ns', value)
            if len(delays) == 3:
                row['data_delay_ns'], row['logic_delay_ns'], row['route_delay_ns'] = map(float, delays)
        elif match := CROSSING.search(text):
            if launched and not captured:
                before, after = ('SLR' + n for n in match.groups())
                if not route:
                    route.append(before)
                consistent &= route[-1] == before
                route.append(after)
                if nets and number == nets[-1]['line'] + 1:
                    nets[-1]['crossing'] = f'{before}->{after}'
        elif match := NET.match(text):
            # The resource column also names hierarchical nets. Retain those
            # for hierarchy summaries, even when they belong to clock trees.
            if resource := RESOURCE.search(text):
                row['resources'].append(resource[1])
            if launched and not captured:
                nets.append(dict(line=number, fanout=int(match[1]), delay_ns=float(match[2]), name=match[3]))
        elif match := RESOURCE.search(text):
            pin = match[1]
            row['resources'].append(pin)
            source = row.get('source', '')
            if pin != source and cell_name(pin) == cell_name(source):
                launched = True
            if launched and pin == row.get('destination'):
                captured = True

    for end in ('source', 'destination'):
        row[end + '_cell'] = cell_name(row.get(end, ''))
    if captured and consistent:
        row.update(data_nets=nets, data_slr_traversal='->'.join(route) or 'NO_REPORTED_CROSSING',
                   data_slr_crossing_count=max(0, len(route) - 1),
                   data_slr_round_trip=len(set(route)) != len(route))
    else:
        row.update(data_nets=None, data_slr_traversal='UNKNOWN',
                   data_slr_crossing_count=None, data_slr_round_trip=None)
    return row


def read_report(file):
    """Hash the exact report bytes while buffering a single path at a time."""
    paths, block = [], []
    digest = hashlib.sha256()
    design = slack = None
    line = start = 0
    with file.open('rb') as stream:
        for line, raw in enumerate(stream, 1):
            digest.update(raw)
            text = raw.decode(errors='replace').rstrip('\r\n')
            if header := DESIGN.match(text):
                if design and design != header[1]:
                    raise ValueError(f'{file}: more than one design in report')
                design = header[1]
            if match := SLACK.match(text):
                if slack:
                    paths.append(parse_path(slack, start, block))
                slack, start, block = match, line, []
            elif slack:
                block.append(text)
    if slack:
        paths.append(parse_path(slack, start, block))
    return dict(paths=paths, design=design, line_count=line, sha256=digest.hexdigest())


def sink_kind(pin):
    name = pin.split('/')[-1].partition('[')[0]
    if name == 'CE':
        return 'clock enable'
    if name in {'R', 'S', 'CLR', 'PRE', 'SET', 'RST'} or name.startswith(('RSTRAM', 'RSTREG')):
        return 'reset/set'
    if name.startswith(('ADDR', 'WE', 'REGCE', 'EN_')) or name in {'ENARDEN', 'ENBWREN', 'ENA', 'ENB'}:
        return 'memory control'
    return 'D' if name == 'D' else 'other'


def select_paths(report, top, limit, selection='review'):
    data = read_report(report)
    design = data['design'] or top
    if not data['paths']:
        raise ValueError(f'{report}: no Vivado timing paths found')
    if not design:
        raise ValueError(f'{report}: specify --top when the Design header is missing')
    if top and top != design:
        raise ValueError(f'{report}: design {design} differs from top {top}')

    selected, unknown = [], []
    for rank, path in enumerate(data['paths'], 1):
        if path['data_slr_crossing_count'] is None:
            unknown.append(path['report_line'])
        # Negative values may be rounded to zero by the reporting tool.
        failed = path['status'] == 'VIOLATED' or path['slack_ns'] < 0
        crosses = bool(path['data_slr_crossing_count'])
        sink = sink_kind(path.get('destination', ''))
        keep = dict(review=failed or crosses, crossings=crosses, violations=failed,
                    controls=sink not in ('other', 'D'), all=True)
        if keep[selection]:
            path.pop('resources')
            path.pop('logic_level_detail', None)
            for key in ('path_group', 'path_type', 'logic_levels', 'logic_delay_ns',
                        'route_delay_ns', 'data_delay_ns', 'source', 'destination'):
                path.setdefault(key, None)
            path.update(rank=rank, sink=sink)
            selected.append(path)
    selected.sort(key=lambda p: p['slack_ns'])
    return dict(report=str(report), design=design, sha256=data['sha256'], path_count=len(data['paths']),
                unknown_traversal_lines=unknown, selected_count=len(selected), paths=selected[:limit])


def describe(cell):
    labels = [cell['status']]
    if any(i.get('Recovered') for i in cell.get('instances', [])):
        labels.append('(recovered hierarchy)')
    for index, name in cell.get('files', {}).items():
        sites = [s for s in cell['sites'] if str(s['File']) == index]
        if sites:
            def lines(kind):
                return ','.join(str(s['Line']) for s in sites if s['Kind'] == kind)
            labels.append(name + ':' + (lines('declaration') or '?'))
            if writes := lines('write'):
                labels.append('writes=' + writes)
    return ' '.join(labels)


def print_table(data):
    out = csv.writer(sys.stdout, delimiter='\t', lineterminator='\n')
    fields = ('line', 'fanout', 'delay_ns')
    out.writerow(('report', 'line', 'type', 'status', 'slack_ns', 'data_slrs', 'sink',
                  'crossing_net_lines', 'crossing_fanouts', 'crossing_net_ns',
                  'source', 'source_rtl', 'destination', 'destination_rtl'))
    for report in data['reports']:
        print(f"{report['report']}: showing {len(report['paths'])}/{report['selected_count']} selected "
              f"from {report['path_count']}, {len(report['unknown_traversal_lines'])} unknown traversals",
              file=sys.stderr)
        for path in report['paths']:
            crossings = [n for n in path['data_nets'] or [] if 'crossing' in n]
            row = [report['report'], path['report_line'], path['path_type'], path['status'],
                   path['slack_ns'], path['data_slr_traversal'], path['sink']]
            row.extend(','.join(str(n[k]) for n in crossings) for k in fields)
            for end in ('source', 'destination'):
                row.extend([path[end], describe(data['cells'][path[end + '_cell']])])
            out.writerow(row)


class BuildFlag(argparse.Action):
    """Keep repeated defines, undefines and include directories in command-line order."""
    def __call__(self, parser, args, value, option_string=None):
        args.flags = [*args.flags, option_string, value]


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('report', nargs='+', type=Path, help='Vivado full timing report')
    cli.add_argument('--root', type=Path, required=True, help='matching Verilog or SystemVerilog sources')
    cli.add_argument('--top', help='top module (default: report Design header)')
    cli.add_argument('--sbgraph', default='sbgraph', metavar='PATH', help='sbgraph executable')
    cli.add_argument('--select', choices=('review', 'violations', 'crossings', 'controls', 'all'),
                     default='review', help='review selects violations and data SLR crossings')
    cli.add_argument('--limit', type=int, help='lowest-slack selected paths per report')
    cli.add_argument('--json', action='store_true', help='include source hashes, instances and routed nets')
    cli.add_argument('-D', '-U', '-I', action=BuildFlag, dest='flags', default=[], metavar='VALUE',
                     help='pass build options to sbgraph in order')
    args = cli.parse_args()
    if args.limit is not None and args.limit < 1:
        cli.error('--limit must be positive')
    try:
        data = trace(args)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        cli.error(str(error))
    if args.json:
        print(json.dumps(data, indent=2))
    else:
        print_table(data)


if __name__ == '__main__':
    main()
