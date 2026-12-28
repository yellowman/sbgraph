#!/usr/bin/env python3
"""Compare two locate recordings against Vivado labels without guessing pin names."""

import argparse
import csv
import gzip
import json
import re
import sys
from collections import Counter, defaultdict
from contextlib import ExitStack
from pathlib import Path

from record_locate import digest, inventory, read_file

GROUPS = ('primitive_pins', 'module_ports', 'bare_cells')
STATES = ('ok', 'unrecognized', 'wrong_pin', 'stripped', 'altered', 'rejected')
LABELS = ['total', 'improved', 'regressed'] + [
    side + '_' + state for side in ('before', 'after') for state in STATES]


def group(row):
    if row['kind'] == 'cell':
        return 'bare_cells'
    return 'primitive_pins' if row['primitive'] == '1' else 'module_ports'


def components(path):
    # locate may render '.' or '|' as '/'. Never erase a numeric index.
    return [s for s in re.split(r'[/|.]', path) if s]


def classify(row, result):
    """A parse rejection is visible. A shortened bare cell is a silent error."""
    if 'rejected' in result:
        return 'rejected'
    loc = result['location']
    pin = loc.get('Pin', '')
    if row['kind'] == 'cell' and pin:
        return 'stripped'
    actual = components('/'.join(loc.get(k, '') for k in ('Prefix', 'Matched', 'Tail')))
    if not pin and actual != components(row['name']):
        return 'altered'
    if pin != row['ref_pin_name']:
        return 'wrong_pin' if pin else 'unrecognized'
    return 'ok' if actual == components(row['cell']) else 'altered'


def attribution(result):
    # Count one candidate per source file, module and signal. A candidate
    # can have several writes. Keep the exact sites as separate evidence.
    sites = {tuple(site) for site in result.get('sites', [])}
    signals = {(path, scope, name) for path, _, scope, name, _ in sites}
    loc = result.get('location', {})
    return dict(candidates=signals, sites=sites, signals=set(loc.get('Signals', [])),
                recovered_sites={tuple(site) for site in result.get('recovered', [])},
                opaque=bool(loc.get('Opaque')),
                scope_recovered=bool(loc.get('ScopeRecovered')),
                sites_recovered=bool(loc.get('SitesRecovered')),
                ambiguous=bool(loc.get('Ambiguous')), inferred=bool(loc.get('Inferred')),
                recovered=bool(result.get('recovered')), clipped=bool(result.get('clipped')))


def source_delta(counts, a, b):
    changes = {}
    counts['queries'] += 1
    for key, before in a.items():
        after = b[key]
        counts['before_' + key] += len(before) if isinstance(before, set) else int(before)
        counts['after_' + key] += len(after) if isinstance(after, set) else int(after)
        if isinstance(before, set):
            for direction, diff in [('lost', before - after), ('gained', after - before)]:
                field = direction + '_' + key
                counts[field] += len(diff)
                counts['queries_' + field] += bool(diff)
                if diff:
                    changes[field] = sorted(diff)
        else:
            counts[key + '_on'] += after and not before
            counts[key + '_off'] += before and not after
            if before != after:
                changes[key] = [before, after]
    return changes


def timing_endpoints(path, top):
    if not path:
        return set()
    names = set()
    with read_file(path, 'rt') as report:
        for line in report:
            design = re.match(r'\s*\|?\s*Design\s*:\s*([^\s|]+)', line)
            if design and design[1] != top:
                raise ValueError('timing report has a different top')
            end = re.match(r'\s*(?:Source|Destination):\s*(\S+)', line)
            if end:
                names.add(end[1])
    if not names:
        raise ValueError('no endpoints in timing report')
    return names


def next_record(stream, name):
    packet = json.loads(stream.readline())
    if not isinstance(packet, list) or len(packet) != 2 or packet[0] != name:
        raise ValueError(f'record does not match inventory at {name}')
    result = packet[1]
    if 'rejected' not in result and result['location']['Path'] != name:
        raise ValueError(f'locate path does not match {name}')
    return result


