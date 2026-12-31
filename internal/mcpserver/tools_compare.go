package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sairaph/creality-slicer-mcp/internal/projects"
)

func (s *Server) registerCompareTools() {
	schema := withRange(withRange(inputSchema[compareInput](map[string]string{"plate": "1", "wait": "60", "background": "false"}), 1, 1e6, "plate"), 1, 600, "wait")
	addTool(s.mcpServer, "compare_slices", withMinItems(schema, "variants", 1), s.compareSlices)
}

type compareVariantInput struct {
	Name    *string        `json:"name,omitempty"`
	Process *string        `json:"process,omitempty"`
	Values  map[string]any `json:"values,omitempty"`
	Arrange *bool          `json:"arrange,omitempty"`
}

type compareInput struct {
	Project    string                `json:"project"`
	Variants   []compareVariantInput `json:"variants"`
	Plate      *int                  `json:"plate,omitempty"`
	Wait       *float64              `json:"wait,omitempty"`
	Background *bool                 `json:"background,omitempty"`
}

type compareRowFront struct {
	Name     string  `yaml:"name"`
	TimeS    int     `yaml:"time_s,omitempty"`
	TimeText string  `yaml:"time_text,omitempty"`
	TotalG   float64 `yaml:"total_g,omitempty"`
	// PurgeG is the prime tower plus the flush of the filament changes.
	PurgeG      float64 `yaml:"purge_g,omitempty"`
	StartPurgeG float64 `yaml:"start_purge_g,omitempty"`
	Layers      int     `yaml:"layers,omitempty"`
	Changes     int     `yaml:"changes,omitempty"`
	Cost        float64 `yaml:"filament_cost,omitempty"`
	// TimeDiffS and TotalDiffG are against the current project.
	TimeDiffS  *int     `yaml:"time_diff_s,omitempty"`
	TotalDiffG *float64 `yaml:"total_diff_g,omitempty"`
	Same       bool     `yaml:"same_as_current,omitempty"`
	Error      string   `yaml:"error,omitempty"`
}

type compareFront struct {
	baseFront     `yaml:",inline"`
	State         string            `yaml:"state"`
	JobID         string            `yaml:"job_id,omitempty"`
	Plate         int               `yaml:"plate,omitempty"`
	ElapsedS      float64           `yaml:"elapsed_s,omitempty"`
	Stale         bool              `yaml:"stale,omitempty"`
	Fastest       string            `yaml:"fastest,omitempty"`
	LeastFilament string            `yaml:"least_filament,omitempty"`
	Variants      []compareRowFront `yaml:"variants,omitempty"`
}

func (s *Server) compareSlices(ctx context.Context, _ *mcp.CallToolRequest, in compareInput) (*mcp.CallToolResult, any, error) {
	be, fail := s.projectsOrFail(ctx)
	if fail != nil {
		return fail, nil, nil
	}
	wait := 60.0
	if in.Wait != nil {
		wait = math.Min(math.Max(*in.Wait, 1), 600)
	}
	req := projects.CompareRequest{Plate: 1, Background: boolOr(in.Background, false), Wait: time.Duration(wait * float64(time.Second)), Ctx: ctx}
	if in.Plate != nil {
		req.Plate = *in.Plate
	}
	for _, v := range in.Variants {
		req.Variants = append(req.Variants, projects.CompareVariant{Name: deref(v.Name), Process: deref(v.Process), Values: v.Values, Arrange: boolOr(v.Arrange, false)})
	}
	out, err := be.Store.Compare(in.Project, req)
	if ctx.Err() != nil {
		// The client gave the call up: nobody has the job id, so the job ends too.
		if err == nil && out.Running {
			_, _ = be.Store.CancelSlice(out.JobID)
		}
		fmt.Fprintf(os.Stderr, "creality-slicer-mcp: compare_slices of %s was cancelled by the client\n", in.Project)
		return failure(ctx, "compare the slices", ctx.Err(), ""), nil, nil
	}
	if err != nil {
		return projFailure(err), nil, nil
	}
	info, err := be.Store.GetProject(out.ProjectID)
	if err != nil {
		return projFailure(err), nil, nil
	}
	if out.Running {
		body := fmt.Sprintf("The comparison runs in the background as job `%s`.", out.JobID)
		if !req.Background {
			body = fmt.Sprintf("The comparison is still running after %d s, so it continues in the background as job `%s`.", int(wait), out.JobID)
		}
		body += fmt.Sprintf(" It slices the variants one after another.\n\nNext: get_slice_status with {\"job_id\": \"%s\", \"wait\": 60} until it says finished (pass cancel true to stop it). The finished reply is the comparison.", out.JobID)
		return successResult(compareFront{baseFront: base(info), State: "running", JobID: out.JobID}, body), nil, nil
	}
	return compareReply(info, out.Result), nil, nil
}

