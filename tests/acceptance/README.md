# Acceptance harness

`run.py` drives the installed `creality-slicer-mcp` binary over MCP stdio, builds throwaway projects, slices them with the real Creality Print and checks the replies and the G-code. It covers the printing scenarios of a K2 Plus with a single CFS (ABS in T1A, PLA in T1C/T1D), the 0.4, 0.6 and 0.8 nozzles, bed types, build-volume limits, fan keys and failure paths.

It never replaces the Go tests. `go test` must never run the real slicer (see AGENTS.md), so this is a separate, manual script: it is not named `*_test.go` and needs no Go changes.

A separate read-only check of a real printer, `printer_readonly.py`, lives next to it. It is a different tool with its own rules; `run.py` never contacts a printer.

## Prerequisites

- The installed product binary (default `~/.creality-slicer-mcp/bin/creality-slicer-mcp`, with `.exe` appended on Windows; override with `CSS_BIN` or `--bin`).
- Creality Print 7.2, 7.3 or 8.0 installed on this computer.
- `python3` (3.8 or newer); standard library only.
- The K2 Plus presets (`Creality K2 Plus 0.4 nozzle`, `0.6`, `0.8`). The family name is `--printer-family` (default `Creality K2 Plus`); presets must be called `<family> <nozzle> nozzle`, and the error says which family was required. The baseline bed-size check (350) applies to the default family only; the size scenarios read the bed side and printable height from the G-code header (`printable_area`, `printable_height`) of a one-cube probe slice and scale their cases from it (edge cube at side-20, prism at height-10, oversize at about 8/7 of the side), so another family needs no code change. The CFS scenarios assume the catalog ids of Hyper ABS (`03001`) and Generic PLA (`00001`); pass `--abs-catalog ID` and `--pla-catalog ID` for a family that carries other ids. Filament presets are discovered with `list_presets`, never hardcoded. Printer, process and system filament presets are hard prerequisites: when one is not found the scenario is an ERROR (harness error) and the run exits 2. Only optional things (a user preset, a missing optional tool, v72 crash notes) are SKIPPED.

## Safety rules

1. Every project it creates is named `acc-...` and is always deleted in a `finally` block, also on Ctrl-C or SIGTERM (`delete_project` with `confirm` equal to the id). Projects that existed before the run are never touched; stale `acc-` projects from an earlier crashed run are only reported.
2. It never touches, signals or kills any Creality Print process. A Creality Print window that is already open is fine. The only process it ever stops is the product binary it started itself (and the `cancel` scenario only cancels a slice job of that product).
3. It never contacts a printer.
4. Models are 20 mm ASCII STL cubes (plus a few boxes) written to a temporary folder that is removed at the end.
5. Cleanup is crash-proof: for every scenario it lists `get_slice_status`, cancels any running job of that scenario's own projects (the job id need not be known), waits briefly and deletes (one retry on a "being sliced" conflict). If the server process died, a fresh one is started for the deletes and for the next scenarios; only ids recorded from `create_project` replies are ever deleted.
6. Each scenario has its own timeout, a summary table is printed, and the exit code is 0 only with at least one PASS and no FAIL or ERROR (1 for a FAIL or nothing passing, 2 for a harness error); the final line prints the exit reason.

## Running it

```
python3 tests/acceptance/run.py --list              # list scenarios, starts nothing
python3 tests/acceptance/run.py --only baseline     # one group (or any text in "group/name")
python3 tests/acceptance/run.py --only abs-pla
python3 tests/acceptance/run.py                     # everything (long: it really slices)
```

`python3 tests/acceptance/run.py --selftest` checks the script's own argument plumbing, cleanup logic, per-tool temperature check, signal shield and the client's child cleanup with a fake client (it only spawns a harmless local stub that it stops itself). The Creality Print dialect (v72, v73 or v80) is printed at the start; on 7.2 the scenarios with two or more filaments printed by layer are SKIPPED (the documented `v72_by_layer_crash`).

