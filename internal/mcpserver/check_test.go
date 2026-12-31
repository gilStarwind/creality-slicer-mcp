package mcpserver

import (
	"strings"
	"testing"
)

func TestCheckProjectReplies(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.create(t, "Look")
	out := pf.ok(t, "check_project", map[string]any{"project": id})
	if frontOf(t, out)["ready"] != false {
		t.Error("an empty project is not ready")
	}
	contains(t, "empty", out, "code: no_objects", "Not ready: 1 problem(s)", "add_model", "Next: fix the problems")

	pf.ok(t, "add_model", map[string]any{"project": id, "path": pf.stl, "name": "part"})
	out = pf.ok(t, "check_project", map[string]any{"project": id})
	front := frontOf(t, out)
	if front["ready"] != true || front["revision"] != 2 {
		t.Errorf("front %v", front)
	}
	contains(t, "good", out, "Ready to slice", "Next: slice_project")

	reply := pf.ok(t, "update_object", map[string]any{"project": id, "object": "part", "position": []any{900, 60}})
	contains(t, "the change itself", reply, "completely off the plate")
	out = pf.ok(t, "check_project", map[string]any{"project": id})
	contains(t, "off the plate", out, "code: outside_bed", "plate: 1", "completely off the plate")
	if strings.Contains(out, "Worth knowing") {
		t.Error("an empty list has no heading")
	}
	pf.errText(t, "check_project", map[string]any{"project": "nothing"})
}

// The reply names an action that is not at the top of a layer each time, also
// when the plate had such an action before.
func TestSetLayerActionsNamesAnActionBetweenLayers(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.withModel(t, "Between")
	for _, z := range []float64{1.05, 1.51} {
		out := pf.ok(t, "set_layer_actions", map[string]any{"project": id, "actions": []map[string]any{{"z": z, "type": "pause"}}})
		contains(t, "reply", out, "is not at the top of a layer")
	}
}
