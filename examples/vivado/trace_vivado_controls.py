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


ENDPOINT_ERRORS = (
    'expected numeric indices outside the terminal register, and valid field, bit or replica suffixes on it',
    'expected a hierarchy path with 1 to 128 components',
    'expected hierarchy names with optional numeric indices',
    'endpoint exceeds 4096 bytes',
)


def source_candidate(command, query, hashes):
    """Run one sbgraph lookup and preserve file indices used by its JSON."""
    result = {'query': query, 'status': 'unresolved'}
    if not query or '<hidden>' in query:
        result.update(status='unsupported', reason='missing or hidden endpoint')
        return result

    proc = subprocess.run([*command, '--', 'locate', query], text=True, capture_output=True)
    if proc.returncode:
        message = proc.stderr.strip().removeprefix('sbgraph: ')
        if proc.returncode == 2 and not proc.stdout.strip() and message in ENDPOINT_ERRORS:
            result.update(status='unsupported', reason=message)
            return result
        raise ValueError(f'sbgraph locate {query}: {proc.stderr.strip()}')

    try:
        graph = json.loads(proc.stdout)
        location = graph['Location']
        if location['Path'] != query:
            raise ValueError(f'sbgraph returned a different endpoint for {query}')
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

    if location.get('Pin'):
        result.update(status='unsupported', reason='locate stripped part of the reported cell')
        return result
    if graph.get('Clipped'):
        result['status'] = 'clipped'
    elif location.get('Opaque'):
        result['status'] = 'synthesized cell (no RTL signal inferred)'
    elif location.get('Ambiguous') or declarations > 1:
        result['status'] = 'ambiguous'
    elif sites:
        if not (declarations and has_write):
            result['status'] = 'partial'
        elif location.get('Inferred'):
            result['status'] = 'inferred FSM state (bit unknown)'
        else:
            result['status'] = 'candidate'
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
                    if cell is not None and cell not in cells:
                        cells[cell] = source_candidate([*command, '-cache', cache], cell, hashes)
    for file, digest in hashes.items():
        if hashlib.sha256((args.root / file).read_bytes()).hexdigest() != digest:
            raise ValueError(f'source changed since lookup: {file}')
    return dict(tool=version, command=command, selection=args.select, source_sha256=hashes,
                reports=reports, cells=cells, lookup_counts=Counter(c['status'] for c in cells.values()))


# Read full timing paths, including the resource column. A clock tree can
# cross a region even when the data stays local.
NUMBER = r'[+-]?\d+(?:\.\d+)?'
BLOCK = re.compile(r'\s*Slack\b(?=\s*(?:[:(]|$|[-+]?(?:\d|inf\b)|(?:MET|VIOLATED)\b))')
SLACK = re.compile(rf'\s*Slack\s+\((MET|VIOLATED)\)\s*:\s*({NUMBER})\s*ns\b')
DESIGN = re.compile(r'\s*\|?\s*Design\s*:\s*([^\s|]+)')
NET = re.compile(rf'\s*net\s+\(fo=\s*(\d+),\s*routed\)\s+({NUMBER})\s+{NUMBER}\s+(\S+)\s*$')
CROSSING = re.compile(r'SLR Crossing\s*\[\s*(\d+)\s*->\s*(\d+)\s*\]')
RESOURCE = re.compile(r'\s{2,}([a-zA-Z_][\w.$<>:\[\]/-]*/[\w.$<>:\[\]-]+)(?:\s+\(IS_INVERTED\))?\s*$')
CELL_TYPE = re.compile(r'\s*\((?:rising|falling) edge-triggered cell (\w+) clocked by\b')
SITE = r'(?:(?:Routing|Placement)\s+)?(?:\w+_X\d+Y\d+\s+)?'
RESOURCE_TYPE = re.compile(rf'{SITE}([A-Z][A-Z0-9_]*)\s+(?:{NUMBER}\s+{NUMBER}\s+)?[rf]')
WRAPPED_TYPE = re.compile(rf'{SITE}([A-Z][A-Z0-9_]*)\s+[rf]\s+pblock_\S+')
ARC_TYPE = re.compile(rf'{SITE}([A-Z][A-Z0-9_]*)\s+\(Prop_[^)]+\)')