func purgeOf(p *projects.PlateResult) float64 { return p.PrimeTowerG + p.FlushG }

// gramsText shows grams with one decimal, as the totals are.
func gramsText(g float64) string {
	if g < 0.05 {
		return "0.05 or less"
	}
	return fmt.Sprintf("%.1f", g)
}

// signed is a difference with its sign; zero says "same".
func signed(diff float64, text string, base float64) string {
	if diff == 0 {
		return "same"
	}
	sign := "+"
	if diff < 0 {
		sign = "-"
	}
	out := sign + text
	if base > 0 {
		if pct := math.Round(100 * math.Abs(diff) / base); pct >= 1 {
			out += fmt.Sprintf(", %s%.0f%%", sign, pct)
		} else {
			out += ", under 1%"
		}
	}
	return out
}

// timeDiffs names the parts of the printing time that differ most from the current
// project's. Differences under 1% of the print are within what the split can tell.
func timeDiffs(cur, p *projects.PlateResult) string {
	type diff struct {
		name string
		s    float64
	}
	if len(cur.Times) == 0 || len(p.Times) == 0 {
		return ""
	}
	by := map[string]float64{}
	for _, t := range p.Times {
		by[t.Feature] += t.Seconds
	}
	for _, t := range cur.Times {
		by[t.Feature] -= t.Seconds
	}
	var ds []diff
	for name, s := range by {
		if math.Abs(s) >= max(10, 0.01*float64(cur.TimeSeconds)) {
			ds = append(ds, diff{name, s})
		}
	}
	sort.Slice(ds, func(i, j int) bool {
		if a, b := math.Abs(ds[i].s), math.Abs(ds[j].s); a != b {
			return a > b
		}
		return ds[i].name < ds[j].name
	})
	var parts []string
	for _, d := range ds[:min(len(ds), 5)] {
		parts = append(parts, pipeSafe(d.name)+" "+signed(d.s, elapsedText(math.Abs(d.s)), 0))
	}
	return strings.Join(parts, ", ")
}