def restoration(row, before, after, old, new):
    """A bare suffix must be part of the verified chain, not merely left in Tail."""
    if row['kind'] != 'cell' or before != 'stripped' or after != 'ok':
        return False
    loc = new['location']
    parts = components(row['name'])
    if (not parts or loc.get('Prefix') or loc.get('Tail') or loc.get('Pin')
            or components(loc.get('Matched', '')) != parts
            or old['location'].get('Pin') != parts[-1]
            or bool(loc.get('Indexed')) != any('[' in part for part in parts)):
        return False
    # The hierarchy change does not authorize a change to the signal
    # identity, site, parser recovery, ambiguity or inference evidence.
    omit = {'Pin', 'Matched', 'Prefix', 'Tail', 'Indexed'}

    def evidence(result):
        return {**result, 'location': {k: v for k, v in result['location'].items() if k not in omit}}

    return evidence(old) == evidence(new)


def compare(objects, baseline, candidate, timing, output, expected=()):
    with ExitStack() as files:
        runs = [files.enter_context(gzip.open(p, 'rt', encoding='utf-8')) for p in (baseline, candidate)]
        a, b = [json.loads(f.readline()) for f in runs]
        if a['format'] != 1 or a['inventory'] != digest(objects):
            raise ValueError('wrong inventory or unsupported recording')
        for key in ('format', 'sources', 'top', 'flags', 'inventory'):
            if a[key] != b[key]:
                raise ValueError(f'incomparable recordings: {key} differs')
        if a.get('primitive_hints', []) != b.get('primitive_hints', []):
            raise ValueError('incomparable recordings: primitive hints differ')
        ends = timing_endpoints(timing, a['top'])
        unjoined = set(ends)
        output.mkdir(parents=True, exist_ok=False)
        decisions = files.enter_context(gzip.open(output / 'decisions.tsv.gz', 'wt', encoding='utf-8'))
        table = csv.writer(decisions, delimiter='\t', lineterminator='\n')
        table.writerow(['group', 'name', 'ref_name', 'suffix', 'timed', 'before', 'after',
                        'before_pin', 'after_pin'])
        changes = files.enter_context(gzip.open(output / 'attribution.jsonl.gz', 'wt', encoding='utf-8'))
        differences = files.enter_context(gzip.open(output / 'changes.jsonl.gz', 'wt', encoding='utf-8'))
        totals = {k: Counter(dict.fromkeys(LABELS, 0)) for k in GROUPS}
        timed = {k: Counter(dict.fromkeys(LABELS, 0)) for k in GROUPS[:2]}
        # Even a flattened design with no module ports has a full zero row.
        empty = Counter()
        source_delta(empty, attribution({}), attribution({}))
        rtl = {k: Counter(dict.fromkeys(empty, 0)) for k in GROUPS}
        unique = {k: (set(), set()) for k in GROUPS}
        skipped_parents = set()
        restored = set()
        unexpected = Counter()
        classes = defaultdict(Counter)
        count = 0
        for row in inventory(objects):
            count += 1
            name, kind = row['name'], group(row)
            old, new = [next_record(f, name) for f in runs]
            before, after = classify(row, old), classify(row, new)
            is_end = name in ends and row['kind'] == 'pin'
            suffix = row['ref_pin_name'] or row['name'].rsplit('/', 1)[-1]
            table.writerow([kind, name, row['ref_name'], suffix, int(is_end), before, after,
                            old.get('location', {}).get('Pin', ''), new.get('location', {}).get('Pin', '')])
            if is_end:
                unjoined.discard(name)
            buckets = [totals[kind]]
            if kind == 'bare_cells':
                if after == 'rejected':
                    skipped_parents.add(name)
            else:
                buckets.append(classes[kind, row['ref_name'], suffix])
            if is_end:
                buckets.append(timed[kind])
            for stats in buckets:
                stats['total'] += 1
                stats['before_' + before] += 1
                stats['after_' + after] += 1
                stats['improved'] += before != 'ok' and after == 'ok'
                stats['regressed'] += before == 'ok' and after != 'ok'
                if kind != 'bare_cells' and after == 'rejected' and row['cell'] in skipped_parents:
                    stats['after_parent_also_rejected'] += 1
            left, right = attribution(old), attribution(new)
            unique[kind][0].update(left['candidates'])
            unique[kind][1].update(right['candidates'])
            delta = source_delta(rtl[kind], left, right)
            if delta:
                print(json.dumps(dict(group=kind, name=name, cell=row['cell'], timed=is_end,
                                      before=before, after=after, **delta)), file=changes)
            if old != new:
                restored_child = restoration(row, before, after, old, new)
                print(json.dumps(dict(group=kind, name=name, timed=is_end, restored=restored_child,
                                      before=old, after=new), separators=(',', ':')), file=differences)
                if restored_child:
                    restored.add(name)
                else:
                    unexpected[kind] += 1
        for f in runs:
            if json.loads(f.readline()) != {'complete': count} or f.read(1):
                raise ValueError('incomplete or extra records')
    with (output / 'suffixes.tsv').open('w', encoding='utf-8', newline='') as out:
        labels = [*LABELS, 'after_parent_also_rejected']
        tsv = csv.writer(out, delimiter='\t', lineterminator='\n')
        tsv.writerow(['group', 'ref_name', 'ref_pin_name', *labels])
        for key, stats in sorted(classes.items()):
            tsv.writerow([*key, *(stats[k] for k in labels)])
    for kind, (left, right) in unique.items():
        rtl[kind].update(before_distinct=len(left), after_distinct=len(right),
                         lost_distinct=len(left - right), gained_distinct=len(right - left))
    report = dict(before=a, after=b, **totals, source_attribution=rtl,
                  restored=sorted(restored), missing_restorations=sorted(set(expected) - restored),
                  extra_restorations=sorted(restored - set(expected)), other_changes=unexpected,
                  timing=dict(unique=len(ends), unmatched=sorted(unjoined), **timed))
    if timing:
        report['timing']['sha256'] = digest(timing)
    (output / 'summary.json').write_text(json.dumps(report, indent=2, sort_keys=True) + '\n')
    return report


