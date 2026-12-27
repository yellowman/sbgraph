# sbgraph

Find definitions, trace callers and inspect a change across a source tree.
sbgraph builds the graph in memory and writes text or JSON to stdout. It
does not run the project, create an index on disk or contact a server.

## Build

Use Go 1.25 or later and a C compiler for the embedded Tree-sitter grammars.
Build from a checkout so Go applies the pinned Swift module replacement.

```sh
git clone https://github.com/yellowman/sbgraph.git
cd sbgraph
go test ./...
go build -trimpath -o sbgraph .
./sbgraph callers goType
go install .
```

## Commands

```sh
sbgraph outline
sbgraph -root src query parse
sbgraph callers parse
sbgraph -json callees main
sbgraph -depth 8 impact parse
sbgraph -D DEBUG -U TRACE -I include dependencies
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
output directories. It stops above 50,000 directory entries, 200 source files
or 8 MB of source. Run inside a sandbox when reading untrusted projects.

## Coverage

| Input | Reader |
| --- | --- |
| C and C headers | Token scanner, including static inline header candidates |
| C++, JavaScript (including JSX, MJS and CJS), Java | Tree-sitter |
| Python, Ruby, Perl, Ada, Fortran | Tree-sitter |
| TypeScript and TSX, Rust, C#, PHP, Kotlin, Lua, Bash, Zig | Tree-sitter |
| SQL | Tree-sitter functions, tables, views and references |
| Verilog and SystemVerilog | Tree-sitter modules, instances, functions and tasks |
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
the same generated release. Keep the raw-string and method tests when updating.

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
`Depth` and `IncludePaths`.

## Questions

| Example tool arguments | Result |
| --- | --- |
| `{"action":"dependencies","path":"src/main.c"}` | Direct incoming and outgoing file links from imports, includes and resolved calls within the index |
| `{"action":"flow","symbol":"value","path":"src/main.c"}` | Reads, writes, simple derived variables, arguments and returns with source lines |
| `{"action":"impact","symbol":"save","depth":8}` | Direct and indirect callers, with cycle detection |
| `{"action":"callees","symbol":"init","defines":["DEBUG","!TRACE"],"include_paths":["include"]}` | Candidates with explicit build choices |

By default the index considers all branches. Simple C `#ifdef`, `#ifndef`,
`#if defined(NAME)` and Go `//go:build` conditions use supplied flags.
Unknown conditions keep both alternatives. Include paths are relative labels
in the input. No compiler, build script or workspace command runs. Quoted
source and supplementary text searches can still show inactive lines.

Use the evidence label on each edge. A file-local target or an included
definition has scope evidence. Matching arity narrows Java and C# overloads.
Receiver, constructor, callback and macro labels describe inferences. A
by-name match alone has no type guarantee. Ambiguous targets, unverified
headers and unknown receivers deserve a source check.

Flow follows simple assignments within a function, in source order, up to
128 derived names and 400 sites. Reassignment ends a dependency. Branches,
heap aliases, multiline expressions, same-line functions, comments and
language-specific syntax can mislead the token scan. No whole-program
data-flow or runtime ordering is implied. SQL and HDL edges can represent
structural references. The HDL readers do not elaborate a design.

## Execution

Sourcebook runs one helper per request, sends one JSON source file per line
through stdin and reads one bounded JSON result. Paths identify files in the
stream. In stream mode the parser never opens them. On Linux the service launches the helper
inside the isolated worker after dropping capabilities. On OpenBSD the helper
pledges stdio before it reads input. Running the binary directly on Linux
does not create a sandbox.

The first record selects the action and symbol. Query and outline skip edge
construction. Caller and callee lookups keep the requested edges. Impact
keeps five incoming levels by default, adjustable from one to twelve. The service receives compact node indices and
stores only the needed direction. A request can cover 200 files, 8 MB of
source, 30,000 definitions and 100,000 calls or edges. The output cap is 4 MiB.
The helper exits after 14 seconds to leave time for text search. A malformed Go file is named and skipped if other files remain usable.
An over-limit graph falls back to text search. The 96 MiB Go heap target is a soft limit.
Native grammar allocations also count against the worker process limit.

During a turn Sourcebook hashes each file again on every lookup. The turn
retains at most 400 compressed entries and 512 KiB of encoded payload. Keys
include the workspace path, content, defines and whether calls were parsed.
Only the confined helper decompresses facts, with a 2 MiB per-file ceiling.
The helper rebuilds links after edits, deletions or path changes. The cache
never goes into chat, PostgreSQL or a shared directory.

## License

[MIT](LICENSE). Originally developed for Sourcebook. Dependencies retain
their own licenses. See [go.mod](go.mod) for the exact grammar versions.
