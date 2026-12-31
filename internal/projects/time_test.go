package projects

import (
	"math"
	"testing"
)

// The split is kept with the slice, and a slice from before it was gets it from
// its G-code when it is read again.
func TestReportSplitsTheTimeOfOldSlicesToo(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Time")
	e.addBox(t, info.ID, "a", 20, 20, 10)
	res, err := e.st.Slice(info.ID, SliceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := res.Last.Plates[0]
	sum := 0.0
	for _, part := range p.Times {
		sum += part.Seconds
	}
	if len(p.Times) == 0 || math.Abs(sum-float64(p.TimeSeconds)) > 1 {
		t.Fatalf("the parts add up to %.1f s of %d: %+v", sum, p.TimeSeconds, p.Times)
	}
	err = e.st.write(info.ID, func(h *handle) error {
		h.meta.LastSlice.Plates[0].Times = nil
		return e.st.writeMeta(info.ID, h.meta)
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := e.st.Report(info.ID, 1)
	if err != nil || len(rep.Plate.Times) != len(p.Times) || rep.Plate.Times[0].Feature != p.Times[0].Feature {
		t.Fatalf("%v: %+v, want %+v", err, rep, p.Times)
	}
}
