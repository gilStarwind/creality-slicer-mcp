package projects

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sairaph/creality-slicer-mcp/internal/profiles"
	"github.com/sairaph/creality-slicer-mcp/internal/slicer"
)

const testFine = "0.16mm Standard @Creality K2 0.4 nozzle"

// compareEnv is newEnv with a second process preset and a project with a cube.
func compareEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	e := newEnv(t)
	root := writeBundle(t, "")
	writeFile(t, filepath.Join(root, "Creality", "process", testFine+".json"), fmt.Sprintf(`{"type":"process","name":%q,"from":"system","instantiation":"true","setting_id":"GP2",
"layer_height":"0.16","initial_layer_print_height":"0.2","wall_loops":"3","compatible_printers":[%q]}`, testFine, testPrinter))
	index := filepath.Join(root, "Creality.json")
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, index, strings.Replace(string(data), `"process_list": [`, fmt.Sprintf(`"process_list": [{"name":%q,"sub_path":"process/%s.json"},`, testFine, testFine), 1))
	if e.st.cfg.Profiles, err = profiles.Open(profiles.Roots{InstallProfiles: root}); err != nil {
		t.Fatal(err)
	}
	id := e.newProject(t, "Compared").ID
	e.addBox(t, id, "cube", 20, 20, 20)
	return e, id
}

// timedGCode makes the n-th run take n minutes and weigh n grams.
func timedGCode(e *testEnv) {
	var n atomic.Int32
	e.exec.gcode = func(int) string {
		i := n.Add(1)
		s := strings.Replace(defaultGCode, "= 1m 5s", fmt.Sprintf("= %dm 0s", i), 1)
		return strings.Replace(s, "[g] = 1.50, 0.50", fmt.Sprintf("[g] = %d.00, 0.00", i), 1)
	}
}

func noWorkFolder(t *testing.T, e *testEnv) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(e.st.cfg.Root, comparePrefix+"*"))
	if len(left) > 0 {
		t.Errorf("work folders left behind: %v", left)
	}
}

func layer(v any) map[string]any { return map[string]any{"layer_height": v} }

func TestCompareLeavesTheProjectAlone(t *testing.T) {
	e, id := compareEnv(t)
	if _, err := e.st.Slice(id, SliceOptions{}); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		var b strings.Builder
		for _, f := range []string{projectFile, metaFile, filepath.Join(outDirName, "plate_1.gcode")} {
			data, err := os.ReadFile(filepath.Join(e.st.dir(id), f))
			if err != nil {
				t.Fatal(err)
			}
			b.Write(data)
		}
		return b.String()
	}
	before, ran := state(), e.exec.count()
	timedGCode(e)
	out, err := e.st.Compare(id, CompareRequest{Wait: 30 * time.Second, Variants: []CompareVariant{
		{Name: "fine", Process: testFine, Values: map[string]any{"wall_loops": 4}},
		{Values: layer(0.2)}, // what the project has
		{Values: layer(0.12)},
	}})
	if err != nil || out.Running || out.Result == nil {
		t.Fatalf("%+v %v", out, err)
	}
	if got := e.exec.count() - ran; got != 3 {
		t.Errorf("%d slicer runs, want 3 (the unchanged variant needs none)", got)
	}
	rows := out.Result.Rows
	if len(rows) != 4 || rows[0].Name != CompareCurrent || rows[1].Name != "fine" || rows[2].Name != "layer_height 0.2" || rows[3].Name != "layer_height 0.12" {
		t.Fatalf("rows %+v", rows)
	}
	for i, want := range []int{60, 120, 60, 180} {
		if r := rows[i].Result; r == nil || r.TimeSeconds != want || r.TotalG != float64(want/60) || r.GCodePath != "" {
			t.Errorf("row %d: %+v, want %d s", i, r, want)
		}
	}
	if rows[1].Process != testFine || len(rows[1].Presets) != 1 || len(rows[1].Changed) != 1 || rows[1].Changed[0].Key != "wall_loops" || rows[1].Cost != 0.10 {
		t.Errorf("fine: %+v", rows[1])
	}
	if !rows[2].Same || rows[1].Same || rows[3].Same {
		t.Error("only the variant that changes nothing is the same as the project")
	}
	if state() != before {
		t.Error("the comparison changed the project, its record or its G-code")
	}
	if items, _ := e.st.List(); len(items) != 1 {
		t.Errorf("projects %+v", items)
	}
	noWorkFolder(t, e)
	jobs := e.st.ListJobs()
	if len(jobs) != 1 || !jobs[0].Compare || jobs[0].ProjectID != id || jobs[0].State != slicer.StateFinished {
		t.Errorf("jobs %+v", jobs)
	}
}