def resource_type(prefix, previous):
    if not prefix:
        match = WRAPPED_TYPE.fullmatch(previous)
    elif re.fullmatch(rf'{NUMBER}\s+{NUMBER}\s+[rf]', prefix):
        match = ARC_TYPE.fullmatch(previous)
    else:
        match = RESOURCE_TYPE.fullmatch(prefix)
    return match[1] if match else None


def cell_name(pin):
    if '<hidden>' in pin:
        return pin
    return pin.rpartition('/')[0] or None


def parse_path(slack, start, lines):
    """Parse one Slack block. No observed crossing requires both data endpoints."""
    row = dict(status=slack[1], slack_ns=float(slack[2]), report_line=start, resources=[])
    nets, route = [], []
    launched = captured = False
    consistent = True
    for number, text in enumerate(lines, start + 1):
        label, sep, value = text.strip().partition(':')
        if sep and label in ('Source', 'Destination', 'Path Group', 'Path Type') and value.strip():
            field, *rest = value.split(maxsplit=1)
            row[label.lower().replace(' ', '_')] = field
            if label in ('Source', 'Destination'):
                annotation = rest[0] if rest else ''
                if not annotation and number - start < len(lines):
                    annotation = lines[number - start]
                if cell := CELL_TYPE.match(annotation):
                    row[label.lower() + '_primitive'] = cell[1]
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
            for end in ('source', 'destination'):
                if pin == row.get(end) and end + '_primitive' not in row:
                    previous = lines[number - start - 2].strip() if number > start + 1 else ''
                    if primitive := resource_type(text[:match.start(1)].strip(), previous):
                        row[end + '_primitive'] = primitive
            source = row.get('source', '')
            if pin != source and cell_name(source) and cell_name(pin) == cell_name(source):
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
    paths, block, skipped = [], [], []
    digest = hashlib.sha256()
    design = None
    line = start = 0

    def finish():
        if not block:
            return
        header = block[0].strip()
        slack = SLACK.match(header)
        ends = {'Source': [], 'Destination': []}
        for text in block[1:]:
            label, sep, value = text.strip().partition(':')
            if sep and label in ends:
                ends[label].append(value.strip())
        reason = None
        if not slack:
            reason = 'nonfinite' if re.fullmatch(r'Slack\s*:\s*[-+]?inf', header, re.I) else 'unsupported slack'
        elif any(len(values) != 1 or not values[0] for values in ends.values()):
            reason = 'missing or repeated endpoint'
        if reason:
            skipped.append(dict(report_line=start, header=header, reason=reason,
                                sources=ends['Source'], destinations=ends['Destination']))
        else:
            paths.append(parse_path(slack, start, block[1:]))

    with file.open('rb') as stream:
        for line, raw in enumerate(stream, 1):
            digest.update(raw)
            text = raw.decode(errors='replace').rstrip('\r\n')
            if header := DESIGN.match(text):
                if design and design != header[1]:
                    raise ValueError(f'{file}: more than one design in report')
                design = header[1]
            if BLOCK.match(text):
                finish()
                start, block = line, [text]
            elif block:
                block.append(text)
    finish()
    return dict(paths=paths, skipped_blocks=skipped, design=design, line_count=line, sha256=digest.hexdigest())


