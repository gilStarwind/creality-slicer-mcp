package projects

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sairaph/creality-slicer-mcp/internal/gcodeinfo"
	"github.com/sairaph/creality-slicer-mcp/internal/slicer"
)

const (
	// CompareCurrent is the name of the row of the unchanged project.
	CompareCurrent = "current"
	// MaxCompareVariants bounds one comparison: every variant is a whole slice.
	MaxCompareVariants = 5
	maxVariantName     = 40

	fewerVariants = "compare fewer variants at once"

	// comparePrefix marks the work folder of a comparison in the store. It has no
	// job.json, so it is never listed or resolved as a project; sweepLeftovers
	// removes one that a crashed server left behind.
	comparePrefix = ".comparing-"
)

// CompareVariant is one way to slice a project: another process preset,
// project settings on top, the objects arranged first, or several of these.
type CompareVariant struct {
	Name    string
	Process string
	Values  map[string]any
	// Arrange packs the objects of the plate again before the slice, with the
	// clearance the variant's print sequence needs.
	Arrange bool
}

// CompareRequest is compare_slices.
type CompareRequest struct {
	// Plate is the plate to slice; 0 means 1.
	Plate    int
	Variants []CompareVariant
	// Wait is how long the call waits for the result before it returns the job id.
	Wait       time.Duration
	Background bool
	// Ctx ends the wait when the caller gives up; the job goes on. Nil means never.
	Ctx context.Context
}

// CompareRow is one sliced variant. The first row is the unchanged project.
type CompareRow struct {
	Name    string
	Process string
	Values  map[string]any
	Arrange bool
	// Presets says in words which preset was replaced; Changed and Forced are
	// the settings the variant changed and those that follow from them.
	Presets []string
	Changed []Change
	Forced  []Change
	Notes   []string
	// Same is true when the variant is what the project already has: it was not
	// sliced and Result is the one of the current project.
	Same bool
	// Result is nil when the variant could not be sliced (Error says why). Its
	// G-code is not kept, so GCodePath is empty.
	Result *PlateResult
	// Cost is the filament cost by the prices of the filament presets, 0 without one.
	Cost  float64
	Error *Error
}

// Comparison is the result of compare_slices.
type Comparison struct {
	ProjectID string
	Revision  int
	Plate     int
	Rows      []CompareRow
	ElapsedS  float64
}

// CompareOutcome is the reply of Compare: Result, or the id of the job that
// goes on.
type CompareOutcome struct {
	ProjectID string
	JobID     string
	Running   bool
	Result    *Comparison
}

// compareTag is the tag of a comparison's job (a slice job is tagged with the
// project id alone).
type compareTag struct{ project string }

// jobTag reads the tag of a job.
func jobTag(tag any) (project string, compare bool) {
	switch t := tag.(type) {
	case string:
		return t, false
	case compareTag:
		return t.project, true
	}
	return "", false
}

// compareRun is a prepared comparison: a store of its own in a work folder with
// one copy of the project per row that is sliced.
type compareRun struct {
	s   *Store
	dir string
	sub *Store
	res *Comparison
}

func compareCopyID(row int) string { return fmt.Sprintf("v%d", row) }

