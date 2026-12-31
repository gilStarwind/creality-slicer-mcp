# Calibration

Tune one filament on one printer and nozzle. create_calibration makes the test prints as normal projects; the numbers you read off them go into the filament settings.

## The tests

Do them in this order, because each result affects the next. Pass what you found to the next create_calibration in `results`, or save it in a user filament preset in the app and give that as `filament`.

| `test` | Print | Pick | Result goes into |
| --- | --- | --- | --- |
| `temperature` | Tower of blocks, hottest at the bottom | The block with the cleanest bridge and overhang, few strings, layers that do not split | `nozzle_temperature` |
| `flow` | One tile per value, lowest at the front left | The tile with the smoothest top (gaps: too little, ridges: too much) | `filament_flow_ratio` |
| `pressure_advance` | Hollow square tower, lowest at the bottom | The band with the sharpest front corners (bulging: too low, rounded or thin: too high) | `pressure_advance` with `enable_pressure_advance` |
| `max_flow` | Single wall that prints faster band by band | The last clean band, less 10% | `filament_max_volumetric_speed` |

Every value is a raised number on its block, tile or band. The number is the value itself: nothing to calculate.

```json
{"test": "temperature", "filament": "Hyper PLA @Creality K2 Plus 0.4 nozzle", "printer": "Creality K2 Plus 0.4 nozzle"}
```

The next test then carries that result:

```json
{"test": "flow", "filament": "Hyper PLA @Creality K2 Plus 0.4 nozzle", "printer": "Creality K2 Plus 0.4 nozzle", "results": {"nozzle_temperature": 215}}
```

Then slice_project, and hand off as in `start`. Without `start`, `end` and `step` the values surround the preset's own. For a finer answer repeat with a small step around the best value, for example flow 0.94 to 0.98 in steps of 0.01.

- Temperatures stay within the filament preset's range and the printer's limit; more is refused. A preset whose range does not hold its own temperature gets 20 C around that temperature.
- `pressure_advance` needs a printer with Klipper firmware (the K2 family). If all bands look the same, the printer may be using its own value: do not trust that print. Many presets leave pressure advance off, so normal prints use the printer's own value until you set a result.
- `max_flow`: stay near the printer and stop it when the extruder clicks or the wall fails. The result holds for the temperature it was printed at.
- Leave the test project's settings and layers alone. Never change the flow ratio or the flow limit in it: the values were worked out from them and every number would be wrong. Put earlier results in with `results`.
- Turn off the printer's own flow and pressure advance calibration for these prints.
- The tests were checked in the G-code of Creality Print 8.0 on macOS for the K2 Plus. They use nothing special to it, so 7.2, 7.3 and Windows should work too, but were not tried.

## Using the results

If the tuned preset exists on this computer (saved in the app), pick it with set_presets and a `filaments` entry. It shows in list_presets with `source` `user`.

Or set the numbers for one project. These filament keys are per filament slot. At project scope a list gives one value per slot (its length must equal the number of project filaments) and a single value is applied to every slot:

```json
{"project": "bracket", "values": {"filament_flow_ratio": [0.96], "enable_pressure_advance": [true], "pressure_advance": [0.035]}}
```

Send that to update_settings. describe_setting shows the valid range of each key.

## What only the app offers

The Calibration menu in Creality Print has its own versions of these tests, and tests for retraction and vertical ripple (VFA) that this server does not make.

## Printer-side calibration

The K2 can run its own tests when a job starts. In Creality Print's send dialog these appear as automatic pressure advance and flow ratio calibration flags. They run on a test disc before the print and store what they find on the printer.

- Use the original textured plate for them, not other surfaces.
- Turn them off again afterwards; routine prints do not need them.
- Bed levelling can run on the first print after power-up regardless of the flags.

This server hands the printer plain G-code; the flags belong to the app's own send path and to the printer's screen.

## New filament checklist

1. Start from a Generic preset of the same type (see `k2-combo`); the type must match the loaded spool.
2. Dry the spool.
3. Run the temperature, flow, pressure advance and flow limit tests.
4. Save the numbers in a user filament preset in the app, then use it here.
5. Slice a small part and inspect one layer with get_slice_report.

## Limits

Do not invent numbers: take them from a print. A flow ratio far from 1.0 or a pressure advance far from the preset's value usually means a mechanical problem.