DSP_CONTROLS = {
    'DSP_A_B_DATA': {'CEA1', 'CEA2', 'CEB1', 'CEB2', 'RSTA', 'RSTB'},
    'DSP_ALU': {'CEALUMODE', 'CECARRYIN', 'CECTRL', 'CEM', 'RSTALLCARRYIN', 'RSTALUMODE', 'RSTCTRL'},
    'DSP_C_DATA': {'CEC', 'RSTC'},
    'DSP_M_DATA': {'CEM', 'RSTM'},
    'DSP_OUTPUT': {'CEP', 'RSTP'},
    'DSP_PREADD_DATA': {'CEAD', 'CED', 'CEINMODE', 'RSTD', 'RSTINMODE'},
}
DSP_CONTROLS['DSP48E2'] = set.union(*DSP_CONTROLS.values())
FLOP_RESET = {'FDRE': 'R', 'FDSE': 'S', 'FDCE': 'CLR', 'FDPE': 'PRE'}
BRAM_WIDTHS = {
    'RAMB18E2': {'ADDRARDADDR': 14, 'ADDRBWRADDR': 14, 'WEA': 2, 'WEBWE': 4},
    'RAMB36E2': {'ADDRARDADDR': 15, 'ADDRBWRADDR': 15, 'WEA': 4, 'WEBWE': 8},
}
DSP_INPUTS = {
    'DSP_A_B_DATA': {'A': 30, 'B': 18, 'ACIN': 30, 'BCIN': 18},
    'DSP_C_DATA': {'C': 48},
    'DSP_OUTPUT': {'ALU_OUT': 48},
    'DSP_PREADD_DATA': {'DIN': 27},
}
DSP_INPUTS['DSP48E2'] = {**DSP_INPUTS['DSP_A_B_DATA'], **DSP_INPUTS['DSP_C_DATA']}
PCIE_CONTROLS = re.compile(
    r'MAXIS(?:CQ|RC)TREADY\[(?:[0-9]|1[0-9]|2[01])\]|SAXIS(?:CC|RQ)TREADY\[[0-3]\]|'
    r'(?:MAXIS(?:CQ|RC)|SAXIS(?:CC|RQ))TVALID|CFGEXTREADDATAVALID|'
    r'PIPE[RT]X(?:0[0-9]|1[0-5])(?:DATAVALID|ELECIDLE)')
PCIE_PIPE_LANE = re.compile(r'PIPE([RT]X)(?:0[0-9]|1[0-5])([A-Z]+)')
PCIE_DATA = {
    'MAXISCQTDATA': 256, 'MAXISRCTDATA': 256, 'SAXISCCTDATA': 256, 'SAXISRQTDATA': 256,
    'MIRXCOMPLETIONRAMREADDATA0': 144, 'MIRXCOMPLETIONRAMREADDATA1': 144,
    'PIPETX00DATA': 32, 'PIPERX00DATA': 32,
}
PCIE_METADATA = {
    'MAXISCQTUSER': 88, 'MAXISRCTUSER': 75, 'SAXISCCTUSER': 33, 'SAXISRQTUSER': 62,
    'PIPETX00EQCOEFF': 18, 'PIPERX00EQLPNEWTXCOEFFORPRESET': 18,
}


