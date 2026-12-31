package mcpserver

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sairaph/creality-slicer-mcp/internal/projects"
)

func TestCompareSlicesReply(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.withModel(t, "Cube")
	out := pf.ok(t, "compare_slices", map[string]any{"project": id, "variants": []map[string]any{
		{"name": "fine", "values": map[string]any{"layer_height": 0.12}}, {"values": map[string]any{"wall_loops": 3}},
		{"name": "packed", "arrange": true},
	}})
	front := frontOf(t, out)
	rows, _ := front["variants"].([]any)
	if front["state"] != "finished" || len(rows) != 4 || rows[2].(map[string]any)["same_as_current"] != true {
		t.Fatalf("front %v", front)
	}
	if fine := rows[1].(map[string]any); fine["time_s"] != 65 || fine["time_diff_s"] != 0 || fine["total_g"] != 2 {
		t.Errorf("fine %v", fine)
	}
	contains(t, "compare_slices", out, "current | 1m 5s | 2.0", "fine | 1m 5s (same) | 2.0 (same)", "nothing, the project is already like this",
		`update_settings {"project":"`+id+`","values":{"layer_height":0.12}}`, "keeps no G-code",
		`packed: slice_project {"arrange":true,"plate":1,"project":"`+id+`"}`)
	if front["fastest"] != nil || strings.Contains(out, "Fastest") {
		t.Error("equal variants have no fastest")
	}
	if e := pf.errText(t, "get_slice_report", map[string]any{"project": id}); !strings.Contains(e, "slice_project") {
		t.Errorf("the comparison counts as a slice of the project: %s", e)
	}
	if e := pf.errText(t, "compare_slices", map[string]any{"project": id, "variants": []any{}}); !strings.Contains(e, "variants") {
		t.Errorf("no variants: %s", e)
	}
}

func TestCompareSlicesInTheBackground(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.withModel(t, "Cube")
	args := map[string]any{"project": id, "background": true, "variants": []map[string]any{{"values": map[string]any{"layer_height": 0.12}}}}
	pf.exec.block = make(chan struct{})
	job := frontOf(t, pf.ok(t, "compare_slices", args))["job_id"].(string)
	contains(t, "job list", pf.ok(t, "get_slice_status", nil), job, "running (comparison)")
	pf.finishJob(t, job)
	contains(t, "finished", pf.ok(t, "get_slice_status", map[string]any{"job_id": job}), "layer_height 0.12", "What each variant changes")

	pf.exec.block = make(chan struct{})
	job = frontOf(t, pf.ok(t, "compare_slices", args))["job_id"].(string)
	contains(t, "cancel", pf.ok(t, "get_slice_status", map[string]any{"job_id": job, "cancel": true}), "compare_slices to start it again")
	contains(t, "cancelled", pf.ok(t, "get_slice_status", map[string]any{"job_id": job}), "compare_slices to start it again")
}

func TestCompareReplyNumbers(t *testing.T) {
	row := func(name string, s int, g float64) projects.CompareRow {
		return projects.CompareRow{Name: name, Result: &projects.PlateResult{TimeSeconds: s, TotalG: g, PrimeTowerG: 1, FlushG: 2}}
	}
	failed := projects.CompareRow{Name: "bad|one", Error: &projects.Error{Message: "it broke", Hint: "try less"}}
	info := &projects.Info{ID: "p-1", Revision: 4}
	c := &projects.Comparison{ProjectID: "p-1", Revision: 3, Plate: 1, Rows: []projects.CompareRow{row("current", 3600, 50), row("slow", 5400, 45), row("near", 3590, 50.1), failed}}
	res := compareReply(info, c)
	out := textOf(t, res)
	contains(t, "reply", out, "slow | 1h 30m 00s (+30m 00s, +50%) | 45.0 (-5.0, -10%)", "near | 59m 50s (-10s, under 1%)", "50.1 (+0.1, under 1%)", "Fastest: near.", "Least filament: slow.",
		"3.0", "| failed", "it broke. try less", "the project changed since (now revision 4)")
	c.Rows[0] = failed // no baseline: numbers without differences
	contains(t, "no baseline", textOf(t, compareReply(info, c)), "slow | 1h 30m 00s | 45.0 |")
}

// The reply names the features that gained or lost time, the largest first, and
// leaves out what the split cannot tell from noise.
func TestCompareReplyNamesTheFeaturesThatChanged(t *testing.T) {
	row := func(name string, total int, times ...projects.TimePart) projects.CompareRow {
		return projects.CompareRow{Name: name, Result: &projects.PlateResult{TimeSeconds: total, Times: times}}
	}
	part := func(name string, s float64) projects.TimePart { return projects.TimePart{Feature: name, Seconds: s} }
	info := &projects.Info{ID: "p-1", Revision: 3}
	c := &projects.Comparison{ProjectID: "p-1", Revision: 3, Plate: 1, Rows: []projects.CompareRow{
		row("current", 3600, part("Outer wall", 2000), part("Sparse infill", 1500), part("Travel", 100)),
		row("other", 3500, part("Outer wall", 2300), part("Support", 600), part("Travel", 130), part("Sparse infill", 470)),
		row("near", 3590, part("Outer wall", 1990), part("Sparse infill", 1500), part("Travel", 100)),
	}}
	out := textOf(t, compareReply(info, c))
	contains(t, "reply", out, "other | Sparse infill -17m 10s, Support +10m 00s, Outer wall +5m 00s\n")
	if strings.Contains(out, "near | Outer wall") || strings.Contains(out, "Travel") {
		t.Errorf("a difference under 1%% of the print is listed:\n%s", out)
	}
	c.Rows[1].Result.Times = nil // no split: no claim that everything is gone
	if out := textOf(t, compareReply(info, c)); strings.Contains(out, "Where the time changes") {
		t.Errorf("differences without a split:\n%s", out)
	}
}

func textOf(t *testing.T, res *toolResult) string {
	t.Helper()
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
