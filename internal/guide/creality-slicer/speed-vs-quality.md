# Speed versus quality

Creality Print 7.2, 7.3 or 8.0 on the K2 family. You trade time against detail and strength; the presets already pick sensible points.

## The quick way: pick another process preset

The K2 0.4 nozzle has processes for 0.08, 0.12, 0.16, 0.20, 0.24 and 0.28 mm layers. A taller layer is the fastest way to save time: 0.28 takes roughly two thirds of the time of 0.20 on most parts, at a visible cost in surface. Switch with set_presets (`process`), keeping your project changes with `keep_changes` true.

Compare two presets before you commit: get_preset with `compare_to` lists only the differences.

## Compare real slices

To see what a choice costs in time and filament, slice it both ways with compare_slices:

```json
{"project": "bracket", "variants": [{"name": "fine", "process": "0.16mm Standard @Creality K2 0.4 nozzle"}, {"name": "light", "values": {"sparse_infill_density": "10%"}}]}
```

The project as it is now is always the first row. Nothing in the project changes, and the reply gives the call that keeps each variant. Each variant is a full slice, so compare the two or three options that matter. For `print_sequence` `by object`, which can save most of the purge when each object has one filament, add `"arrange": true` to the variant: objects need wide gaps. The numbers do not show strength or surface: say what each variant gives up.

## Where the time goes

Call get_slice_report with `section` `time` before you change anything: it splits the print time over walls, infill, travel, filament changes and the rest, with the grams and the average speed of each. Work on the largest lines; halving a line of 4% saves 2%.

| Large line | What answers to it |
|---|---|
| Sparse infill | `sparse_infill_density`, `sparse_infill_pattern`, `sparse_infill_speed` |
| Internal solid infill | `top_shell_layers`, `bottom_shell_layers`, `internal_solid_infill_speed` |
| Outer wall, Inner wall | `layer_height`, `wall_loops`, then the wall speeds |
| Top or Bottom surface | `top_surface_speed`, `initial_layer_infill_speed` |
| Bridge, Internal Bridge | `bridge_speed`, `internal_bridge_speed` |
| Support | see `supports` |
| Travel, Retraction | many small islands: turn the part, or print fewer at once |
| Filament change, Prime tower | fewer changes, see `multicolor-cfs` |
| Gap infill | `gap_infill_speed`; thin walls and narrow gaps cause it |
| Floating vertical shell | `ensure_vertical_shell_thickness`; comes with sloped walls |
| Overhang wall, Brim | small on most parts; leave them |
| Start, end and custom G-code | fixed per print: put more parts on one plate |
| Chamber heating | nothing: about 12 minutes that the slicer adds to its estimate for a hot chamber (ABS, ASA), the same at 50 and 60 C |

An average speed far under the speed setting usually means short moves, the flow limit or the slow-down for cooling (`slow_down_layer_time`), and then a higher speed setting does not help. The first layer and overhangs have speeds of their own.

Colour changes are expensive on the K2: each swap costs purge and travel to the prime tower. A multi-colour job with many swaps can take longer than the printing itself. Group colours by height where you can, and keep the number of changes down.

## Knobs that save time

- Fewer walls (`wall_loops`) and lower `sparse_infill_density` where strength allows.
- Taller `layer_height`, or a height range with thick layers in plain regions (set_height_ranges).
- Sparse infill patterns that print fast (`grid`, `lightning`).
- Prime tower size (`prime_tower_width`, `prime_volume`) for multi-colour jobs: a smaller tower saves filament and time, but too small a tower primes poorly.

## Knobs that cost quality when raised

Feed speeds: `outer_wall_speed`, `inner_wall_speed`, `sparse_infill_speed`, `travel_speed`. Raising the wall speeds gives more ringing and rougher surfaces. Infill speed can go up cheaply until the filament's flow limit is reached.

## The flow limit

`filament_max_volumetric_speed` (in the filament preset, mm^3/s) caps how fast plastic can melt. If a speed setting asks for more flow than the limit, the slicer slows the move. Raising a speed above what the limit allows changes nothing; raising the limit beyond what the hot end can melt gives under-extrusion. PLA on the K2 is comfortable at high values; PETG and ABS take lower ones.

## Acceleration and jerk

In 7.2 these are mostly locked or clamped to what the machine supports. You cannot buy speed there; do not try to override them.

## Slow for no visible reason

A low `filament_max_volumetric_speed` in the filament preset is the usual reason a print is slower than expected. Read it with get_preset and compare it with the speeds in the sliced result (get_slice_report `section` `time`).

## Recipes

Draft: the `0.28mm Standard` process with

```json
{"project": "prototype", "values": {"wall_loops": 2, "sparse_infill_density": "10%", "sparse_infill_pattern": "lightning"}}
```

Quality: the `0.12mm Standard` process and `outer_wall_speed` 40.

## Check

After slicing, compare `time_s` and `total_g`. If time did not fall as expected, look at the `time` section and the number of tool changes first; compare_slices lists the features that gained or lost time.