def sink_kind(pin, primitive=None):
    if not pin or '<hidden>' in pin:
        return 'unknown'
    if cell_name(pin) is None:
        return 'port'
    terminal = pin.rsplit('/', 1)[-1]
    lane = re.fullmatch(r'([A-Z][A-Z_0-9]*)\[([0-9]{1,3})\]', terminal)
    if primitive in FLOP_RESET:
        return {'D': 'D', 'CE': 'clock enable', FLOP_RESET[primitive]: 'reset/set'}.get(terminal, 'other')
    if primitive == 'BUFG_GT':
        return {'CE': 'clock enable', 'CLR': 'reset/set'}.get(terminal, 'other')
    if primitive in DSP_CONTROLS:
        if lane and int(lane[2]) < DSP_INPUTS.get(primitive, {}).get(lane[1], 0):
            return 'DSP data'
        if primitive == 'DSP48E2' and re.fullmatch(r'D\[(?:[0-9]|1[0-9]|2[0-6])\]', terminal):
            return 'D'
        if terminal not in DSP_CONTROLS[primitive]:
            return 'other'
        return 'clock enable' if terminal.startswith('CE') else 'reset/set'
    if primitive == 'PCIE40E4':
        if lane:
            name = lane[1]
            if pipe := PCIE_PIPE_LANE.fullmatch(name):
                name = f'PIPE{pipe[1]}00{pipe[2]}'
            if int(lane[2]) < PCIE_DATA.get(name, 0):
                return 'interface data'
            if int(lane[2]) < PCIE_METADATA.get(name, 0):
                return 'interface metadata'
        return 'interface control' if PCIE_CONTROLS.fullmatch(terminal) else 'other'
    if primitive in ('GTYE4_CHANNEL', 'GTYE4_COMMON'):
        if lane and lane[1] == 'DRPADDR' and int(lane[2]) < (10 if primitive == 'GTYE4_CHANNEL' else 16):
            return 'interface address'
        if lane and lane[1] in ('DRPDI', 'DRPDO') and int(lane[2]) < 16:
            return 'interface data'
        if primitive == 'GTYE4_CHANNEL' and terminal in ('CPLLRESET', 'DRPRST'):
            return 'reset/set'
        if primitive == 'GTYE4_COMMON' and terminal in ('QPLL0RESET', 'QPLL1RESET'):
            return 'reset/set'
        return 'interface control' if terminal in ('DRPEN', 'DRPWE', 'DRPRDY') else 'other'
    if primitive in BRAM_WIDTHS:
        if terminal in {'RSTRAMARSTRAM', 'RSTRAMB', 'RSTREGARSTREG', 'RSTREGB'}:
            return 'reset/set'
        if terminal in {'ADDRENA', 'ADDRENB', 'REGCEAREGCE', 'REGCEB', 'ENARDEN', 'ENBWREN'}:
            return 'memory control'
        if lane and int(lane[2]) < BRAM_WIDTHS[primitive].get(lane[1], 0):
            return 'memory control'
        width = 16 if primitive == 'RAMB18E2' else 32
        if lane and lane[1] in ('DINADIN', 'DINBDIN') and int(lane[2]) < width:
            return 'memory data'
        if lane and lane[1] in ('DINPADINP', 'DINPBDINP') and int(lane[2]) < width // 8:
            return 'memory data'
        return 'other'
    if primitive in ('RAMD32', 'RAMS32', 'RAMD64E', 'RAM64M', 'RAM64M8'):
        inputs = {'RAM64M': r'DI[A-D]', 'RAM64M8': r'DI[A-H]'}
        if re.fullmatch(inputs.get(primitive, 'I'), terminal):
            return 'memory data'
        addresses = {
            'RAMD32': r'[RW]ADR[0-4]', 'RAMS32': r'ADR[0-4]', 'RAMD64E': r'RADR[0-5]|WADR[0-7]',
            'RAM64M': r'ADDR[A-D]\[[0-5]\]', 'RAM64M8': r'ADDR[A-H]\[[0-5]\]',
        }
        return 'memory control' if terminal == 'WE' or re.fullmatch(addresses[primitive], terminal) else 'other'
    if primitive in ('URAM288', 'URAM288_BASE'):
        if lane and lane[1] in ('DIN_A', 'DIN_B') and int(lane[2]) < 72:
            return 'memory data'
        if re.fullmatch(r'ADDR_[AB](?:\[(?:[0-9]|1[0-9]|2[0-2])\])?|BWE_[AB]\[[0-8]\]|(?:EN|RDB_WR)_[AB]', terminal):
            return 'memory control'
        if re.fullmatch(r'OREG_(?:ECC_)?CE_[AB]', terminal):
            return 'clock enable'
        if terminal in ('RST_A', 'RST_B'):
            return 'reset/set'
        return 'other'
    if primitive == 'RXTX_BITSLICE':
        if re.fullmatch(r'D\[[0-7]\]', terminal):
            return 'D'
        if terminal == 'FIFO_RD_EN':
            return 'memory control'
        if terminal in ('T', 'TBYTE_IN'):
            return 'interface control'
        if terminal in ('RX_CE', 'TX_CE'):
            return 'clock enable'
        if terminal in ('RX_RST', 'TX_RST', 'RX_RST_DLY', 'TX_RST_DLY'):
            return 'reset/set'
        return 'other'
    if primitive == 'BITSLICE_CONTROL':
        if terminal == 'RST':
            return 'reset/set'
        if re.fullmatch(r'TBYTE_IN\[[0-3]\]', terminal):
            return 'interface control'
        if re.fullmatch(r'PHY_(?:RDEN|(?:RD|WR)CS[01])\[[0-3]\]', terminal) or terminal == 'RIU_WR_EN':
            return 'memory control'
        return 'other'
    if primitive in ('PLLE4_ADV', 'MMCME4_ADV'):
        return 'reset/set' if terminal == 'RST' else 'other'
    if primitive == 'BSCANE2':
        return 'interface data' if terminal in ('TDI', 'TDO', 'INTERNAL_TDI') else 'other'
    if primitive in ('DSP_PREADD', 'DSP_MULTIPLIER') or re.fullmatch(r'LUT(?:[1-6]|6_2)', primitive or ''):
        return 'other'
    if terminal == 'CE':
        return 'clock enable'
    if terminal in {'R', 'S', 'CLR', 'PRE', 'SET', 'RST', 'RSTRAMARSTRAM', 'RSTRAMB', 'RSTREGARSTREG', 'RSTREGB'}:
        return 'reset/set'
    if terminal in {'ADDRENA', 'ADDRENB', 'REGCE', 'REGCEA', 'REGCEAREGCE', 'REGCEB',
                    'ENARDEN', 'ENBWREN', 'ENA', 'ENB', 'EN_A', 'EN_B'}:
        return 'memory control'
    if re.fullmatch(r'(?:ADDR(?:ARDADDR|BWRADDR|_?[A-H])?|WE(?:A|B|BWE)?)(?:\[[0-9]+\])?', terminal):
        return 'memory control'
    return 'D' if re.fullmatch(r'D(?:\[[0-9]+\])?', terminal) else 'other'