func TestCompareChecksEveryVariantFirst(t *testing.T) {
	e, id := compareEnv(t)
	good := CompareVariant{Name: "ok", Values: layer(0.12)}
	many := make([]CompareVariant, MaxCompareVariants+1)
	for i := range many {
		many[i] = CompareVariant{Values: layer(0.12)}
	}
	for name, c := range map[string]struct {
		req  CompareRequest
		code string
		say  string
	}{
		"none":          {CompareRequest{}, CodeInvalidInput, "no variants"},
		"too many":      {CompareRequest{Variants: many}, CodeInvalidInput, "at most 5"},
		"empty variant": {CompareRequest{Variants: []CompareVariant{good, {Name: "x"}}}, CodeInvalidInput, "variant 2 changes nothing"},
		"same names":    {CompareRequest{Variants: []CompareVariant{good, {Name: " OK", Values: layer(0.16)}}}, CodeInvalidInput, "two variants"},
		"current":       {CompareRequest{Variants: []CompareVariant{{Name: "Current", Values: layer(0.16)}}}, CodeInvalidInput, "taken"},
		"long name":     {CompareRequest{Variants: []CompareVariant{{Name: strings.Repeat("a", 41), Values: layer(0.16)}}}, CodeInvalidInput, "longer than 40"},
		"wrong key":     {CompareRequest{Variants: []CompareVariant{good, {Name: "bad", Values: map[string]any{"no_such_key": 1}}}}, CodeInvalidInput, `variant "bad"`},
		"wrong process": {CompareRequest{Variants: []CompareVariant{{Name: "bad", Process: "nope"}}}, CodeInvalidInput, `variant "bad"`},
		"no plate":      {CompareRequest{Plate: 7, Variants: []CompareVariant{good}}, CodeNotFound, "no plate 7"},
	} {
		c.req.Wait = 30 * time.Second
		_, err := e.st.Compare(id, c.req)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if ae := AsError(err); ae.Code != c.code || !strings.Contains(ae.Message, c.say) {
			t.Errorf("%s: %s %q", name, ae.Code, ae.Message)
		}
	}
	empty := e.newProject(t, "Empty")
	_, err := e.st.Compare(empty.ID, CompareRequest{Variants: []CompareVariant{good}})
	wantCode(t, err, CodeInvalidInput)
	if n := e.exec.count(); n != 0 {
		t.Errorf("%d slices ran for refused calls", n)
	}
	noWorkFolder(t, e)
}

