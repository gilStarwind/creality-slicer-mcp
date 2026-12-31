# K2 Plus: printer facts, presets, chamber, purge

Read from Creality's own presets and from sliced G-code (Creality Print 8.0, 0.4 nozzle). The K2 Plus is a different model from the K2 and K2 Combo (see `k2-combo`): G-code sliced for one must not be printed on the other.

## Pick the printer

Every preset name carries the printer. Use `Creality K2 Plus 0.4 nozzle` (or 0.2, 0.6, 0.8) with process and filament presets that end in the same name:

```json
{"name": "bracket", "printer": "Creality K2 Plus 0.4 nozzle", "filaments": [{"preset": "Hyper PLA @Creality K2 Plus 0.4 nozzle", "colour": "#FFFFFF"}]}
```

get_slicer_status shows the server's default printer. When it is a K2 Plus, `printer` can be left out. When it is not, name the K2 Plus in create_project and list_presets every time; the user can change the default with the `CREALITY_SLICER_MCP_PRINTER` setting of this server.

A project made for the K2 moves over with set_presets: give `printer`, `process` and every filament together, then check the layout, because the bed is larger.

## The machine

- Build volume 350 x 350 x 350 mm, against 260 for the K2.
- The presets allow 30000 mm/s2 of acceleration (K2: 20000).
- Klipper firmware, and the same CFS slots and spool matching as the K2 Combo: `multicolor-cfs` applies, except for the purge below.

## Presets for the 0.4 nozzle

- Process, `<height>mm Standard`: 0.08, 0.12, 0.16, 0.20 (default), 0.24, 0.28. Also `0.20mm Strength`, `0.20mm High Quality`, `0.20mm SpecialFilament` and `0.08mm HueForge`.
- Filament: about 100, the default is `Hyper PLA`. list_presets with `filament_type` narrows them.
- The other nozzles have five or six process presets each, and fewer filaments.

## Chamber

The chamber target belongs to the filament preset: `chamber_temperature`, used when `activate_chamber_temp_control` is on. The G-code sets it with `M141` at the layer in `activate_chamber_layer` and turns it off at the end. Many presets, `Hyper PLA` and `Hyper ABS` among them, give layer 2, so the first layer prints without a target. It does not wait for the chamber to get there (no `M191`).

| Material | Chamber target in the presets |
| --- | --- |
| PLA, PETG, TPU, PA | mostly 35 C |
| PET-CF | 35 to 40 C |
| ABS, ASA | mostly 50 C, `CR-ABS` 60 C |
| PC, PAHT-CF, PPA-CF | 50 C |
| PPS-CF | 50 to 60 C |

Some third-party presets set no target; read the value with get_preset and `keys`. For a large ABS, ASA or PC part, tell the user to let the chamber warm up before the print starts: a print that begins cold can still warp.

## Materials

- PLA family, PETG and TPU print as on the K2. TPU is slow: its presets allow 2 to 3 mm3/s, against 23 for `Hyper PLA`.
- ABS, ASA and PC: see the chamber advice above.
- Fibre-filled nylon, PET-CF and PPS-CF have presets, with nozzle temperatures of 270 to 330 C. Check that the filament is dry and the plate suits it.
- Plate types differ per filament: a first-layer bed temperature of 0 means the filament does not support that plate (`Generic PC-CF` on the Cool Plate, for example). Replies show it for each filament.

## Purge

On the K2 the printer's firmware purges by itself. On the K2 Plus the slicer writes the purge into the G-code (`multicolor_method` is 1), so its settings really decide the waste:

- Every print starts with a purge of about 270 mm of filament (about 0.8 g of PLA), also with one colour. It is part of the weight in the slice reply, which also names it as the start purge.
- Every filament change purges the amount in the flush matrix times `flush_multiplier`. In a test with black and white PLA that was about 0.8 g per change: 81 g for 100 changes, with two parts of a few grams each.
- To waste less: fewer changes first (print by object, or put one colour per plate), then a lower `flush_multiplier` with set_presets. Too low shows as colour bleeding, most of all from dark to light.

The slice report counts both, from the purge moves in the G-code: the flush and the `Purge waste` line have the purge of the filament changes, and the start purge stands apart because no setting of the plate changes it. A one-colour plate shows only the start purge. A plate sliced with an older version of this server keeps its old report, with a flush of 0: slice it again.