def select_paths(report, top, limit, selection='review'):
    data = read_report(report)
    design = data['design'] or top
    if not data['paths'] and not data['skipped_blocks']:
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
        sink = sink_kind(path.get('destination', ''), path.get('destination_primitive'))
        keep = dict(review=failed or crosses, crossings=crosses, violations=failed,
                    controls=sink in ('memory control', 'interface control', 'clock enable', 'reset/set'), all=True)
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
                skipped_blocks=data['skipped_blocks'],
                unknown_traversal_lines=unknown, selected_count=len(selected), paths=selected[:limit])


def describe(cell):
    labels = [cell['status']]
    if cell.get('reason'):
        labels.append('(' + cell['reason'] + ')')
    if any(i.get('Recovered') for i in cell.get('instances', [])):
        labels.append('(recovered hierarchy)')
    if cell.get('location', {}).get('ScopeRecovered'):
        labels.append('(recovered block scope)')
    if cell.get('location', {}).get('SitesRecovered'):
        labels.append('(recovered source site or boundary)')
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
        skipped = report['skipped_blocks']
        if skipped:
            counts = Counter(entry['reason'] for entry in skipped)
            print(f"{report['report']}: skipped {len(skipped)} blocks: {dict(counts)}; "
                  "see --json for lines and endpoints", file=sys.stderr)
        print(f"{report['report']}: showing {len(report['paths'])}/{report['selected_count']} selected "
              f"from {report['path_count']}, {len(report['unknown_traversal_lines'])} unknown traversals",
              file=sys.stderr)
        for path in report['paths']:
            crossings = [n for n in path['data_nets'] or [] if 'crossing' in n]
            row = [report['report'], path['report_line'], path['path_type'], path['status'],
                   path['slack_ns'], path['data_slr_traversal'], path['sink']]
            row.extend(','.join(str(n[k]) for n in crossings) for k in fields)
            for end in ('source', 'destination'):
                cell = path[end + '_cell']
                row.extend([path[end], 'port' if cell is None else describe(data['cells'][cell])])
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
