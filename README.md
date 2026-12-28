<div align="center">

# sbgraph

**Trace a call. Follow a signal. See what a change could touch.**

[Build](#build) · [Commands](#commands) · [Language coverage](#coverage) · [AI agents](#model-tools)

</div>

sbgraph maps source code for developers and coding agents. Start with a
function name and see its definition alongside the call paths in and out.
Or paste a pin from an FPGA timing report and find candidate declarations
and writes in the RTL.

**Which output paths need testing after a change to `flowRow`?**
Ask sbgraph about its own source.

```console
$ sbgraph callers flowRow
cli.go:322 flowPage (line 334) -> cli.go:347 flowRow [by name]
cli.go:351 render (line 456) -> cli.go:347 flowRow [by name]
```

Check both paged and full output. The line numbers take you to the calls,
and `[by name]` tells you how sbgraph inferred each link.

The graph lives in memory. Results go to stdout as text or JSON. sbgraph
never executes project code or contacts a server. Disk caching is opt-in.

For a single file, pass its basename to `outline` and its directory to
`-root`. The command reads only that file. Directory outlines also cover
yacc rules and C helpers, patch hunks, and manual sections. These entries
stay out of call graphs. Shell discovery includes `.ksh`. Text outlines
show Python declarations and RTL module headers and instances.

## Build

Use Go 1.25 or later and a C compiler for the embedded Tree-sitter grammars.
Build from a checkout so Go applies the pinned Swift module replacement.

```sh
git clone https://github.com/yellowman/sbgraph.git
cd sbgraph
go test ./...
go build -trimpath -o sbgraph .
./sbgraph callers flowRow
go install .
```

## Model tools

`sbgraph --tool-schema` prints the [code_map function declaration](tool.json)
without indexing a project. Use it as a function declaration in your model
adapter. The host supplies the allowed root, validates arguments and invokes
sbgraph with an argument array. The declaration alone does not execute calls.

Resolve `path` under the allowed root for `-root`. Pass `depth`, `limit` and
`top` as the corresponding flags. Repeat `-I` for `include_paths` in order.
Translate each `defines` entry to `-D NAME`, `-D NAME=value` or `-U NAME`
for `!NAME`. Map `offset` to `-offset N` and `program` to `-program NAME`. Pass `--`, the action and any symbol last. Keep cache paths,
resource limits and output format under host control.

For example, `{"action":"explore","symbol":"render","limit":2,"depth":1}`
maps to `sbgraph -limit 2 -depth 1 -- explore render`.

## Commands

```sh
sbgraph outline
sbgraph -root src outline worker.c
sbgraph search 'save row'
sbgraph -limit 2 -depth 3 explore Store.save
sbgraph -root /usr/src/sys callers uvn_get
sbgraph -root /usr/src/sys query pmap_enter
cache=$(mktemp -d)
sbgraph -cache "$cache" -stats explore parse
sbgraph -cache "$cache" -stats callers parse
sbgraph -root src query parse
sbgraph callers parse
sbgraph -json callees main
sbgraph -depth 8 impact parse
sbgraph -D DEBUG -U TRACE -I include dependencies
sbgraph -D CORE=fast_core -U SIM -I rtl/include callers fast_core
sbgraph -json macros CORE
sbgraph -json instances u_fifo
sbgraph -json -top board locate 'u_tile/lane[1].u_core/busy_q_reg[7]/CE'
sbgraph flow value
```

Options precede the command. The default root is the working directory.
Choose a smaller directory for large projects. Edges point from caller to
callee. Each row gives the caller definition, call line, target and evidence.
With `-json`, `Paths` labels the zero-based file indices in `Nodes`.
Each `Edges` entry holds the source node index, target node index and
one-based call line. `Hints` uses edge indices. JSON queries return locations,
while text queries also print source. An empty result is a successful lookup.
Invalid requests and size limits exit with status 2. Timeouts exit with 124.

The directory reader skips symlinks, VCS metadata and common dependency and
output directories. Run inside a sandbox when reading untrusted projects.

Search ranks exact names first, then case and word matches, prefixes,
substrings and terms distributed across name, owner and path. Search returns
10 hits by default and explore returns three. Use `-limit` for up to 50.
Explore prints source excerpts and up to eight distinct paths in each
direction per result, two hops deep by default and four at most.
Without a cache, query and search scan one file at a time.
Multi-word searches rank full matches first, then partial matches on useful
terms. Use `context` for source excerpts and call paths.

Use a private directory (0700) per project for `-cache`. Each command hashes
current contents, paths, defines and parser version, reuses up to 24 MiB of
compressed parse facts, removes stale entries and resolves links again.
Treat the cache as private source data. Delete it whenever you like.
`-stats` reports reuse on stderr. Large trees can exceed the cache and
will reparse the remaining files.

## Coverage

| Input | Reader |
| --- | --- |
| C and C headers | Token scanner, including static inline header candidates |
| Metal (.metal), CUDA (.cu, .cuh) | C++ grammar with GPU qualifiers and launch configuration masked. Preserves locations and kernel calls. Launch configuration expressions and host API dispatch are outside the graph. |
| C++, JavaScript (including JSX, MJS and CJS), Java | Tree-sitter |
| Python, Ruby, Perl, Ada, Fortran | Tree-sitter |
| TypeScript and TSX, Rust, C#, PHP, Kotlin, Lua, Bash, Zig | Tree-sitter |
| SQL | Tree-sitter functions, tables, views and references |
| Verilog and SystemVerilog (.v, .vh, .sv, .svh) | Tree-sitter modules, instances including generate blocks, functions and tasks |
| VHDL | Tree-sitter architectures, entity instances and subprograms |
| Swift | Tree-sitter functions, methods, extensions and simple typed parameters |
| Go | Go parser and AST |
| Assembly | Labels, procedure directives and direct branch-and-link instructions |

Assembly covers common GNU, NASM, MASM, Plan 9 and BSD conventions, including
x86 calls, ARM BL, RISC-V and MIPS JAL and 68k JSR/BSR. Local labels and
register-indirect branches generally have no independent target. The parser
does not expand assembler macros. C and assembly can refer to each other.
Go TEXT symbols use the Go namespace.

Edges are static candidates. The resolver follows common Python and JavaScript
import aliases, simple typed receivers, assignments, named callback arguments
and C function-pointer fields. Header functions may be visible in several
translation units. Text search supplements the graph with other mentions
and C macro references. Verify inferred dispatch and active build flags
against the source. Re-exports, overloading, inheritance, generated names,
computed dispatch and runtime values can give ambiguous or missing answers.
A graph with no matching edge cannot prove the absence of a call.

Swift uses [tree-sitter-swift 0.7.4](https://github.com/alex-pinkus/tree-sitter-swift/tree/0.7.4-with-generated-files)
(MIT). The Go module replacement points the binding and its test import at
the same generated release. Some C compilers warn about `TOKEN_COUNT`
in this dependency. The binding includes the generated parser first (229
tokens), then the scanner (34 external tokens). Each uses its own count. Keep the raw-string and method tests when updating.

Direct C function-pointer parameters use the observed argument position.
Python lookup follows single base classes for up to 32 steps. Go interface
dispatch lists candidate methods with compatible declared signatures.
Java prefers exact argument types when the literals or declarations establish
them. Embedded interfaces, dynamic dispatch, complex expressions and implicit
conversions can still yield extra or missing matches.

## Stream protocol

Pass `--stream` to read one JSON object per line. Each object has `Path`
and `Text`. Put `Action`, `Symbol` and any options on the first object.
The result uses the input order for file indices. Sourcebook's tool arguments
below correspond to stream fields `Defines` (map from name to boolean),
`Depth` and `IncludePaths`. For a command-line alias like `-D CORE=fast_core`,
send `"Defines":{"CORE":true},"Values":{"CORE":"fast_core"}`.

## Application navigation

```sh
sbgraph references SHELL_PROFILES
sbgraph implementations Storage
sbgraph cycles
sbgraph -depth 3 affected src/server.py src/config.py
sbgraph context "where do we choose the sandbox profile"
```

- `references` finds identifier spellings including declarations, arguments,
  types and bindings. It reads current source. The tree-based readers skip
  comments and string contents. Token-based results use the label
  `identifier`. Check for shadowing and unrelated same-name symbols.
- `implementations` follows explicit base names and Rust trait implementations.
  It also compares method signatures for Go interfaces. These are candidates.
  Aliases, embedding, dynamic bases and build choices can affect the answer.
- `cycles` groups mutually reachable files and prints the internal edges
  of each group. Group numbers identify components, not an execution order.
- `affected` follows reverse file dependencies from one or more changed
  files. Supply paths relative to the indexed directory. A unique suffix
  also works for archives. The default is five hops, with a maximum of 12.
  Deleted files absent from the index and ambiguous names are reported.
  No Git checkout is required.
- `context` ranks task words against symbols, owners and paths and shows
  source excerpts and call paths. It uses no model or embedding service.

For C functions, `implementations` lists indexed definitions with bodies.
Run `macros` alone to page through definitions or supply a name to include
uses and undefinitions. A unique definition behind a conditional include
has a location and a conditional label. Conflicting possibilities stay
ambiguous. Expressions without a known call target remain unexpanded.

The first four actions return up to 50 rows. `context` defaults to three
matches. Set `-limit` to change the count. Repeat a query on unchanged input with the returned zero-based `-offset`.
JSON pages carry `NextOffset` when another page exists. Use `-page-bytes 10000`
for a text budget. It stops between results and marks an oversized first
result if it must shorten one. For example:

```sh
sbgraph -root usr.sbin -offset 50 cycles
sbgraph -root usr.sbin -program isisd callers putmsg
sbgraph -root usr.sbin -program isisd unresolved
```

Paging covers references, implementations, cycles, affected, unresolved,
callers, callees, impact, dependencies, instances, macros, search, explore
and context. Flow uses its separate retained-row limit. `unresolved` shows
the use line, enclosing symbol, spelling and reason for failed macro and
callback resolution or an ambiguous receiver. External calls without a
definition are outside that count.

Python and JavaScript callback arguments are tagged as argument references.
Python class and constant uses are also labeled in incoming and outgoing
results. These labels describe uses, not proof of invocation. A JSX tag
linked using a recovered named import carries the label `jsx recovered`.

## Questions

| Example tool arguments | Result |
| --- | --- |
| `{"action":"references","symbol":"READY"}` | Identifier sites including uses outside calls |
| `{"action":"implementations","symbol":"Storage"}` | Candidate implementations or subclasses |
| `{"action":"cycles"}` | Dependency groups and edges |
| `{"action":"affected","symbol":"src/api.py,src/lib.py"}` | Reverse dependencies by hop count |
| `{"action":"context","symbol":"where is the request queued"}` | Task-ranked source and call paths |
| `{"action":"search","symbol":"save row"}` | Ranked matches across names, owners and paths |
| `{"action":"explore","symbol":"Store.save"}` | Best matches with incoming and outgoing call paths. The CLI and Sourcebook add source excerpts. |
| `{"action":"dependencies","path":"src/main.c"}` | Direct incoming and outgoing file links from imports, includes and resolved calls within the index |
| `{"action":"flow","symbol":"value","path":"src/main.c"}` | Reads, writes, simple derived variables, arguments and returns with source lines |
| `{"action":"impact","symbol":"save","depth":8}` | Direct and indirect callers, imports and registry references, with cycle detection |
| `{"action":"callees","symbol":"init","defines":["DEBUG","!TRACE"],"include_paths":["include"]}` | Candidates with explicit build choices |

Simple C and Verilog preprocessor conditions use explicit `-D` and `-U`
choices and preceding file-local definitions. The reader recognizes
ifdef, ifndef, elsif, else, simple C defined tests and 0/1 conditions.
Unknown branches remain visible. A name defined under an unknown condition
is ambiguous. Go build tags also use the supplied flags. Include paths
are relative labels within the input. No compiler or project code runs.
Quoted source can still show inactive lines.

For C call graphs, sbgraph reads literal BSD Makefile `PROG`, `SRCS` and
`.PATH` entries. A call cannot link two .c files assigned to disjoint
programs. Shared sources can belong to several programs. Scan their common
parent to include them. Unassigned files retain normal name resolution.
Conditional or dynamic source lists are skipped. Above 64 programs or
2 MiB of manifests the graph falls back to ordinary resolution. A program
label indicates shared build membership, not proof of runtime dispatch.
Without a profile, Makefile flags are hints. For example, use
`-D ISIS -U RSVP` to select both conditions explicitly.

In directory mode `-program NAME` selects a unique literal PROG and its
indexed SRCS, plus .h files in source, program and supplied include
directories. Use the common parent of sibling builds. It applies literal
CFLAGS and CPPFLAGS defines and undefines. A define seen only in a peer
build sharing source files is assumed off. Explicit flags override that
inference. Other conditions remain open. Check the effective flags against
the real build, especially for generated headers and platform defaults.
An unknown or ambiguous program or missing supported source fails the query.
The stream protocol has no Makefile access. Unresolved counts cover the entire graph.

The index follows identifier aliases and simple C forwarding macros at
their use lines, including earlier includes and undef directives. Verilog
aliases require a backtick. Generated definitions retain the spelling and
first definition location in `Macro` (`File` -1 for flags or unknown
locations). Edge hints label macro calls and instances. Alias chains stop
at 12 steps. Includes are bounded to 32 levels and 512 visits per lookup.
Each file is scanned independently. Header-defined branch conditions,
token pasting, arbitrary argument substitution and macros that emit whole
declarations can require a compiler or an HDL preprocessor.

Use `macros NAME` to inspect a spelling in C, C++, Verilog and SystemVerilog.
The `Macros` array lists define, undef and use sites in input order, with
one-based lines and columns. Each use reports its inferred target and
definition origin, or a status such as `ambiguous`, `unexpanded` or
`unbound`. For C a bare token can be an ordinary identifier. The query
scans current text, skips comments and strings, and omits references
within directives. It bypasses the cache, shows at most 256 bytes of a
definition body and sets `Clipped` if more than 1,000 sites match.

Use the evidence label on each edge. A file-local target or an included
definition has scope evidence. Matching arity narrows Java and C# overloads.
C++ prefers overloads with compatible argument counts within the same
scope. Defaults, variadic parameters and equal counts can leave ties.
Python follows package imports such as `from pkg import jobs as j` in both
`j.task()` and `submit(j.task)`. A qualified callback appears as an argument
reference. A visible call through its positional parameter can also produce
an inferred pointer edge. Keyword arguments are reported at the passing
site without assuming their positional slot.

Python constructor lookup uses the calling file or an explicit import.
For classes without an explicit `__init__`, the target is the class definition.
Relative imports resolve from the importing package. JSX opening and
self-closing tags link to same-file components and named imports. Fragments
and built-in tags add no edges. Dynamic components can still be missed.

`impact` labels indirect edges as transitive and includes named imports and
module-level dictionary or object values that store a function by name.
These are possible dependencies. A registry entry alone does not prove
the function runs. Use `callers` to exclude these non-call references.
For JavaScript and TypeScript, an unknown receiver can match a single
method or function-valued property with an `uncertain` label.
Receiver, constructor, callback and macro labels describe inferences. A
by-name match alone has no type guarantee. Ambiguous targets, unverified
headers and unknown receivers deserve a source check.

Flow tracks up to 128 derived names and 1,024 sites. Additional sites set
`Clipped`. Use `-offset N` to skip N retained rows. For text output,
`-page-bytes 10000` returns whole rows and the next offset when more remain.
Repeat the same query with that offset on unchanged input. Pagination does
not extend the scanner limit. The separate `locate` result cap remains 400.

The scanner uses function byte ranges for C, Go and Tree-sitter functions, joins continued expressions
and skips common comments. It follows simple address assignments and copied
pointers. Conditional overwrites can leave a possible dependency. This is
a local estimate. Branch merges, heap objects, shadowed variables, macros,
language-specific literals and writes through calls can still be inaccurate.

For a local Verilog signal use `flow name`. It uses syntax-tree identifier
locations for ports, grouped declarations and arrays, and tracks simple
assignments including indexed nonblocking writes and concatenated data.
Flow allows 65,536 tokens per Verilog statement for large port lists and
4,096 for other languages. Declaration sites use the identifier line when
available. Other sites refer to the start of the statement.
It does not expand macros or simulate values across clock edges.
`query` and `search` look up indexed definitions, which exclude local signals.

SQL and HDL edges can represent structural references. In Verilog, an
instance edge connects the enclosing module to a candidate module definition.
Generate loops produce one edge per source site. Both sides of a conditional
generate can appear. If a syntax tree has errors, a bounded token scan
also looks for complete module ranges and named instances. Edges added by
this heuristic carry the label `instance (recovered)`. The HDL readers do
not elaborate a design.

Use `instances [NAME]` to map Verilog and SystemVerilog hierarchy. The
optional filter matches the enclosing module, child type, instance name
or a local path such as `lane.u_fifo`. JSON `Instances` records point to
the enclosing module (`Owner`, `OwnerLine`), child type (`Type`, `Line`)
and instance (`Name`, `NameLine`, `Column`). `Scope` holds explicit
generate labels. A list of instances on one statement has one record per
name. An array or generate loop has one record per written site. The
index preserves external types without inventing a definition.

Check `Recovered` for token-based matches, and `OwnerMacro`, `TypeMacro`
and `NameMacro` for inferred spellings. `Nodes` includes matching module
definitions. `SourceSHA256` indexes the original input text by file number.
Use the same revision, includes and build flags as the implementation.
A hash of one file cannot identify an elaborated design or prove timing.

### Looking up a measured path

Copy a startpoint or endpoint into `locate`. The command accepts simple
Verilog hierarchy names separated by `/`, `.` or `|`. Quote the argument
so the shell preserves indices. Use `-top MODULE` (stream field `Top`) to
require the chain to start at a particular module. The module name in the
path itself is optional.

- `Location.Path` preserves the input. The longest chain of matching
  instance names, explicit generate labels and connected module types
  wins. Equal lengths favor the chain nearest the endpoint. `Instances`
  retains competing sites and `Location.Ambiguous` flags ties and duplicate
  definitions. `Prefix` and `Tail` show the parts left unmatched.
- Numeric indices are ignored during source lookup and retained in the
  output. This cannot tell whether a particular lane was elaborated.
- A terminal such as `CE` can also name a child instance. A connected
  child in the resolved parent takes precedence over a pin spelling.
  The child stays in `Matched` with its index and has no register sites.
  A genuine pin retains the register's signal candidates. An unrelated
  instance with the same name cannot take them away.
- Competing parents or definitions set `Location.Ambiguous`. A terminal
  found only by token recovery or with an unresolved macro type cannot
  displace a pin by itself. The pin stays visible with `Ambiguous` set.
  Earlier recovered links in a chosen chain keep their `Recovered` flags.
- Vivado block RAM pins such as `DINBDIN[7]` and `WEBWE[0]` keep their
  bit select in `Location.Pin`. For `a_word_cache_q_reg/DINBDIN[7]`,
  the source candidate is `a_word_cache_q`. The pin index alone does
  not identify an RTL bit.
- For short primitive pin names, locate checks the immediate cell too.
  Examples include `RAMA/WADR0`, `RAMH/ADR0`, `mem_reg_uram_8/ADDR_A[0]`
  and `DSP_A_B_DATA_INST/A[13]`. An ordinary `tile/A[13]` stays in the
  hierarchy. Pin recognition alone does not establish a source match.
- A label such as `g_reg` or `RAMA` can also introduce a generate block.
  When the source names the block, `u/g_reg/q` and `u/g_reg/q_reg/D`
  use that block's declaration and sites, not another block's `q`. A write
  in the selected block or an unshadowed descendant can link to an
  enclosing declaration. `Location.ScopeRecovered` marks a block recovered
  from tokens, for example when a macro breaks the syntax tree. A longer
  connected child chain also wins over a disconnected pin-like suffix.
- `Location.SitesRecovered` flags a declaration recovered from a simple
  typed statement or a site following a recovered function/task boundary.
  Multiple declarations within one module are ambiguous, including same-name
  variables in unnamed blocks. No implicit generate numbering is inferred.
- Lookup follows writes to explicitly selected packed members, their parents
  and the whole register. For example, `cmd_reg[b][bank][1]` includes writes
  to `cmd.b.bank`, `cmd.b` and `cmd`, but not `cmd.a.bank`. Numeric selectors
  do not prove a particular bit. A concatenated assignment reports the starting
  line of the assignment, not an index expression as a destination.
- When Vivado names a DSP like an ordinary register, supply the parent
  cell's `REF_NAME` explicitly, for example
  `sbgraph -primitive DSP48E2 locate 'prod_q_reg[0]/A[13]'`.
  The stream field is `Primitive`. This restricts the lookup to known
  ports of that type and checks bit ranges. An unknown type is an error;
  an unrecognized port stays in the tail without a signal candidate.
  A connected child still wins and marks a conflict with a supplied
  pin interpretation as ambiguous. Omit the option for bare cells.
  The port lists in `vivado.go` are not a complete device library.
- Scalar and indexed registers accept the same replica suffixes: `_rep`,
  `_rep__6`, `_replica` and `_replica_3`. Examples include `foo_reg_rep/C`,
  `foo_reg[3]_rep__6/Q` and `cmd_q_reg[epoch][10]/D`. If both a scalar
  replica's literal name and its base resolve, both remain candidates.
  The path, terminal spelling and pin stay intact. Only the source lookup
  uses `foo` or `cmd_q`. Intermediate components still require numeric indices.
- Indexed synthesis logic such as `word_reg[2]_i_1`, `bus[ready]_INST_0`
  and `word_reg[2]_rep__3_i_1` is retained as an opaque terminal cell.
  `Location.Opaque` means that the spelling was accepted, not that a
  source register was found. No suffix is peeled to invent a candidate.
  For stream lookups, include the same source text and build flags with
  cached HDL facts. Refresh old facts before using the updated parser.
- If ordinary lookup fails for `FSM_sequential_st_reg[1]_rep/D`, locate
  can suggest `st` in the resolved module. It requires one declaration and
  at least one write under the supplied build flags. Set `-D` and `-U` for
  conditional code. Unspecified branches may both be visible.
  `Location.Inferred` marks this state variable hint. Synthesis can change
  state encoding, so the bit mapping remains unknown. Check `Recovered`
  on each instance for parser recovery.
- `Flow` shows candidate declarations and writes in the selected module,
  using the literal cell name or common register, replica and memory
  suffixes. These are source hints, not elaboration. Check the scope,
  competing definitions, omitted hierarchy and bit selections. A
  synthesized cell can be renamed, combined, duplicated or vendor-owned.

Join the result back to the original path in the tool report. Take fanout,
placement and delay from that report. The lookup does not open a checkpoint.

The [Vivado example](examples/vivado/README.md) uses `sbgraph -json locate`
to trace both ends of a timing path to RTL declarations and writes. It
includes a synthetic report and a small design so you can try it without
Vivado.

## Execution

The directory command accepts 32,768 supported files, 50,000 entries,
1 GiB of source, 32 MB per file, 600,000 definitions, five million calls
and four million edges. Its deadline is 300 seconds. Per-file parser
limits still apply. A full kernel graph may require over 1 GiB of RAM.
Use `-bounded` as the first option for the sandbox profile also used by
`--stream` (2,048 files, 32 MB, 80,000 definitions, 400,000 calls,
250,000 edges, 4 MiB of JSON and 75 seconds). Queries and outlines skip edge
construction. A malformed Go file is named and skipped when usable files
remain. Narrow the root if a project-wide limit is reached.

Limit errors on stderr identify the guard, the first observed count and the
configured limit. File and line information appear when available. For example,

```text
sbgraph: graph limit exceeded [syntax_depth]: observed 513, limit 512 at "design.sv":3
```

The named Tree-sitter walk allows 512 levels and stopped at 513.
Error recovery can add syntax nodes without corresponding logic levels. The full depth is unknown.
Both profiles enforce this per-file guard. If the expression belongs to an
inactive branch, pass the build's explicit flags (for example, `-U CHECKS`).
Unspecified conditions leave both branches visible. `-limit` affects ranked
results only. Other identifiers distinguish `file_bytes` from aggregate
`source_bytes`, `file_definitions` from `definitions`, and `link_comparisons`
from `edges`. A timeout reports `[deadline]` and exits with status 124.

The `--stream` mode reads path labels from stdin without opening them.
On OpenBSD it pledges stdio. A Linux caller supplies its own sandbox.
Sourcebook uses a separate stream-only build with smaller limits and
caches compressed parse facts within one turn. The directory command
takes a fresh snapshot on each invocation.

## License

[MIT](LICENSE). Originally developed for Sourcebook. Dependencies retain
their own licenses. See [go.mod](go.mod) for the exact grammar versions.