def failed(result, strict):
    # An existing hierarchy error is serious even when both runs agree.
    bare = result['bare_cells']
    if (bare['after_stripped'] or bare['after_altered'] or
            any(result[k]['regressed'] for k in GROUPS)):
        return True
    return strict and any(result[key] for key in (
        'missing_restorations', 'extra_restorations', 'other_changes'))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('objects', type=Path)
    p.add_argument('baseline', type=Path)
    p.add_argument('candidate', type=Path)
    p.add_argument('--timing', type=Path, help='optional full timing report from the same design')
    p.add_argument('--output', type=Path, required=True, help='new result directory')
    p.add_argument('--strict', action='store_true', help='require identical locate records')
    p.add_argument('--restore', type=Path, help='require only these bare cells to be restored, one per line')
    args = p.parse_args()
    try:
        expected = args.restore.read_text(encoding='utf-8').splitlines() if args.restore else []
        if args.restore and (not expected or '' in expected or len(set(expected)) != len(expected)):
            raise ValueError('expected a nonempty list of unique names to restore')
        result = compare(args.objects, args.baseline, args.candidate, args.timing, args.output, expected)
    except (OSError, EOFError, ValueError, TypeError, KeyError, IndexError, csv.Error) as exc:
        p.error(str(exc))
    for group_name in GROUPS:
        print(group_name, dict(result[group_name]))
    print('timing endpoints outside the pin inventory:', len(result['timing']['unmatched']))
    print('restored:', len(result['restored']), 'other changes:', dict(result['other_changes']))
    return int(failed(result, args.strict or args.restore is not None))


if __name__ == '__main__':
    sys.exit(main())
