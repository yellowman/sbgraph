# From Vivado timing paths to RTL with sbgraph

Start with a Vivado capture pin. Ask `sbgraph` where the corresponding
register is declared and written. Then use `trace_vivado_controls.py` to
repeat the lookup for both ends of every selected path in a report.

The example uses Python's standard library and the **required** `sbgraph`
executable with JSON `locate` support. Use the version built from this
checkout to recognize indexed synthesis logic and packed fields without
renaming cells. Vivado is only needed to produce a new report.

## Try one lookup

Run these commands from `examples/vivado/` with `sbgraph` on your PATH.
The [Python script](trace_vivado_controls.py) can also be copied by itself
for use with another design.

```sh
sbgraph -version
sbgraph -root rtl -top demo_top -- locate 'g_bank[1].u_bank/word_q_reg[3]/CE'
```

The instance is `u_bank` inside generate scope `g_bank[1]`. The candidate
signal is `word_q` in `word_bank`. Its declaration is on line 16 of
[`rtl/demo.sv`](rtl/demo.sv#L16) and its write is on
[line 22](rtl/demo.sv#L22). Add `-json` before `--` to see the instance
chain, signal sites and source hashes that the Python script consumes.

For tools that use a JSON function declaration, `sbgraph --tool-schema`
describes the same lookup as the `code_map` action `locate`. Its arguments
for this example are

```json
{
  "action": "locate",
  "path": "rtl",
  "top": "demo_top",
  "symbol": "g_bank[1].u_bank/word_q_reg[3]/CE"
}
```

## Trace a report

```sh
python3 trace_vivado_controls.py --root rtl timing.rpt
python3 trace_vivado_controls.py --root rtl --select all --json timing.rpt > trace.json
```

[`timing.rpt`](timing.rpt) contains two synthetic paths. All numbers are
illustrative. The default table shows the crossing from `request_q` to
`word_q`. It has positive slack. The crossing net drives one load, then a
local gate drives eight enables. Looking only for high fanout on the crossing
would miss this path. The second command includes the local `permit_q` path
to the same bank.

In JSON, use the path's `source_cell` and `destination_cell` as keys into
`cells`. A top-level port has a null cell, not a lookup for a similarly
named register. Each result keeps the lookup spelling, status, instance chain,
file map and source sites. For example, this prints the writes to the
capture register of the first path.

```python
import json
from pathlib import Path

trace = json.loads(Path("trace.json").read_text())
path = trace["reports"][0]["paths"][0]
cell = trace["cells"].get(path["destination_cell"], {})
for site in cell.get("sites", []):
    if site["Kind"] == "write":
        print(cell["files"][str(site["File"])], site["Line"], site["Name"])
```

Expected output is `demo.sv 22 word_q`.

## Use your own design

For an open Vivado design, a suitable report can be produced with

```tcl
report_timing -delay_type max -sort_by slack -max_paths 100 -path_type full -file paths.rpt
```

Point `--root` at the matching Verilog or SystemVerilog source snapshot.
The top module comes from the report's `Design` header. Supply `--top` if
the header is absent. Repeat `-D`, `-U` and `-I` in build order. The
following names are examples.

```sh
python3 trace_vivado_controls.py --root ./src --top chip_top \
  -D FPGA=1 -U SIM -I include --select controls --limit 20 paths.rpt
```

- Use `--sbgraph PATH` to select a specific executable.
- `--select review` is the default. It includes violations and observed
  data-path SLR crossings. Other choices are `violations`, `crossings`,
  `controls` and `all`. On a timing-clean single-region device, try `all`.
- Recognized RAM write-data and DSP operand or ALU-result pins are
  `memory data` or `DSP data`. Selected PCIe, transceiver DRP and BSCAN
  pins are `interface data`, `interface address` or `interface metadata`.
  These labels do not enter the `controls` filter. A pin's role does not
  identify the upstream logic as data or control.
- `controls` includes explicit enable, reset, set and memory controls,
  plus selected interface controls such as DDR three-state signals,
  transceiver DRP enables and PCIe ready/valid handshakes. These interface
  pins and short names such as `WADR0` and `CEB2` require a matching primitive
  in the header or resource row. A hidden pin is unknown. Use `all` to review
  other primitives, unrecognized pins and control carried on D inputs.
  Known primitive types take precedence over generic control spellings:
  for example, `FDCE/R` and `RAMB18E2/WEBWE[7]` are not controls. An
  unsupported endpoint is recorded separately from a tool or build error.
- `--limit N` keeps the N lowest-slack selected paths per report before
  lookup. Multiple reports can share one invocation when their RTL, flags
  and top match. The script reuses lookups and a temporary sbgraph cache.

If a macro selects a module, check the instance's `TypeMacro` in the JSON.
The `File` index refers to the cell's `files` map. A different build flag
can change the definition site and the candidate write for the same pin.

## Interpret the results

Vivado supplies delay, fanout and SLR traversal. A marker immediately after
a routed net associates that net with a crossing. Its delay covers the whole
net. Missing launch or capture evidence leaves traversal unknown.

Each Slack block is handled separately. JSON `skipped_blocks` gives the
line, reason and endpoint text for nonfinite, malformed and incomplete
blocks. `path_count` counts complete finite blocks. Unsupported endpoints
keep their path and reason. Build flag errors, resource limits, invalid
tool output and changed sources still stop the run.

sbgraph provides source candidates. Check generated instances, recovered
hierarchies and tool-renamed registers against the implemented design.
Look for `ScopeRecovered` and `SitesRecovered` on the location as well as
`Recovered` on individual instances. None proves a particular elaboration.
An opaque synthesis cell has no inferred RTL signal. A packed field
can identify its parent register without identifying the bit. An
ambiguous, clipped, partial or unresolved lookup needs review.
The path still retains its original pin names. The tool does not elaborate
RTL or establish timing closure.

Results for real projects can contain hierarchy names, source paths and
build arguments. Review them before sharing.

## Check a change to locate

[Compare two sbgraph builds against Vivado's cell and pin inventory](regression.md).
This separate experiment also checks bare cell names, RTL signal sites,
ambiguity, inferred state variables and parser recovery. The tracing example
above still works on its own.
