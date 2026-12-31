# Several plates in one project

Creality Print 7.2, 7.3 or 8.0. A project can hold many plates, each a separate print of up to a bed's worth of objects. The K2 bed is a 260 mm square, the K2 Plus bed 350 mm. Positions in every tool are relative to the plate the object is on: x and y run from the plate's own corner, the same on every plate (moving an object to another plate keeps its position); the prime tower position is plate-relative too.

## Add and arrange

manage_plates does all plate work:

```json
{"project": "kit", "action": "add", "name": "second batch"}
```

`action` is `add`, `remove`, `rename`, `lock`, `unlock` or `set`. Removing a plate that still holds objects is refused: move or remove the objects first.

Put an object on a plate with add_model (`plate`) or update_object (`plate`). If an object does not fit, add_model says so and suggests another plate or a smaller scale. It never moves what is on the plate already.

## Per-plate settings

Only a few keys are per plate, set with `action` `set` and `values`: `curr_bed_type` (the bed surface: `Cool Plate`, `Textured PEI Plate` and so on), `print_sequence` (`by layer` or `by object`), `first_layer_print_sequence`, `other_layers_print_sequence`, `spiral_mode`.

```json
{"project": "kit", "action": "set", "plate": 2, "values": {"print_sequence": "by object"}}
```

`by object` prints one object completely, then the next. It needs extruder clearance between objects (the printer's `extruder_clearance_radius`, plus the height rules for the rod and lid): get_project warns when objects are closer than the distance needed and says how far apart they must be, and slice_project with `arrange` true packs the plate with that clearance. `by layer` is the default and needs no clearance, but with two or more filaments on one plate it crashes the 7.2 slicer, so on 7.2 use it only for a single filament; on 7.3 it works with any number.

Pick the bed surface that the filament allows: a filament not permitted on a plate's bed type fails the slice (exit code -61).

## Slicing

slice_project with `plate` 0 slices every plate; `plate` N slices one. The result lists one G-code file per plate, named `plate_N.gcode` in the project folder, with the summary of each. Send them to the printer one at a time: each has its own `upload_name` in the handoff.

`arrange` true makes the tools re-pack the objects of the plate and save the new positions in the project. They keep 5 mm between objects and 10 mm to the bed edge:

1. Side by side, each object as a box. Nothing is turned.
2. Only when that does not fit: by outline, so small parts go into notches and holes of larger ones, and at last turned about Z in steps of 90 or 15 degrees. The reply names every turned object. Give add_model a `rotation` to keep new copies as they are; `arrange` may turn any object, so check a layer line direction or seam side that matters.

Outlines are not used when printing `by object`, and an object with supports, a raft or its own skirt keeps its whole box. Switch those on before you arrange: check_project warns when they are added to a plate that is packed already. In a mesh with missing faces holes count as filled. When you open such a plate in the app it may say that an object is too close to others: it compares shapes without their notches and holes. The slicer still slices the plate. Parts inside each other are harder to take off the bed.

The plate lock is ignored by `arrange`: `lock` only marks the plate for the app, which skips locked plates when it arranges. Keep a finished layout by not asking for `arrange`.

```json
{"project": "kit", "action": "lock", "plate": 1}
```

## Reporting

get_slice_report has a `plate` parameter; the default is plate 1. Totals across plates are yours to add: sum `total_g` and `time_s` from each plate's summary.

## Things to know

- Each plate is a separate print job for the printer: a multi-colour project with several plates needs its own spool check per plate.
- Changing a plate marks its earlier slice as stale (the files stay, reports say so); slice again.
- Plate numbers start at 1.
