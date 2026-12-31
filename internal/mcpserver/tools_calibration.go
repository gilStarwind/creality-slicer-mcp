package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sairaph/creality-slicer-mcp/internal/projects"
)

type calibrationInput struct {
	Test              string             `json:"test"`
	Filament          string             `json:"filament"`
	Start             *float64           `json:"start,omitempty"`
	End               *float64           `json:"end,omitempty"`
	Step              *float64           `json:"step,omitempty"`
	Results           map[string]float64 `json:"results,omitempty"`
	Name              *string            `json:"name,omitempty"`
	Printer           *string            `json:"printer,omitempty"`
	Process           *string            `json:"process,omitempty"`
	Colour            *string            `json:"colour,omitempty"`
	BedType           *string            `json:"bed_type,omitempty"`
	IncludeScreenshot *bool              `json:"include_screenshot,omitempty"`
}

type calibrationBandFront struct {
	Value  float64 `yaml:"value"`
	FromZ  float64 `yaml:"from_z"`
	ToZ    float64 `yaml:"to_z"`
	Object string  `yaml:"object,omitempty"`
}

type calibrationFront struct {
	baseFront `yaml:",inline"`
	Test      string                 `yaml:"test"`
	Setting   string                 `yaml:"setting"`
	Preset    float64                `yaml:"preset_value"`
	Results   map[string]float64     `yaml:"results,omitempty"`
	Printer   string                 `yaml:"printer"`
	Filaments []filamentFront        `yaml:"filaments"`
	Values    []calibrationBandFront `yaml:"values"`
}

// calibrationText is what the reply says about one test.
type calibrationText struct {
	what, unit, read string
}

var calibrationTexts = map[string]calibrationText{
	projects.CalTemperature: {
		"a tower that is hottest at the bottom", "C",
		"Look for the block with the cleanest bridge and overhang, no strings between the two cones and a good surface. Then try to break the tower by hand: a block that splits easily between layers was too cold. Between two good blocks take the hotter one for strength. The nozzle needs a few layers to reach each new temperature, so judge the upper half of a block.",
	},
	projects.CalFlow: {
		"one tile per flow ratio, the lowest at the front left, rising to the right and then to the back", "",
		"Compare the large flat top of the tiles, by light from the side and with a fingernail. Gaps between the lines mean too little flow, ridges and a rough feel too much. Take the smoothest tile; its number is the new flow ratio itself. For a finer answer repeat the test around it with step 0.01.",
	},
	projects.CalPressureAdvance: {
		"a hollow square tower, the lowest value at the bottom", "",
		"Look at the two front corners and the walls next to them. Bulging corners mean the value is too low; rounded corners or thin, starved walls beside them mean it is too high. Take the band with the sharpest corner and even walls. The ridge at the back hides the seam; ignore it. If all bands look the same, the printer may be using its own value: do not trust that print.",
	},
	projects.CalMaxFlow: {
		"a tower with a single wall that prints faster from band to band", "mm3/s",
		"Look at the two long sides from the bottom up. Find the first band where the wall turns matt, rough, thin or shows gaps. Take the value of the last clean band and go 10% lower, so there is a margin. If every band is clean, repeat with a higher end. Soft, sagging or glossy walls high up come from heat, not from the limit: gaps and thin or matt walls are the limit. The result holds for the nozzle temperature of this print; repeat the test when that changes. Stop the print when the extruder clicks or the wall fails: the bands above only get worse.",
	},
}

// calNum prints a tested value with every digit it has: pressure advance steps
// are smaller than the two decimals num keeps.
func calNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func (s *Server) createCalibration(ctx context.Context, _ *mcp.CallToolRequest, in calibrationInput) (*mcp.CallToolResult, any, error) {
	be, fail := s.projectsOrFail(ctx)
	if fail != nil {
		return fail, nil, nil
	}
	c, err := be.Store.CreateCalibration(projects.CalibrationRequest{
		Test: in.Test, Name: deref(in.Name), Printer: deref(in.Printer), Process: deref(in.Process), BedType: deref(in.BedType),
		Filament: projects.FilamentSpec{Preset: strings.TrimSpace(in.Filament), Colour: strings.TrimSpace(deref(in.Colour))},
		Start:    in.Start, End: in.End, Step: in.Step, Results: in.Results,
	})
	if err != nil {
		return projFailure(err), nil, nil
	}
	text := calibrationTexts[c.Test]
	unit := ""
	if text.unit != "" {
		unit = " " + text.unit
	}
	front := calibrationFront{baseFront: base(c.Info), Test: c.Test, Setting: c.Setting, Preset: c.Preset, Results: in.Results, Printer: c.Info.Printer, Filaments: filamentsFront(c.Info)}
	var b strings.Builder
	fmt.Fprintf(&b, "Made the %s test as project `%s`: %s. Nothing is sliced or printed yet.\n\n", strings.ReplaceAll(c.Test, "_", " "), c.Info.ID, text.what)
	fmt.Fprintf(&b, "Printer `%s`, filament `%s`; the preset has %s %s%s.", c.Info.Printer, strings.TrimSpace(in.Filament), c.Setting, calNum(c.Preset), unit)
	for i, k := range slices.Sorted(maps.Keys(in.Results)) {
		if i == 0 {
			b.WriteString(" The test starts from your results instead:")
		} else {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, " %s %s", k, calNum(in.Results[k]))
	}
	if len(in.Results) > 0 {
		b.WriteString(".")
	}
	b.WriteString("\n\n")
	if c.Test == projects.CalFlow {
		b.WriteString("Each tile carries its value as a raised number (object | value):\n")
	} else {
		b.WriteString("Each band carries its value as a raised number on the front (height mm | value):\n")
	}
	for _, x := range c.Bands {
		front.Values = append(front.Values, calibrationBandFront{Value: x.Value, FromZ: x.From, ToZ: x.To, Object: x.Object})
		where := x.Object
		if where == "" {
			where = num(x.From) + " to " + num(x.To)
		}
		fmt.Fprintf(&b, "%s | %s%s\n", where, calNum(x.Value), unit)
	}
	fmt.Fprintf(&b, "\nHow to read it: %s\n", text.read)
	values := map[string]any{c.Setting: c.Bands[len(c.Bands)/2].Value}
	switch c.Test {
	case projects.CalPressureAdvance:
		values["enable_pressure_advance"] = true
	case projects.CalTemperature:
		values["nozzle_temperature_initial_layer"] = values[c.Setting]
	}
	call, _ := json.Marshal(map[string]any{"project": "your-project", "values": values})
	fmt.Fprintf(&b, "\nThe result goes into %s. In a project that prints with this filament (not in this test project) call update_settings with %s, with your value in place of the example. In a project with several filaments give a list with one value per slot. For the next test pass it to create_calibration in results. To keep it for good, save it in a user filament preset in Creality Print.\n", c.Setting, call)
	for _, n := range c.Notes {
		fmt.Fprintf(&b, "\nNote: %s\n", n)
	}
	if c.Info.BedTypeFromApp && len(c.Info.Plates) > 0 {
		fmt.Fprintf(&b, "\nBed type: %s (the bed Creality Print last used for this printer). Pass bed_type to choose another.\n", c.Info.Plates[0].BedType)
	}
	var ws []string
	for _, w := range c.Info.Warnings {
		ws = append(ws, w.Message)
	}
	writeWarnings(&b, ws)
	return s.withScreenshot(be, successResult(front, nextLine(strings.TrimRight(b.String(), "\n"), "slice_project with {\"project\": \""+c.Info.ID+"\"}.")), in.IncludeScreenshot, c.Info.ID, 1, nil, false), nil, nil
}
