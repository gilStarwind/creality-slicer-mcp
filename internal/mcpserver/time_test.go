package mcpserver

import (
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/gcodeinfo"
	"github.com/sairaph/creality-slicer-mcp/internal/projects"
)

func TestSliceReportSaysWhereTheTimeGoes(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.withModel(t, "Cube")
	contains(t, "slice", pf.ok(t, "slice_project", map[string]any{"project": id, "background": false}), "Where the time goes (plate | largest parts):\n1 | ")
	contains(t, "summary", pf.ok(t, "get_slice_report", map[string]any{"project": id}), "Where the time goes: ", "section time, filaments")
	out := pf.ok(t, "get_slice_report", map[string]any{"project": id, "section": "time"})
	contains(t, "time", out, "Plate 1 prints for 1m 5s", "what | time | share | filament g | average speed mm/s\n", "\nOuter wall | ", "close, not exact", "compare_slices")
	if frontOf(t, out)["section"] != "time" {
		t.Errorf("front %v", frontOf(t, out))
	}
}

func TestTimeSection(t *testing.T) {
	p := projects.PlateResult{Plate: 2, TimeSeconds: 1000, Times: []projects.TimePart{
		{Feature: "Outer wall", Seconds: 600, Grams: 12.34, LenMM: 60000},
		{Feature: gcodeinfo.TimeChamber, Seconds: 330},
		{Feature: gcodeinfo.TimeTravel, Seconds: 65, LenMM: 19500},
		{Feature: "Gap infill", Seconds: 5, Grams: 0.01, LenMM: 100},
	}}
	out := timeSection(p)
	contains(t, "section", out, "Plate 2 prints for 16m 40s", "Outer wall | 10m 00s | 60% | 12.3 | 100\n", "Chamber heating | 5m 30s | 33% | - | -\n",
		"Travel | 1m 05s | 6% | - | 300\n", "Gap infill | 5.0 s | under 1% | - | 20\n", "Chamber heating is a fixed allowance")
	if strings.Contains(out, "Retraction") || strings.Contains(out, "Filament change") {
		t.Errorf("a note about a line that is not there:\n%s", out)
	}
	if got := timeLine(p); got != "Outer wall 60%, Chamber heating 33%, Travel 6%" {
		t.Errorf("line %q", got)
	}
	if none := timeSection(projects.PlateResult{Plate: 1}); !strings.Contains(none, "no moves") || timeLine(projects.PlateResult{}) != "" {
		t.Errorf("without a split: %q", none)
	}
}