Creality Print refuses ABS + PLA printed by layer (`FILAMENTS_DIFFERENT_TEMP`, exit code -62); that is real slicer behaviour. Only `abs-pla/by-layer-refused` slices them by layer and asserts the refusal. Every other ABS + PLA scenario (nozzle `*-abs-pla`, cfs `spools-*`, bed `abs-plus-pla-which-bed-wins`) slices by object with arrange true.

On the K2 / K2 Plus the temperatures are not plain M104/M140: the start G-code runs `M140 S0`, `M104 S0` (a reset) and then `START_PRINT EXTRUDER_TEMP=.. BED_TEMP=..`. The G-code parser reads those macro fields; the first-layer bed temperature is `BED_TEMP`, and per-tool nozzle temperatures of by-object runs come from the later `T<n>` plus `M104` lines.

The `five-spools-one-cfs` and `model-too-tall-for-350` scenarios are OBSERVE only; their notes say `tool did not warn` or `tool warned: ...`.

Options: `--bin PATH`, `--selftest`, `--report PATH` (JSON; by default `acceptance-report.json` in the system temp directory, not the current directory), `--keep-gcode DIR` (copy each G-code there; a one-time warning is printed if copying fails), `--printer-family NAME`, `--abs-catalog ID`, `--pla-catalog ID`, `--only TEXT`, `--list`.

The cfs scenarios assume the catalog ids `03001` (Creality Hyper ABS) and `00001` (Generic PLA); other filaments carry other ids. If `create_project` does not offer the documented `spools` or `bed_type` argument, the scenarios that need it are SKIPPED with that reason. If `get_slicer_status` fails or reports no dialect the run stops at once (exit 2).

At startup it prints the argument names of every tool it uses and stops with a clear message if a required tool or argument is missing. Run a group alone first (for example `--only baseline`) to see that discovery works on your machine.

## Groups

| Group | What it checks |
| --- | --- |
| baseline | 0.4 PLA cube: finished slice, layer count, header nozzle 0.4, bed 350 |
| abs-pla | ABS only, PLA only, ABS+PLA by layer is refused (`by-layer-refused`: slicer_error FILAMENTS_DIFFERENT_TEMP, exit -62), ABS+PLA by object with arrange, a layer-action material change |
| cfs | spools T1A/T1C order and `slot_map`, an undefined spool refused, two PLA spools, five spools, exact vs generic catalog match |
| nozzle | 0.4/0.6/0.8 each with ABS, PLA and ABS+PLA; switching a project 0.4 to 0.6 to 0.8; a user preset on the wrong nozzle |
| bed | every bed type the printer offers (bed temperature vs `first_layer_bed_c`); ABS+PLA bed temperature |
| size | cube near the 350 mm edge, 340 mm tall prism, three cubes by object, an object too large |
| fans | fan keys and M106/M107 counts for ABS vs PLA; settings mentioning exhaust, air, filter, chamber |
| calibration | each `create_calibration` test sliced for real: the G-code has every value at its height or tile (temperature, pressure advance, extruded volume, wall flow) |
| failure | by-object collision (-63), no objects, bad values, cancel a background slice, a model too tall |

## Reading the results

- PASS: every hard check held.
- FAIL: a hard assertion broke, a call failed unexpectedly or the scenario timed out. The notes say which.
- OBSERVE: exploratory. The only hard requirement is that the calls worked; read the notes (warnings, temperatures, purge numbers, what the tool refused) and judge them.
- SKIP: an optional precondition is missing (a user preset, an optional tool); the reason is in the notes.
- ERROR: a hard prerequisite (printer, process or system filament preset) was not found; harness error, exit 2.

Layer counts are taken from the layer markers in the G-code (and the reply's `layers` when present) and allow one layer of tolerance for the first layer height; missing layer data is a FAIL. Nozzle temperature checks compare the G-code with the preset's own nozzle temperature (within 10 degrees); an unknown preset temperature is a FAIL. In the two-filament scenarios the header `nozzle_temperature` entry of T0 and T1 must match the first and second filament presets. A failed check is never hidden by a later skip; the exit code is 0 only with a PASS and no FAIL or ERROR, and a warning is printed when skips outnumber passes.
