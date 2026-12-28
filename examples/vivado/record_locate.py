#!/usr/bin/env python3
"""Run sbgraph locate on intact Vivado names and record comparable evidence."""

import argparse
import csv
import gzip
import hashlib
import itertools
import json
import shutil
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

# Only explicit syntax diagnostics are evidence that a name was rejected.
# A bad flag, tool failure or resource limit invalidates the run.
REJECTIONS = (
    'expected hierarchy names with optional numeric indices',
    'expected numeric indices outside the terminal register, and valid field, bit or replica suffixes on it',
    'expected a hierarchy path with 1 to 128 components',
)
COLUMNS = 'kind name cell ref_name primitive ref_pin_name direction'.split()


def read_file(path, mode):
    return (gzip.open if path.suffix == '.gz' else open)(path, mode)


def digest(path):
    with read_file(path, 'rb') as source:
        h = hashlib.sha256()
        for block in iter(lambda: source.read(1024 * 1024), b''):
            h.update(block)
    return h.hexdigest()


def sources(root):
    return {p.relative_to(root).as_posix(): digest(p) for p in sorted(root.rglob('*'))
            if p.is_file() and p.suffix.lower() in {'.v', '.vh', '.sv', '.svh', '.inc'}}


def inventory(path):
    """Retain separate cell and pin records, including cells with no pins."""
    with read_file(path, 'rt') as f:
        reader = csv.DictReader(f, delimiter='\t', quoting=csv.QUOTE_NONE)
        if reader.fieldnames != COLUMNS:
            raise ValueError('expected export_objects.tcl columns')
        seen = set()
        parents = {}
        for row in reader:
            name, cell = row['name'], row['cell']
            ref, primitive = row['ref_name'], row['primitive']
            key = row['kind'], name
            if (None in row or None in row.values() or not name or not ref or key in seen
                    or primitive not in ('0', '1')):
                raise ValueError(f'invalid or duplicate object at line {reader.line_num}')
            seen.add(key)
            if row['kind'] == 'cell':
                if name != cell or row['ref_pin_name'] or row['direction']:
                    raise ValueError(f'invalid cell: {name}')
                parents[cell] = ref, primitive
            elif row['kind'] == 'pin':
                if (not row['ref_pin_name'] or not row['direction'] or
                        parents.get(cell) != (ref, primitive) or name != cell + '/' + row['ref_pin_name']):
                    raise ValueError(f'pin inconsistent with Vivado parent: {name}')
            else:
                raise ValueError(f'unknown object kind at line {reader.line_num}')
            yield row
        if not parents or len(seen) == len(parents):
            raise ValueError('an inventory needs cells and pins')


def lookup(command, name):
    # Deliberately do not remove even a familiar /D or /CE. The same spelling
    # can be a true cell name when Vivado returns it through get_cells.
    proc = subprocess.run([*command, '--', 'locate', name], text=True, capture_output=True)
    if proc.returncode:
        message = proc.stderr.strip().removeprefix('sbgraph: ')
        if proc.returncode == 2 and not proc.stdout.strip() and message in REJECTIONS:
            return {'rejected': message}
        raise ValueError(f'locate {name}: {message} (exit {proc.returncode})')
    graph = json.loads(proc.stdout)
    loc = graph['Location']
    if loc['Path'] != name:
        raise ValueError(f'locate returned a different path for {name}')
    # A file number has no meaning outside one response.
    paths = graph['Paths']
    sites = sorted([paths[s['File']], s['Line'], s['Scope'], s['Name'], s['Kind']]
                   for s in graph.get('Flow', []))
    recovered = sorted([paths[i['File']], i['NameLine'], i['Owner'], i.get('Scope', ''),
                        i['Name'], i['Type']]
                       for i in graph.get('Instances', []) if i.get('Recovered'))
    return dict(location=loc, sites=sites, recovered=recovered, clipped=bool(graph.get('Clipped')))


def lookup_object(command, row, primitives):
    if row['kind'] == 'pin' and row['primitive'] == '1' and row['ref_name'] in primitives:
        command = [*command, '-primitive', row['ref_name']]
    return lookup(command, row['name'])


def record(args):
    binary = shutil.which(args.sbgraph)
    if not binary:
        raise ValueError(f'sbgraph executable not found: {args.sbgraph}')
    exe = Path(binary).resolve()
    manifest = dict(format=1, top=args.top, flags=args.flags, inventory=digest(args.objects),
                    cached=not args.no_cache, primitive_hints=sorted(set(args.hint_primitive)),
                    sources=sources(args.root), binary=digest(exe),
                    version=subprocess.check_output([str(exe), '-version'], text=True).strip())
    if not manifest['sources']:
        raise ValueError('no Verilog or SystemVerilog sources')
    # Avoid concurrent cache creation on the first object. Each run has a private index.
    with tempfile.TemporaryDirectory() as cache, ThreadPoolExecutor(args.jobs) as pool:
        command = [str(exe), '-json', '-root', str(args.root), '-top', args.top, *args.flags]
        if not args.no_cache:
            command += ['-cache', cache]
        with args.output.open('xb') as target, gzip.open(target, 'wt', encoding='utf-8') as out:
            print(json.dumps(manifest), file=out)
            rows = inventory(args.objects)
            count = 0
            while batch := list(itertools.islice(rows, 512 if count else 1)):
                results = pool.map(lambda item: lookup_object(command, item, manifest['primitive_hints']), batch)
                for row, result in zip(batch, results):
                    print(json.dumps([row['name'], result], separators=(',', ':')), file=out)
                    count += 1
                if count % 8192 == 1:
                    print(f"{manifest['version']} {args.top}: {count} objects", file=sys.stderr, flush=True)
            if (sources(args.root) != manifest['sources'] or digest(exe) != manifest['binary']
                    or digest(args.objects) != manifest['inventory']):
                raise ValueError('inputs changed during recording')
            print(json.dumps({'complete': count}), file=out)
    print(f"{manifest['version']} {args.top}: {count} objects recorded")


class BuildFlag(argparse.Action):
    def __call__(self, parser, args, value, option_string=None):
        args.flags = [*args.flags, option_string, value]


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('objects', type=Path)
    p.add_argument('--root', type=Path, required=True)
    p.add_argument('--top', required=True)
    p.add_argument('--output', type=Path, required=True, help='new gzip-compressed JSON lines file')
    p.add_argument('--sbgraph', default='sbgraph')
    p.add_argument('--jobs', type=int, default=1)
    p.add_argument('--no-cache', action='store_true', help='run each lookup without a disk index')
    p.add_argument('--hint-primitive', action='append', default=[], metavar='REF_NAME',
                   help='supply this parent type for matching primitive pins only; repeat for other types')
    p.add_argument('-D', '-U', '-I', action=BuildFlag, dest='flags', default=[], metavar='VALUE')
    args = p.parse_args()
    try:
        record(args)
    except (OSError, EOFError, ValueError, KeyError, IndexError, TypeError, csv.Error, subprocess.CalledProcessError) as exc:
        p.error(str(exc))


if __name__ == '__main__':
    main()