func TestVariantNames(t *testing.T) {
	got, err := checkVariants([]CompareVariant{
		{Values: layer(0.12)}, {Values: layer(0.12)}, {Name: "layer_height 0.12 (2)", Values: layer(0.12)}, {Process: testFine},
		{Values: map[string]any{"sparse_infill_pattern": "gyroid", "sparse_infill_density": "25%"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	more, err := checkVariants([]CompareVariant{{Values: layer(nil)}, {Arrange: true}})
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, more...)
	seen := map[string]bool{}
	for _, v := range got {
		if strings.Contains(v.Name, "nil") || seen[v.Name] || v.Name == "" || len([]rune(v.Name)) > maxVariantName+4 {
			t.Errorf("name %q", v.Name)
		}
		seen[v.Name] = true
	}
	if got[0].Name != "layer_height 0.12" || got[3].Name != "0.16mm Standard" || got[5].Name != "layer_height from the preset" || got[6].Name != "arranged" {
		t.Errorf("names %+v", got)
	}
}

func TestCompareGoesOnAfterAFailedVariant(t *testing.T) {
	e, id := compareEnv(t)
	run := 0
	e.exec.fn = func(spec slicer.ExecSpec) (slicer.ExecResult, error) {
		if run++; run == 2 {
			return slicer.ExecResult{ExitCode: -9}, nil
		}
		for i, a := range spec.Args {
			if a == "--outputdir" {
				return slicer.ExecResult{}, os.WriteFile(filepath.Join(spec.Args[i+1], "plate_1.gcode"), []byte(defaultGCode), 0o644)
			}
		}
		return slicer.ExecResult{}, errors.New("no output folder")
	}
	req := CompareRequest{Wait: 30 * time.Second, Variants: []CompareVariant{{Name: "a", Values: layer(0.12)}, {Name: "b", Values: layer(0.16)}}}
	out, err := e.st.Compare(id, req)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Result.Rows
	if r[0].Result == nil || r[1].Result != nil || r[1].Error == nil || r[1].Error.Code != CodeSlicerError || r[2].Result == nil {
		t.Fatalf("rows %+v", r)
	}
	for _, f := range []string{"log_file", "crash_dumps"} {
		if _, has := r[1].Error.Fields[f]; has {
			t.Errorf("the error names a file that is gone: %s", f)
		}
	}
	// A collision is solved by arranging the variant, not the project.
	run = 0
	collide := e.exec.fn
	e.exec.fn = func(spec slicer.ExecSpec) (slicer.ExecResult, error) {
		res, err := collide(spec)
		if res.ExitCode != 0 {
			res.ExitCode = -63
		}
		return res, err
	}
	if out, err = e.st.Compare(id, req); err != nil {
		t.Fatal(err)
	}
	if bad := out.Result.Rows[1].Error; bad == nil || !strings.Contains(bad.Hint, "arrange to true for this variant") {
		t.Errorf("collision: %+v", bad)
	}
	// Nothing could be sliced: that is the error of the call.
	e.exec.fn = func(slicer.ExecSpec) (slicer.ExecResult, error) { return slicer.ExecResult{ExitCode: -9}, nil }
	_, err = e.st.Compare(id, req)
	wantCode(t, err, CodeSlicerError)
	noWorkFolder(t, e)
}

func TestCompareInTheBackgroundAndCancel(t *testing.T) {
	e, id := compareEnv(t)
	e.exec.block = make(chan struct{})
	out, err := e.st.Compare(id, CompareRequest{Background: true, Wait: time.Hour, Variants: []CompareVariant{{Values: layer(0.12)}}})
	if err != nil || !out.Running || !slicer.IsJobID(out.JobID) {
		t.Fatalf("%+v %v", out, err)
	}
	st, err := e.st.SliceStatus(out.JobID)
	if err != nil || st.State != slicer.StateRunning || !st.Compare || st.ProjectID != id {
		t.Fatalf("%+v %v", st, err)
	}
	// The project itself is free while its copies are sliced.
	if _, err := e.st.UpdateSettings(id, SettingsRequest{Values: map[string]any{"wall_loops": 5}}); err != nil {
		t.Errorf("the project is held: %v", err)
	}
	if ok, err := e.st.CancelSlice(out.JobID); err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	<-e.st.cfg.Jobs.Get(out.JobID).Done()
	if st, _ = e.st.SliceStatus(out.JobID); st.State != slicer.StateCancelled || st.Comparison != nil {
		t.Errorf("after the cancel: %+v", st)
	}
	if n := e.exec.count(); n > 1 {
		t.Errorf("%d slices ran after the cancel", n)
	}
	noWorkFolder(t, e)
}

func TestCompareNotes(t *testing.T) {
	e, id := compareEnv(t)
	if _, err := e.st.UpdateSettings(id, SettingsRequest{Scope: ScopeObject, Target: "cube", Values: map[string]any{"wall_loops": 6}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.UpdateSettings(id, SettingsRequest{Values: layer(0.24)}); err != nil {
		t.Fatal(err)
	}
	out, err := e.st.Compare(id, CompareRequest{Wait: 30 * time.Second, Variants: []CompareVariant{
		{Name: "walls", Values: map[string]any{"wall_loops": 2}}, {Name: "fine", Process: testFine}, {Name: "both", Process: testFine, Values: layer(0.12)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := out.Result.Rows
	if got := strings.Join(r[1].Notes, "\n"); !strings.Contains(got, `object "cube" has its own wall_loops`) {
		t.Errorf("walls: %q", got)
	}
	if got := strings.Join(r[2].Notes, "\n"); !strings.Contains(got, "stay on top of this process: layer_height") {
		t.Errorf("fine: %q", got)
	}
	if got := strings.Join(r[3].Notes, "\n"); strings.Contains(got, "stay on top") {
		t.Errorf("both sets the layer height itself: %q", got)
	}
}

func TestCompareCanArrangeAVariant(t *testing.T) {
	e, id := compareEnv(t)
	e.addBox(t, id, "second", 20, 20, 20)
	where := func() string {
		info, err := e.st.GetProject(id)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(info.Objects[0].Position, info.Objects[1].Position, info.Revision)
	}
	before := where()
	out, err := e.st.Compare(id, CompareRequest{Wait: 30 * time.Second, Variants: []CompareVariant{
		{Name: "apart", Values: map[string]any{"print_sequence": "by object"}, Arrange: true}, {Name: "packed", Arrange: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range out.Result.Rows[1:] {
		if r.Same || !r.Arrange || r.Result == nil {
			t.Errorf("row %+v", r)
		}
	}
	if n := e.exec.count(); n != 3 {
		t.Errorf("%d slices, want 3", n)
	}
	if where() != before {
		t.Error("the project's own objects moved")
	}
}

func TestSweepRemovesOldComparisons(t *testing.T) {
	e := newEnv(t)
	old, fresh := filepath.Join(e.st.cfg.Root, comparePrefix+"old"), filepath.Join(e.st.cfg.Root, comparePrefix+"new")
	for _, d := range []string{old, fresh} {
		if err := os.MkdirAll(filepath.Join(d, "v0"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-leftoverDirAge - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	e.st.sweepLeftovers()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the old work folder is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("the work folder of a running comparison was removed")
	}
}
