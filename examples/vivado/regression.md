# Check locate against a Vivado design

These scripts compare two sbgraph executables on the **same** implementation,
source tree and build flags. They ask Vivado whether each name is a cell or
a pin. They never remove a suffix before calling `locate`.

Run from `examples/vivado` with Python 3.10 or newer. Only the export needs
Vivado. The scripts work on one design at a time. Keep the output separate
for unrelated designs, even if their top modules have the same name.

## Export labels

In Vivado, open the routed design or checkpoint, then run the following Tcl
with new output filenames.

```tcl
source export_objects.tcl
sbgraph_export_objects objects.tsv
report_timing -delay_type max -max_paths 300 -nworst 1 -sort_by slack \
    -path_type full -file timing.rpt
```

The TSV records every cell, including cells without pins, followed by its
pins. It includes `REF_NAME`, `IS_PRIMITIVE`, `REF_PIN_NAME` and direction.
Keep the complete inventory. A timing report alone usually omits the bare
names that expose false pin recognition.

## Record and compare

Replace the executables, source directory, top and flags with those for the
design. Match include order and definitions in both runs. Use a source
directory containing only the intended inputs. `--jobs` controls the number
of simultaneous CLI processes. Start small for a large design.

```sh
for version in before after; do
    python3 record_locate.py objects.tsv --root rtl --top demo_top -I . \
        --sbgraph "./sbgraph-$version" --jobs 2 --output "$version.jsonl.gz"
done
python3 compare_locate.py objects.tsv before.jsonl.gz after.jsonl.gz \
    --timing timing.rpt --output comparison
```

Each recording stores hashes of the executable, inventory and HDL sources,
the version, flags, top and cache mode. The script checks for changes to
the inputs at the end. It records the location, declaration and write sites,
recovered instances and clipping. `--no-cache` repeats parsing per object.
Every cached run starts with a separate private index. Use a new output
file or directory for each command. Interrupted recordings lack the
completion record and cannot pass comparison.

The default run is blind: it does not pass the expected type or pin to
`locate`. For a separate test of an ambiguous macro name, add
`--hint-primitive DSP48E2` to both recordings. This supplies the recorded
`REF_NAME` only for pins of that primitive, never the expected port,
direction, bare cells or module ports. Repeat for other supported types.
Recordings with different hint sets cannot be compared. Do not count
typed results as blind matches.

## Read the results

- `summary.json` keeps **primitive pins**, **module ports** and **bare cells**
  separate. A module port here is a pin of a nonprimitive instance. Top-level
  I/O ports outside the pin inventory appear under `timing.unmatched` if
  present in the timing report. Timing totals count distinct source and
  destination names within this design.
- `decisions.tsv.gz` gives the original name, Vivado label, timing membership
  and both pin decisions. `ok` means that the pin, if any, and all parent
  components agree with Vivado. It does not imply a complete RTL match.
  `stripped` means a cell lost a component to `Pin`. `altered` flags changed
  path components. An accepted name with no recognized pin is distinct from
  a syntax rejection. Unexpected tool failures invalidate the recording.
- `suffixes.tsv` groups pins and module ports separately by reference and
  exact terminal name. The parent rejection count helps distinguish an
  unsupported cell spelling from an unknown terminal.
- `source_attribution` in the summary and `attribution.jsonl.gz` describe
  RTL evidence independently. One candidate is a file, module and signal.
  Multiple writes count as separate sites. Totals count associations per
  query and distinct candidates across the group separately. Changes in
  ambiguity, inference, clipping, and recovered sites remain visible even
  when totals are equal. Vivado's object labels cannot verify RTL identity.
- `changes.jsonl.gz` includes both normalized records for every difference,
  even if the pin classification and source signal did not change.

By default a stripped or altered bare cell or a newly incorrect decision
returns exit status 1. Other differences are reported for review. Add
`--strict` to require identical normalized records, including rejection
diagnostics. For cache equivalence compare two recordings from the same
executable with and without `--no-cache` using `--strict`. Invalid or
incomparable input returns status 2.

## Exercise collisions separately

In a fresh Vivado session, use the following small control before the
export. It intentionally keeps two levels of hierarchy.

```tcl
read_verilog controls/hierarchy.v
synth_design -top hierarchy -part xc7a100tcsg324-1 -mode out_of_context \
    -flatten_hierarchy none
create_clock -period 10 -name clk [get_ports clk]
opt_design
place_design
route_design
```

Export as above. Record with `--root controls --top hierarchy` for both
executables. The expected list is for a 1.3.6 baseline and the hierarchy
repair. The one additional `DP/WADR0` child already survived on that
baseline. Keep it in the inventory.

```sh
python3 compare_locate.py objects.tsv before.jsonl.gz after.jsonl.gz \
    --timing timing.rpt --restore controls/restore.txt --output checked
```

`--restore` enables strict mode and requires exactly the listed cells to
move from stripped to fully matched children. Leaving a name in `Tail`,
changing source attribution or losing a recovery marker fails the gate.
For two already repaired builds, use `--strict` alone.

For a separate positive control on inference, repeat with
`controls/sequencer.v`, top `sequencer` and `-fsm_extraction sequential`
in place of `-flatten_hierarchy none`. Check that the implementation
actually emitted state registers and the baseline reported inferred sites.
Synthesis names depend on the Vivado version. Run the Python checks with
`python3 -B -m unittest -q test_compare_locate test_trace_vivado_controls`.