// Compare slices the project as it is and once per variant, each from a copy of
// its own, and returns the results side by side. The project, its last slice
// and its G-code are not touched. Every variant is checked before the first
// slice starts; one that then fails to slice does not stop the others.
func (s *Store) Compare(ref string, req CompareRequest) (*CompareOutcome, error) {
	if s.cfg.Runner == nil || s.cfg.Jobs == nil {
		return nil, errf(CodeUnavailable, "install Creality Print 7.2, 7.3 or 8.0; the other tools still work", "slicing is not available: %s", firstNonEmpty(s.cfg.Install.Reason, "Creality Print was not found"))
	}
	variants, err := checkVariants(req.Variants)
	if err != nil {
		return nil, err
	}
	if req.Plate == 0 {
		req.Plate = 1
	}
	// The job list counts as in use while the variants are prepared, so a refresh
	// of the install in that time does not drop the backend the job starts on.
	defer s.cfg.Jobs.Hold()()
	id, err := s.resolve(ref)
	if err != nil {
		return nil, err
	}
	run, err := s.prepareCompare(id, req.Plate, variants)
	if err != nil {
		return nil, err
	}
	job, err := s.cfg.Jobs.StartFunc(slicer.MaxTimeout, func(j *slicer.Job, log io.Writer) error {
		defer run.close()
		runErr := run.slice(j.Context(), log)
		if err := j.Context().Err(); err != nil {
			return err // cancelled: there is no result to keep
		}
		end := &sliceEnd{compare: run.res}
		if runErr != nil {
			end = &sliceEnd{err: runErr}
		}
		s.mu.Lock()
		s.recordEnd(j.ID, end)
		s.mu.Unlock()
		return nil
	}, slicer.WithTag(compareTag{id}))
	if err != nil {
		run.close()
		return nil, errf(CodeInternal, "", "%v", err)
	}
	if !req.Background && req.Wait > 0 {
		ctx := req.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		timer := time.NewTimer(req.Wait)
		defer timer.Stop()
		select {
		case <-job.Done():
			st, err := s.SliceStatus(job.ID)
			switch {
			case err != nil:
				return nil, err
			case st.Error != nil:
				return nil, st.Error
			case st.Comparison == nil:
				return nil, conflictf("call compare_slices again", "the comparison %s was cancelled", job.ID)
			}
			return &CompareOutcome{ProjectID: id, JobID: job.ID, Result: st.Comparison}, nil
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return &CompareOutcome{ProjectID: id, JobID: job.ID, Running: true}, nil
}

// checkVariants checks the list and gives every variant a unique name.
func checkVariants(in []CompareVariant) ([]CompareVariant, error) {
	const hint = `give 1 to 5 variants, for example [{"name": "fine", "values": {"layer_height": 0.16}}]`
	if len(in) == 0 {
		return nil, invalidf(hint, "no variants given")
	}
	if len(in) > MaxCompareVariants {
		return nil, invalidf(hint, "%d variants are too many: at most %d, because each is a whole slice", len(in), MaxCompareVariants)
	}
	taken := map[string]bool{CompareCurrent: true}
	out := append([]CompareVariant(nil), in...)
	for i := range out {
		v := &out[i]
		v.Name, v.Process = strings.Join(strings.Fields(v.Name), " "), strings.TrimSpace(v.Process)
		if v.Process == "" && len(v.Values) == 0 && !v.Arrange {
			return nil, invalidf(hint, "variant %d changes nothing: give process, values or arrange", i+1)
		}
		if v.Name == "" {
			continue
		}
		if utf8.RuneCountInString(v.Name) > maxVariantName {
			return nil, invalidf("use a shorter name", "the name of variant %d is longer than %d characters", i+1, maxVariantName)
		}
		key := strings.ToLower(v.Name)
		if key == CompareCurrent {
			return nil, invalidf("choose another name", "the name %q is taken by the project as it is, which is always compared", v.Name)
		}
		if taken[key] {
			return nil, invalidf("give every variant its own name", "two variants are named %q", v.Name)
		}
		taken[key] = true
	}
	for i := range out {
		if out[i].Name != "" {
			continue
		}
		base := variantName(out[i])
		name := base
		for n := 2; taken[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s (%d)", base, n)
		}
		taken[strings.ToLower(name)] = true
		out[i].Name = name
	}
	return out, nil
}

// variantName names a variant after what it changes.
func variantName(v CompareVariant) string {
	var parts []string
	if v.Process != "" {
		name, _, _ := strings.Cut(v.Process, " @")
		parts = append(parts, strings.TrimSpace(name))
	}
	for _, k := range sortedValueKeys(v.Values) {
		parts = append(parts, strings.Join(strings.Fields(k+" "+valueText(v.Values[k])), " "))
	}
	if v.Arrange {
		parts = append(parts, "arranged")
	}
	name := strings.Join(parts, ", ")
	if r := []rune(name); len(r) > maxVariantName {
		name = strings.TrimSpace(string(r[:maxVariantName-3])) + "..."
	}
	return name
}

// valueText is a setting value as the caller wrote it, for a variant's name.
func valueText(v any) string {
	if v == nil {
		return "from the preset"
	}
	if s, ok := v.(string); ok {
		return s
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(data)
}

// prepareCompare copies the project once per row and applies each variant to
// its copy, so a wrong setting or preset is refused before anything is sliced.
func (s *Store) prepareCompare(id string, plate int, variants []CompareVariant) (run *compareRun, err error) {
	run = &compareRun{s: s, res: &Comparison{ProjectID: id, Plate: plate, Rows: make([]CompareRow, len(variants)+1)}}
	defer func() {
		if err != nil {
			run.close()
			run = nil
		}
	}()
	b := make([]byte, 6)
	if _, err = rand.Read(b); err != nil {
		return run, errf(CodeInternal, "", "%v", err)
	}
	run.dir = filepath.Join(s.cfg.Root, comparePrefix+hex.EncodeToString(b))
	if err = os.Mkdir(run.dir, 0o755); err != nil {
		return run, errf(CodeInternal, "check that the projects folder is writable", "could not create %s: %v", run.dir, err)
	}
	cfg := s.cfg
	cfg.Root, cfg.Jobs, cfg.NoHistory = run.dir, nil, true
	if run.sub, err = New(cfg); err != nil {
		return run, errf(CodeInternal, "", "%v", err)
	}

	// The writer lock only makes sure no copy sees a half written save (as in Slice).
	err = s.write(id, func(h *handle) error {
		pl := h.p.Plate(plate)
		if pl == nil {
			return notFoundf("call get_project to see the plates", "project %s has no plate %d", id, plate)
		}
		if len(pl.Instances) == 0 {
			return invalidf("add a model with add_model, or choose another plate", "plate %d has no objects", plate)
		}
		run.res.Revision = h.meta.Revision
		m := &meta{Name: h.meta.Name, Created: h.meta.Created, Updated: h.meta.Updated, Revision: 1, Spools: h.meta.Spools,
			Objects: h.meta.Objects, Plates: h.meta.Plates, Printer: h.meta.Printer}
		for i := range run.res.Rows {
			vid := compareCopyID(i)
			if err := os.Mkdir(run.sub.dir(vid), 0o755); err != nil {
				return errf(CodeInternal, "", "copying the project failed: %v", err)
			}
			if err := copyFile(filepath.Join(h.dir, projectFile), filepath.Join(run.sub.dir(vid), projectFile)); err != nil {
				return errf(CodeInternal, "check that the disk has room", "copying the project failed: %v", err)
			}
			if err := run.sub.writeMeta(vid, m); err != nil {
				return errf(CodeInternal, "", "copying the project failed: %v", err)
			}
		}
		return nil
	})
	if err != nil {
		return run, err
	}

	cur, err := run.sub.GetProject(compareCopyID(0))
	if err != nil {
		return run, err
	}
	run.res.Rows[0] = CompareRow{Name: CompareCurrent, Process: cur.Process}
	for i, v := range variants {
		row := &run.res.Rows[i+1]
		*row = CompareRow{Name: v.Name, Process: cur.Process, Values: v.Values, Arrange: v.Arrange}
		if err = run.apply(compareCopyID(i+1), cur.Process, v, row); err != nil {
			ae := *AsError(err)
			ae.Message = fmt.Sprintf("variant %q: %s", v.Name, ae.Message)
			return run, &ae
		}
	}
	return run, nil
}

// apply makes the copy vid the variant v and records in row what changed.
func (r *compareRun) apply(vid, process string, v CompareVariant, row *CompareRow) error {
	if v.Process != "" && v.Process != process {
		res, err := r.sub.SetPresets(vid, PresetsRequest{Process: v.Process, KeepChanges: true})
		if err != nil {
			return err
		}
		row.Process, row.Presets = res.Info.Process, res.Changed
		row.Notes = append(row.Notes, res.Warnings...)
		var kept []string
		for _, key := range res.Info.OverrideKeys {
			if _, set := v.Values[key]; set {
				continue
			}
			if o, ok := r.s.cfg.Catalog.Get(key); ok && o.Owner == "process" {
				kept = append(kept, key)
			}
		}
		if len(kept) > 0 {
			row.Notes = append(row.Notes, "the project's own changes stay on top of this process: "+strings.Join(kept, ", "))
		}
	}
	if len(v.Values) > 0 {
		res, err := r.sub.UpdateSettings(vid, SettingsRequest{Values: v.Values})
		if err != nil {
			return err
		}
		row.Changed, row.Forced = res.Changed, res.Forced
		row.Notes = append(row.Notes, res.Warnings...)
	}
	m, err := r.sub.readMeta(vid)
	if err != nil {
		return errf(CodeInternal, "", "%v", err)
	}
	row.Same = m.Revision == 1 && !v.Arrange // no change was saved
	return nil
}

// slice slices the rows one after another (the slicer uses every core) and
// fails only when none could be sliced.
func (r *compareRun) slice(ctx context.Context, log io.Writer) *Error {
	start := time.Now()
	todo, done, ok := 0, 0, 0
	for _, row := range r.res.Rows {
		if !row.Same {
			todo++
		}
	}
	for i := range r.res.Rows {
		row := &r.res.Rows[i]
		if row.Same {
			continue
		}
		done++
		fmt.Fprintf(log, "slicing %d of %d: %s\n", done, todo, row.Name)
		r.sliceRow(ctx, compareCopyID(i), slicer.MaxTimeout-time.Since(start), row)
		if ctx.Err() != nil {
			return nil
		}
		if row.Result != nil {
			ok++
		}
		_ = removeAll(r.sub.dir(compareCopyID(i))) // the G-code of a variant can be large
	}
	cur := r.res.Rows[0]
	for i := range r.res.Rows[1:] {
		if row := &r.res.Rows[i+1]; row.Same {
			row.Result, row.Cost, row.Error = cur.Result, cur.Cost, cur.Error
		}
	}
	r.res.ElapsedS = time.Since(start).Seconds()
	if ok == 0 {
		return cur.Error
	}
	return nil
}

func (r *compareRun) sliceRow(ctx context.Context, vid string, left time.Duration, row *CompareRow) {
	if left < time.Second {
		row.Error = errf(CodeSlicerError, fewerVariants, "not sliced: the comparison reached its limit of %s", slicer.MaxTimeout)
		return
	}
	out, err := r.sub.Slice(vid, SliceOptions{Plate: r.res.Plate, Arrange: row.Arrange, SkipThumbnails: true, Timeout: left, Ctx: ctx, throwaway: true})
	if err != nil {
		row.Error = AsError(err)
		// The log and the crash dumps go with the copy.
		delete(row.Error.Fields, "log_file")
		delete(row.Error.Fields, "crash_dumps")
		if row.Error.Fields["outcome"] == slicer.OutcomeTimedOut {
			row.Error.Hint = fewerVariants
		}
		// The usual hint is to arrange the project's own plate.
		if row.Name != CompareCurrent && !row.Arrange && row.Error.Fields["exit_name"] == "OBJECT_COLLISION_IN_SEQ_PRINT" {
			row.Error.Hint = "set arrange to true for this variant, so its objects get the gaps that printing by object needs"
		}
		return
	}
	for i := range out.Last.Plates {
		if out.Last.Plates[i].Plate == r.res.Plate {
			row.Result = &out.Last.Plates[i]
		}
	}
	if row.Result == nil {
		row.Error = errf(CodeSlicerError, "", "plate %d produced no G-code", r.res.Plate)
		return
	}
	if sum, err := gcodeinfo.ReadSummary(row.Result.GCodePath); err == nil {
		row.Cost = sum.TotalFilamentCost
	}
	row.Result.GCodePath = ""
	if row.Arrange && len(out.Last.Moved) == 0 {
		row.Notes = append(row.Notes, "arranging moved nothing")
	}
	if text := turnedText(out.Last.Moved); text != "" {
		row.Notes = append(row.Notes, text)
	}
	row.Notes = append(row.Notes, maskedNotes(row.Values, row.Result.Overrides)...)
}

// maskedNotes says where a setting of a variant has no effect, because the
// plate or an object, part or height range on it has its own value.
func maskedNotes(values map[string]any, ov *OverridesReport) []string {
	if ov == nil || len(values) == 0 {
		return nil
	}
	var out []string
	add := func(who string, lines []OverrideLine) {
		var keys []string
		for _, l := range lines {
			if _, ok := values[l.Key]; ok {
				keys = append(keys, l.Key)
			}
		}
		if len(keys) > 0 {
			out = append(out, fmt.Sprintf("%s has its own %s, which this variant does not change", who, strings.Join(keys, ", ")))
		}
	}
	add(fmt.Sprintf("plate %d", ov.Plate), ov.PlateLines)
	for _, o := range ov.Objects {
		add(fmt.Sprintf("object %q", o.Name), o.Lines)
		for _, p := range o.Parts {
			add(fmt.Sprintf("part %q of object %q", p.Name, o.Name), p.Lines)
		}
		for _, rg := range o.Ranges {
			add(fmt.Sprintf("the height range %g to %g mm of object %q", rg.From, rg.To, o.Name), rg.Lines)
		}
	}
	return dedupeStrings(out)
}

func (r *compareRun) close() {
	if r != nil && r.dir != "" {
		_ = removeAll(r.dir)
	}
}
