"""Regression checks for the comparator. No Vivado license is needed."""

import gzip
import json
import tempfile
import unittest
from collections import Counter
from pathlib import Path
from subprocess import CompletedProcess
from unittest.mock import patch

from compare_locate import attribution, classify, compare, failed, restoration, source_delta
from record_locate import COLUMNS, digest, inventory, lookup, lookup_object


class TestLocateComparison(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.objects = self.root / 'objects.tsv'
        # The same suffix WADR0 is legal in all three different roles.
        rows = [
            ['cell', 'a/WADR0', 'a/WADR0', 'child', '0', '', ''],
            ['pin', 'a/WADR0/WADR0', 'a/WADR0', 'child', '0', 'WADR0', 'IN'],
            ['cell', 'b/DP', 'b/DP', 'RAMD32', '1', '', ''],
            ['pin', 'b/DP/WADR0', 'b/DP', 'RAMD32', '1', 'WADR0', 'IN'],
        ]
        self.objects.write_text(''.join('\t'.join(row) + '\n' for row in [COLUMNS, *rows]))
        self.rows = list(inventory(self.objects))
        self.before = self.root / 'old.gz'
        self.after = self.root / 'new.gz'
        self.timing = self.root / 'timing.rpt'
        self.timing.write_text('| Design : top\n  Source: input_port\n  Destination: b/DP/WADR0\n')

    def write(self, path, pins=(), finish=True, **overrides):
        metadata = dict(format=1, top='top', flags=[], inventory=digest(self.objects),
                        binary='example', version='example', sources={'design.v': 'digest'})
        metadata.update(overrides)
        with gzip.open(path, 'wt') as stream:
            print(json.dumps(metadata), file=stream)
            for i, row in enumerate(self.rows):
                name = row['name']
                loc = {'Path': name, 'Tail': name}
                if i in pins:
                    loc['Tail'], loc['Pin'] = name.rsplit('/', 1)
                print(json.dumps([name, {'location': loc}]), file=stream)
            if finish:
                print(json.dumps({'complete': len(self.rows)}), file=stream)

    def run_pair(self):
        return compare(self.objects, self.before, self.after, self.timing, self.root / 'report')

    def test_false_strip_not_cancelled_by_pin_gain(self):
        self.write(self.before)
        self.write(self.after, pins=(0, 3))
        result = self.run_pair()
        self.assertEqual(result['bare_cells']['after_stripped'], 1)
        self.assertEqual(result['bare_cells']['regressed'], 1)
        self.assertEqual(result['primitive_pins']['improved'], 1)
        self.assertEqual(result['module_ports']['after_unrecognized'], 1)
        self.assertEqual(result['timing']['unmatched'], ['input_port'])
        self.assertEqual(result['timing']['primitive_pins']['after_ok'], 1)
        self.assertTrue(failed(result, False))

    def test_same_false_strip_in_both_runs_is_visible(self):
        self.write(self.before, (0,))
        self.write(self.after, (0,))
        result = self.run_pair()
        self.assertEqual(result['bare_cells']['regressed'], 0)
        self.assertEqual(result['bare_cells']['after_stripped'], 1)
        self.assertTrue(failed(result, False))

    def test_restoration_requires_the_child_and_unchanged_source_evidence(self):
        cell = self.rows[0]
        old = dict(location=dict(Matched='a', Pin='WADR0'))
        new = dict(location=dict(Matched='a/WADR0'))
        self.assertTrue(restoration(cell, 'stripped', 'ok', old, new))
        for result in (dict(location=dict(Matched='a', Tail='WADR0')),
                       dict(location=dict(Matched='a/WADR0', Inferred=True)),
                       dict(location=dict(Matched='a/WADR0', Indexed=True)),
                       dict(location=dict(Matched='a/WADR0', Ambiguous=True)),
                       dict(new, recovered=[['f.v', 4, 'a', '', 'WADR0', 'child']]),
                       dict(new, sites=[['f.v', 7, 'a', 'q', 'declaration']])):
            self.assertFalse(restoration(cell, 'stripped', 'ok', old, result))

    def test_strict_rejects_any_unexpected_change(self):
        self.write(self.before)
        self.write(self.after, (3,))
        result = self.run_pair()
        self.assertFalse(failed(result, False))
        self.assertTrue(failed(result, True))
        with gzip.open(self.root / 'report/changes.jsonl.gz', 'rt') as changes:
            change, = [json.loads(line) for line in changes]
        self.assertEqual(change['name'], 'b/DP/WADR0')
        self.assertFalse(change['restored'])
        self.assertEqual(change['after']['location']['Pin'], 'WADR0')

    def test_missing_and_extra_restorations_fail(self):
        self.write(self.before, pins=(0,))
        self.write(self.after)
        with gzip.open(self.after, 'rt') as stream:
            lines = stream.readlines()
        name = self.rows[0]['name']
        lines[1] = json.dumps([name, dict(location=dict(Path=name, Matched=name))]) + '\n'
        with gzip.open(self.after, 'wt') as stream:
            stream.writelines(lines)
        for i, (expected, error) in enumerate([([], True), ([name], False), ([name, 'missing'], True)]):
            r = compare(self.objects, self.before, self.after, self.timing, self.root / str(i), expected)
            self.assertEqual(r['restored'], [name])
            self.assertEqual(failed(r, True), error)

    def test_rejection_and_changed_index_are_not_missing_pins(self):
        row = dict(name='g[3]/x/Q', cell='g[3]/x', kind='pin', ref_pin_name='Q')
        answer = dict(location=dict(Matched='g[3]', Tail='x', Pin='Q'))
        self.assertEqual(classify(row, answer), 'ok')
        answer['location']['Matched'] = 'g[1]'
        self.assertEqual(classify(row, answer), 'altered')
        self.assertEqual(classify(row, {'rejected': 'bad name'}), 'rejected')

    def test_signal_churn_and_flags_survive_equal_totals(self):
        a = attribution(dict(location={'Ambiguous': True}, sites=[['rtl.v', 7, 'a', 'q', 'write']],
                             recovered=[['rtl.v', 3, 'top', '', 'u', 'a']]))
        b = attribution(dict(location={'Inferred': True, 'ScopeRecovered': True, 'SitesRecovered': True}, sites=[['rtl.v', 7, 'b', 'q', 'write']],
                             recovered=[['rtl.v', 4, 'top', '', 'u', 'b']]))
        counts = Counter()
        delta = source_delta(counts, a, b)
        self.assertEqual(delta['lost_candidates'], [('rtl.v', 'a', 'q')])
        self.assertEqual(delta['gained_candidates'], [('rtl.v', 'b', 'q')])
        self.assertEqual(counts['ambiguous_off'], 1)
        self.assertEqual(counts['scope_recovered_on'], 1)
        self.assertEqual(counts['sites_recovered_on'], 1)
        self.assertEqual(counts['inferred_on'], 1)
        self.assertEqual(counts['lost_recovered_sites'], 1)
        self.assertEqual(counts['gained_recovered_sites'], 1)
        self.assertEqual(counts['recovered_on'], 0)

    def test_mismatched_sources_flags_and_incomplete_files_fail(self):
        self.write(self.before)
        for change in ({'sources': {}}, {'flags': ['-D', 'ALTER']}, {'primitive_hints': ['DSP48E2']}, {'finish': False}):
            self.after.unlink(missing_ok=True)
            self.write(self.after, **change)
            with self.assertRaises(ValueError):
                self.run_pair()

    @patch('record_locate.lookup')
    def test_only_selected_primitive_pins_get_type_hints(self, query):
        for row in self.rows:
            lookup_object(['sbgraph'], row, ['child', 'RAMD32'])
            expected = ['sbgraph', '-primitive', 'RAMD32'] if row is self.rows[3] else ['sbgraph']
            query.assert_called_with(expected, row['name'])
        lookup_object(['sbgraph'], self.rows[3], [])
        query.assert_called_with(['sbgraph'], 'b/DP/WADR0')

    @patch('record_locate.subprocess.run')
    def test_tool_errors_are_not_syntax_rejections(self, run):
        run.return_value = CompletedProcess([], 2, '', 'sbgraph: graph limit exceeded')
        with self.assertRaises(ValueError):
            lookup(['sbgraph'], 'a/CE')
        self.assertEqual(run.call_args.args[0][-1], 'a/CE')
        run.return_value = CompletedProcess([], 2, '', 'sbgraph: expected hierarchy names with optional numeric indices')
        self.assertIn('rejected', lookup(['sbgraph'], 'a[0]_i_1/O'))
        diagnostic = run.return_value.stderr
        for stdout, stderr in [('', diagnostic + '\ncache error'), ('partial', diagnostic)]:
            run.return_value = CompletedProcess([], 2, stdout, stderr)
            with self.assertRaises(ValueError):
                lookup(['sbgraph'], 'a[0]_i_1/O')


if __name__ == '__main__':
    unittest.main()
