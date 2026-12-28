"""Exercise mixed Vivado reports without Vivado or a cached source tree."""

import io
import json
import tempfile
import unittest
from argparse import Namespace
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from subprocess import CompletedProcess
from unittest.mock import patch

from trace_vivado_controls import ENDPOINT_ERRORS, print_table, select_paths, sink_kind, source_candidate, trace


class TestTimingPaths(unittest.TestCase):
    def parse(self, text, selection='all'):
        with tempfile.TemporaryDirectory() as folder:
            report = Path(folder) / 'paths.rpt'
            report.write_text('| Design : chip\n' + text)
            return select_paths(report, 'chip', None, selection)

    def test_mixed_slack_blocks_do_not_steal_endpoints(self):
        report = self.parse("""Slack (MET) : 0.22ns
  Source: core/word_reg/C
  Destination: core/reset_reg/CLR
      (removal check against rising-edge clock clk)
      SLICE_X1Y2  FDCE (Prop_C_Q)  0.02 0.02 r  core/word_reg/Q
                  net (fo=8, routed) 0.04 0.06    core/pulse
      Routing SLICE_X1Y2 FDCE f pblock_core
                                 core/reset_reg/CLR (IS_INVERTED)
Slack: inf
  Source: a/C
  Destination: b/D
Slack (VIOLATED) : -0.1ns
  Source: alone/C
Slack (MET) : 0.4ns
  Source: a/CE
  Source: b/C
  Destination: z/D
Slack: -------
  Source: c/O
  Destination: d/I1
Slack (VIOLATED) : -0.04ns
  Source: mmcm/CLKOUT0
  Destination: d/CE
      (rising edge-triggered cell FDRE clocked by clk)
      MMCME4_ADV (Prop_MMCME4_ADV_CLKIN1_CLKOUT0)
                  0.02 0.02 r  mmcm/CLKOUT0
      FDRE r  d/CE
""")
        self.assertEqual(report['path_count'], 2)
        violation, first = report['paths']
        self.assertEqual(first['destination'], 'core/reset_reg/CLR')
        self.assertEqual(first['destination_primitive'], 'FDCE')
        self.assertEqual(first['data_slr_crossing_count'], 0)
        self.assertEqual(first['data_nets'][0]['name'], 'core/pulse')
        self.assertEqual(violation['source_primitive'], 'MMCME4_ADV')
        self.assertEqual(violation['destination_primitive'], 'FDRE')
        self.assertIsNone(violation['data_slr_crossing_count'])
        self.assertEqual(report['unknown_traversal_lines'], [violation['report_line']])
        skipped = report['skipped_blocks']
        self.assertEqual([block['reason'] for block in skipped], [
            'nonfinite', 'missing or repeated endpoint', 'missing or repeated endpoint', 'unsupported slack'])
        self.assertEqual(skipped[0]['report_line'], 10)
        self.assertEqual(skipped[1]['destinations'], [])
        self.assertEqual(skipped[2]['sources'], ['a/CE', 'b/C'])

    def test_malformed_slack_starts_a_separate_block(self):
        for invalid in ['Slack (MET) 1ns', 'Slack (MET : 1ns', 'Slack (UNKNOWN) : 2ns',
                        'Slack 1.2ns', 'Slack -inf', 'Slack MET : 1ns']:
            report = self.parse(f"""Slack (VIOLATED) : -0.1ns
Source: a/C
{invalid}
Destination: b/D
Slack (MET) : 0.5ns
Source: ok/C
Destination: valid/CE
""")
            self.assertEqual([row['source'] for row in report['paths']], ['ok/C'])
            first, second = report['skipped_blocks']
            self.assertEqual((first['report_line'], first['destinations']), (2, []))
            self.assertEqual((second['report_line'], second['sources']), (4, []))
            self.assertEqual(second['reason'], 'unsupported slack')

    def test_inline_cell_types_match_wrapped_types(self):
        for separator in [' ', '\n    ']:
            report = self.parse(f"""Slack (MET) : 1.2ns
Source: a/C{separator}(falling edge-triggered cell FDCE clocked by clk)
Destination: d/CLR{separator}(rising edge-triggered cell FDRE clocked by clk)
Slack (VIOLATED) : -0.01ns
Source: b/C
Destination: prod/CEB2{separator}(rising edge-triggered cell DSP_A_B_DATA clocked by clk)
""")
            dsp, flop = report['paths']
            self.assertEqual((flop['source_primitive'], flop['sink']), ('FDCE', 'other'))
            self.assertEqual((dsp['destination_primitive'], dsp['sink']), ('DSP_A_B_DATA', 'clock enable'))

    def test_skipped_only_or_hidden(self):
        skipped = self.parse('Slack: inf\n  Source: a/C\n  Destination: b/D\n')
        self.assertEqual(skipped['path_count'], 0)
        self.assertEqual(skipped['skipped_blocks'][0]['sources'], ['a/C'])
        hidden = self.parse('Slack (MET) : 0.5ns\n  Source: <hidden>\n  Destination: <hidden>\n')
        self.assertEqual(hidden['unknown_traversal_lines'], [2])
        self.assertEqual(source_candidate([], '<hidden>', {})['status'], 'unsupported')
        with self.assertRaises(ValueError):
            self.parse('No timing paths here\n')

    def test_control_filter_uses_the_destination_primitive(self):
        text = """Slack (MET) : 0.5ns
  Source: a/C
  Destination: dsp/CEB2
      (rising edge-triggered cell DSP_A_B_DATA clocked by clk)
Slack (MET) : 0.8ns
  Source: b/C
  Destination: ram/WADR7
      SLICE_X0Y3 RAMD64E r  ram/WADR7
Slack (MET) : 0.2ns
  Source: c/C
  Destination: mem/BWE_B[3]
      (rising edge-triggered cell URAM288 clocked by clk)
Slack (MET) : 0.1ns
  Source: z/C
  Destination: other/CEB2
      (rising edge-triggered cell FDRE clocked by clk)
"""
        report = self.parse(text, 'controls')
        self.assertEqual(report['path_count'], 4)
        self.assertEqual([row['sink'] for row in report['paths']],
                         ['memory control', 'clock enable', 'memory control'])
        for port, primitive in [('CEB2[0]', 'DSP_A_B_DATA'), ('A[30]', 'DSP_A_B_DATA'),
                                ('WADR5', 'RAMD32'), ('ADR0', 'FDRE'), ('BWE_A[9]', 'URAM288'),
                                ('FIFO_RD_EN', None), ('DIN_B[72]', 'URAM288')]:
            self.assertEqual(sink_kind('u/' + port, primitive), 'other')

    def test_primitive_data_is_not_a_control_or_an_unknown(self):
        records = []
        cases = [
            ('DSP_A_B_DATA', 'A[29]', 'A[30]'), ('DSP_A_B_DATA', 'B[17]', 'B[18]'),
            ('DSP_C_DATA', 'C[47]', 'C[48]'), ('DSP48E2', 'ACIN[29]', 'ACIN[30]'),
            ('DSP_PREADD_DATA', 'DIN[26]', 'DIN[27]'),
            ('DSP_OUTPUT', 'ALU_OUT[47]', 'ALU_OUT[48]'),
            ('RAMB18E2', 'DINADIN[15]', 'DINADIN[16]'), ('RAMB36E2', 'DINBDIN[31]', 'DINBDIN[32]'),
            ('RAMB36E2', 'DINPBDINP[3]', 'DINPBDINP[4]'), ('RAM64M', 'DID', 'DIE'),
            ('RAMD64E', 'I', 'I[0]'), ('RAMS32', 'I', 'DI'), ('RAM64M8', 'DIH', 'DII'),
            ('URAM288', 'DIN_B[71]', 'DIN_B[72]'),
        ]
        for primitive, port, wrong in cases:
            expected = 'DSP data' if primitive.startswith('DSP') else 'memory data'
            self.assertEqual(sink_kind('u/' + port, primitive), expected)
            self.assertEqual(sink_kind('u/' + wrong, primitive), 'other')
            self.assertEqual(sink_kind('u/' + port, 'FDRE'), 'other')
            records.append(f'Slack (MET) : 0.1ns\n  Source: a/C\n  Destination: u/{port}\n'
                           f'    (rising edge-triggered cell {primitive} clocked by clk)\n')
        report = self.parse(''.join(records), 'controls')
        self.assertEqual(report['path_count'], len(records))
        self.assertFalse(report['paths'])

    def test_filter_rejects_control_names_on_incompatible_primitives(self):
        pairs = [
            ('GTYE4_CHANNEL', 'CPLLRESET', 'QPLL0RESET'), ('GTYE4_COMMON', 'QPLL1RESET', 'DRPRST'),
            ('FDRE', 'R', 'CLR'), ('FDCE', 'CLR', 'R'), ('FDPE', 'PRE', 'S'), ('FDSE', 'S', 'PRE'),
            ('RAMB18E2', 'WEBWE[3]', 'WEBWE[7]'), ('RAMB36E2', 'WEBWE[7]', 'WEBWE[8]'),
            ('RAMB18E2', 'WEA[1]', 'WEA[2]'), ('RAMB36E2', 'WEA[3]', 'WEA[4]'),
            ('RAMB18E2', 'ADDRARDADDR[13]', 'ADDRARDADDR[14]'),
            ('RAMB36E2', 'ADDRBWRADDR[14]', 'ADDRBWRADDR[15]'),
            ('RAM64M8', 'ADDRH[5]', 'ADDRH[6]'), ('RAM64M', 'ADDRD[5]', 'ADDRH[0]'),
            ('URAM288', 'ADDR_B[22]', 'ADDR_B[23]'), ('URAM288_BASE', 'EN_A', 'ENARDEN'),
            ('DSP_OUTPUT', 'CEP', 'CE'), ('BUFG_GT', 'CLR', 'PRE'),
        ]
        records = []
        for primitive, good, bad in pairs:
            for pin in (good, bad):
                records.append(f"""Slack (MET) : 0.2ns
  Source: src/C
  Destination: dest/{pin}
      (rising edge-triggered cell {primitive} clocked by clk)
""")
            self.assertEqual(sink_kind('dest/' + bad, primitive), 'other', (primitive, bad))
        report = self.parse(''.join(records), 'controls')
        self.assertEqual(report['path_count'], len(records))
        self.assertEqual([row['destination'] for row in report['paths']], ['dest/' + pin for _, pin, _ in pairs])
        self.assertEqual(sink_kind('dest/CE'), 'clock enable')
        self.assertEqual(sink_kind('dest/WEBWE[7]'), 'memory control')

    def test_interface_controls_have_primitive_and_bit_boundaries(self):
        examples = [
            ('BITSLICE_CONTROL', 'TBYTE_IN[3]'), ('RXTX_BITSLICE', 'TBYTE_IN'),
            ('GTYE4_CHANNEL', 'DRPWE'), ('GTYE4_COMMON', 'DRPEN'),
            ('PCIE40E4', 'MAXISCQTREADY[12]'), ('PCIE40E4', 'MAXISRCTREADY[21]'),
            ('PCIE40E4', 'SAXISRQTVALID'), ('PCIE40E4', 'PIPERX11DATAVALID'),
            ('PCIE40E4', 'PIPERX14ELECIDLE'), ('PCIE40E4', 'CFGEXTREADDATAVALID'),
        ]
        blocks = []
        for primitive, pin in examples:
            blocks.append(f"""Slack (MET) : 0.01ns
  Source: arb/valid_q_reg/C
  Destination: ip/{pin}
      (rising edge-triggered cell {primitive} clocked by clk)
""")
            for unrelated in (None, 'FDRE'):
                self.assertEqual(sink_kind('ip/' + pin, unrelated), 'other')
        blocks.append('Slack (MET) : 0.01ns\n  Source: a/C\n  Destination: <hidden>\n')
        controls = self.parse(''.join(blocks), 'controls')
        self.assertEqual(controls['path_count'], len(blocks))
        self.assertEqual([(row['destination'], row['sink']) for row in controls['paths']],
                         [('ip/' + pin, 'interface control') for _, pin in examples])
        self.assertEqual(sink_kind('<hidden>'), 'unknown')
        for primitive, pin in [
                ('BITSLICE_CONTROL', 'TBYTE_IN[4]'), ('RXTX_BITSLICE', 'TBYTE_IN[0]'),
                ('GTYE4_CHANNEL', 'DRPDI[16]'), ('GTYE4_CHANNEL', 'DRPEN[0]'),
                ('PCIE40E4', 'MAXISRCTREADY[22]'), ('PCIE40E4', 'SAXISCCTREADY[4]'),
                ('PCIE40E4', 'MAXISCQTDATA[256]'), ('PCIE40E4', 'PIPERX16DATAVALID'),
                ('PCIE40E4', 'PIPERX16DATA[1]'), ('PCIE40E4', 'READY'),
                ('FDRE', 'WEIGHT'), ('FDRE', 'ADDR_VALID'), ('FDRE', 'CE[0]'),
                ('DSP_OUTPUT', 'CEB2'), ('DSP_UNKNOWN', 'CEM')]:
            self.assertEqual(sink_kind('ip/' + pin, primitive), 'other', (primitive, pin))

    def test_interface_payloads_do_not_enter_control_filter(self):
        records = []
        cases = [
            ('PCIE40E4', 'PIPERX00DATA[1]', 'PIPERX00DATA[32]', 'data'),
            ('PCIE40E4', 'PIPETX15DATA[31]', 'PIPETX16DATA[31]', 'data'),
            ('PCIE40E4', 'PIPETX05EQCOEFF[17]', 'PIPERX05EQCOEFF[17]', 'metadata'),
            ('PCIE40E4', 'PIPERX15EQLPNEWTXCOEFFORPRESET[0]', 'PIPERX15EQLPNEWTXCOEFFORPRESET[18]', 'metadata'),
            ('PCIE40E4', 'MAXISCQTDATA[2]', 'MAXISCQTDATA[256]', 'data'),
            ('PCIE40E4', 'SAXISCCTDATA[255]', 'SAXISCQTDATA[0]', 'data'),
            ('PCIE40E4', 'SAXISRQTUSER[61]', 'SAXISRQTUSER[62]', 'metadata'),
            ('PCIE40E4', 'MIRXCOMPLETIONRAMREADDATA0[143]', 'MIRXCOMPLETIONRAMREADDATA2[0]', 'data'),
            ('GTYE4_CHANNEL', 'DRPDI[3]', 'DRPDI[16]', 'data'),
            ('GTYE4_CHANNEL', 'DRPADDR[9]', 'DRPADDR[10]', 'address'),
            ('GTYE4_COMMON', 'DRPADDR[15]', 'DRPADDR[16]', 'address'),
            ('BSCANE2', 'TDO', 'TDO[0]', 'data'),
        ]
        for primitive, pin, bad, kind in cases:
            self.assertEqual(sink_kind('ip/' + pin, primitive), 'interface ' + kind, (primitive, pin))
            self.assertEqual(sink_kind('ip/' + bad, primitive), 'other', (primitive, bad))
            for other in (None, 'FDRE'):
                self.assertEqual(sink_kind('ip/' + pin, other), 'other', (other, pin))
            records.append(f"""Slack (MET) : 0.1ns
  Source: src/C
  Destination: ip/{pin}
      (rising edge-triggered cell {primitive} clocked by clk)
""")
        report = self.parse(''.join(records), 'controls')
        self.assertEqual((report['path_count'], report['paths']), (len(cases), []))

    @patch('trace_vivado_controls.source_candidate', return_value={'status': 'candidate'})
    @patch('trace_vivado_controls.subprocess.check_output', return_value='sbgraph')
    def test_top_ports_do_not_alias_cells_or_control_pins(self, version, lookup):
        with tempfile.TemporaryDirectory() as folder:
            report = Path(folder) / 'ports.rpt'
            report.write_text("""| Design : chip
Slack (MET) : 0.2ns
  Source: data_reg
     (input port)
  Destination: data_reg/CE
     (rising edge-triggered cell FDRE clocked by clk)
Slack (MET) : 0.3ns
  Source: data_reg/C
  Destination: CE
     (output port)
""")
            controls = select_paths(report, 'chip', None, 'controls')
            self.assertEqual(controls['selected_count'], 1)
            data = trace(Namespace(root=Path(folder), report=[report], select='all', top='chip',
                                   flags=[], limit=None, sbgraph='sbgraph'))
        first, second = data['reports'][0]['paths']
        self.assertIsNone(first['source_cell'])
        self.assertIsNone(second['destination_cell'])
        self.assertEqual(second['sink'], 'port')
        self.assertEqual(list(data['cells']), ['data_reg'])
        self.assertEqual(lookup.call_count, 1)
        table = io.StringIO()
        with redirect_stdout(table), redirect_stderr(io.StringIO()):
            print_table(data)
        self.assertIn('data_reg\tport\tdata_reg/CE\tcandidate', table.getvalue())
        self.assertIn('data_reg/C\tcandidate\tCE\tport', table.getvalue())

    def test_data_ports_keep_their_class_with_a_known_primitive(self):
        for primitive, width in [('DSP48E2', 27), ('RXTX_BITSLICE', 8)]:
            self.assertEqual(sink_kind(f'u/D[{width - 1}]', primitive), 'D')
            self.assertEqual(sink_kind(f'u/D[{width}]', primitive), 'other')

    @patch('trace_vivado_controls.subprocess.run')
    def test_no_site_invention_or_silent_tool_error(self, run):
        run.return_value = CompletedProcess([], 2, '', 'sbgraph: endpoint exceeds 4096 bytes')
        self.assertEqual(source_candidate([], 'x' * 4097, {})['status'], 'unsupported')
        run.return_value = CompletedProcess([], 2, '', 'sbgraph: invalid top module')
        with self.assertRaises(ValueError):
            source_candidate([], 'x' * 4097, {})
        cell = 'u/q_reg[0]_i_1'
        diagnostic = 'sbgraph: ' + ENDPOINT_ERRORS[0]
        run.return_value = CompletedProcess([], 2, '', diagnostic)
        self.assertEqual(source_candidate([], cell, {})['status'], 'unsupported')
        self.assertEqual(run.call_args.args[0][-1], cell)
        body = json.dumps({'Location': {'Path': cell, 'Tail': cell, 'Opaque': True}})
        run.return_value = CompletedProcess([], 0, body, '')
        opaque = source_candidate([], cell, {})
        self.assertFalse(opaque['sites'])
        self.assertIn('no RTL signal', opaque['status'])
        run.return_value = CompletedProcess([], 0, json.dumps({'Location': {'Path': 'u/CE', 'Pin': 'CE'}}), '')
        self.assertEqual(source_candidate([], 'u/CE', {})['status'], 'unsupported')
        for code, stdout, stderr in [(2, '', 'invalid flag'), (2, 'partial output', diagnostic),
                                     (2, '', diagnostic + '\nerror'), (1, '', diagnostic), (-9, '', diagnostic),
                                     (0, 'not JSON', ''), (0, '{"Location":{"Path":"other"}}', '')]:
            run.return_value = CompletedProcess([], code, stdout, stderr)
            with self.assertRaises(ValueError):
                source_candidate([], cell, {})


if __name__ == '__main__':
    unittest.main()