// compareReply is a table of the variants against the project as it is, what
// each changed, and how to keep one.
func compareReply(info *projects.Info, c *projects.Comparison) *toolResult {
	front := compareFront{baseFront: base(info), State: "finished"}
	if c == nil {
		return successResult(front, "The comparison produced no result.")
	}
	front.Plate, front.ElapsedS, front.Stale = c.Plate, round1(c.ElapsedS), info.Revision != c.Revision
	cur := c.Rows[0].Result
	hasPurge, hasCost := false, false
	for _, r := range c.Rows {
		if r.Result != nil {
			hasPurge = hasPurge || purgeOf(r.Result) > 0
			hasCost = hasCost || r.Cost > 0
		}
	}
	var table, changes, failed, notes, times strings.Builder
	table.WriteString("variant | time | filament g | layers | filament changes")
	if hasPurge {
		table.WriteString(" | purge g")
	}
	if hasCost {
		table.WriteString(" | filament cost")
	}
	table.WriteString("\n")
	var fastest, lightest *projects.CompareRow
	timeDiffers, gramsDiffer := false, false
	for i := range c.Rows {
		r := &c.Rows[i]
		name := pipeSafe(r.Name)
		f := compareRowFront{Name: r.Name, Same: r.Same}
		if i > 0 {
			writeVariantChanges(&changes, r)
		}
		for _, n := range dedupe(r.Notes) {
			fmt.Fprintf(&notes, "- %s: %s\n", name, strings.TrimRight(oneLine(n), "."))
		}
		p := r.Result
		if p == nil {
			msg := "no result"
			if r.Error != nil {
				msg = strings.TrimRight(oneLine(r.Error.Message), ".")
				if r.Error.Hint != "" {
					msg += ". " + oneLine(r.Error.Hint)
				}
			}
			f.Error = msg
			front.Variants = append(front.Variants, f)
			fmt.Fprintf(&table, "%s | failed\n", name)
			fmt.Fprintf(&failed, "- %s: %s\n", name, msg)
			continue
		}
		f.TimeS, f.TimeText, f.TotalG, f.Layers, f.Changes = p.TimeSeconds, p.TimeText, round2(p.TotalG), p.Layers, p.Changes
		f.PurgeG, f.StartPurgeG, f.Cost = round2(purgeOf(p)), round2(p.StartPurgeG), round2(r.Cost)
		timeCell, gramCell := orDefault(p.TimeText, durText(p.TimeSeconds)), fmt.Sprintf("%.1f", p.TotalG)
		if i > 0 && cur != nil {
			dt, dg := p.TimeSeconds-cur.TimeSeconds, round2(p.TotalG-cur.TotalG)
			f.TimeDiffS, f.TotalDiffG = &dt, &dg
			timeCell += " (" + signed(float64(dt), durText(max(dt, -dt)), float64(cur.TimeSeconds)) + ")"
			if l := timeDiffs(cur, p); l != "" {
				fmt.Fprintf(&times, "%s | %s\n", name, l)
			}
			gramCell += " (" + signed(dg, gramsText(math.Abs(dg)), cur.TotalG) + ")"
		}
		front.Variants = append(front.Variants, f)
		fmt.Fprintf(&table, "%s | %s | %s | %d | %d", name, timeCell, gramCell, p.Layers, p.Changes)
		if hasPurge {
			est := ""
			if p.FlushEstimated {
				est = " (estimate)"
			}
			fmt.Fprintf(&table, " | %.1f%s", purgeOf(p), est)
		}
		if hasCost {
			fmt.Fprintf(&table, " | %.2f", r.Cost)
		}
		table.WriteString("\n")
		if fastest != nil {
			timeDiffers = timeDiffers || p.TimeSeconds != fastest.Result.TimeSeconds
			gramsDiffer = gramsDiffer || round2(p.TotalG) != round2(lightest.Result.TotalG)
		}
		if fastest == nil || p.TimeSeconds < fastest.Result.TimeSeconds {
			fastest = r
		}
		if lightest == nil || round2(p.TotalG) < round2(lightest.Result.TotalG) {
			lightest = r
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Compared plate %d of revision %d with %d variant(s) in %s. The project and its last slice are unchanged.\n\n", c.Plate, c.Revision, len(c.Rows)-1, elapsedText(c.ElapsedS))
	if front.Stale {
		fmt.Fprintf(&b, "Note: the project changed since (now revision %d); compare again for current results.\n\n", info.Revision)
	}
	b.WriteString(table.String())
	if timeDiffers {
		front.Fastest = fastest.Name
		b.WriteString("\nFastest: " + oneLine(fastest.Name) + ".")
	}
	if gramsDiffer {
		front.LeastFilament = lightest.Name
		b.WriteString("\nLeast filament: " + oneLine(lightest.Name) + ".")
	}
	if timeDiffers || gramsDiffer {
		b.WriteString("\n")
	}
	if times.Len() > 0 {
		b.WriteString("\nWhere the time changes against current (variant | largest differences, approximate):\n" + times.String())
	}
	if hasPurge {
		b.WriteString("\nPurge is the prime tower plus the flush of the filament changes, and is part of the filament grams.\n")
	}
	if hasCost {
		b.WriteString("\nThe cost uses the prices in the filament presets.\n")
	}
	b.WriteString("\nWhat each variant changes:\n" + changes.String())
	if failed.Len() > 0 {
		b.WriteString("\nNot sliced:\n" + failed.String())
	}
	if notes.Len() > 0 {
		b.WriteString("\nNotes:\n" + notes.String())
	}
	b.WriteString("\nTime and grams do not show strength or surface quality: weigh those from what each variant changes.")
	b.WriteString("\n\nNext: " + keepText(c))
	return successResult(front, b.String())
}

func writeVariantChanges(b *strings.Builder, r *projects.CompareRow) {
	if r.Same {
		fmt.Fprintf(b, "- %s: nothing, the project is already like this (not sliced again)\n", pipeSafe(r.Name))
		return
	}
	parts := append([]string(nil), r.Presets...)
	for _, c := range r.Changed {
		parts = append(parts, changeLine(c, false))
	}
	for _, c := range r.Forced {
		parts = append(parts, changeLine(c, false)+" (follows from the change)")
	}
	if r.Arrange {
		parts = append(parts, "the objects of the plate are arranged before the slice")
	}
	fmt.Fprintf(b, "- %s: %s\n", pipeSafe(r.Name), strings.Join(parts, "; "))
}

// keepText gives the calls that make a variant the project's own, ready to send.
func keepText(c *projects.Comparison) string {
	var lines []string
	for _, r := range c.Rows[1:] {
		if r.Same || r.Result == nil {
			continue
		}
		var calls []string
		if r.Process != c.Rows[0].Process {
			calls = append(calls, "set_presets "+compactJSON(map[string]any{"project": c.ProjectID, "process": r.Process}))
		}
		if len(r.Values) > 0 {
			calls = append(calls, "update_settings "+compactJSON(map[string]any{"project": c.ProjectID, "values": r.Values}))
		}
		if r.Arrange {
			calls = append(calls, "slice_project "+compactJSON(map[string]any{"project": c.ProjectID, "plate": c.Plate, "arrange": true}))
		}
		lines = append(lines, fmt.Sprintf("- %s: %s", pipeSafe(r.Name), strings.Join(calls, ", then ")))
	}
	if len(lines) == 0 {
		return "compare_slices with other variants, or slice_project to print the project as it is."
	}
	return "show the user the table and let them choose. To keep a variant, send its calls and slice with slice_project (a comparison keeps no G-code):\n" + strings.Join(lines, "\n")
}

func compactJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimSpace(b.String())
}
