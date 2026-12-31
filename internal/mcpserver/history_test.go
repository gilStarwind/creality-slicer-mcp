package mcpserver

import (
	"strings"
	"testing"
)

func TestUndoChangeReplies(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.create(t, "Steps")
	contains(t, "empty list", pf.ok(t, "undo_change", map[string]any{"project": id, "list": true}), "1 (now)", "created the project", "No earlier version")
	if e := pf.errText(t, "undo_change", map[string]any{"project": id}); !strings.Contains(e, "nothing to undo") {
		t.Errorf("nothing to undo: %s", e)
	}
	pf.ok(t, "add_model", map[string]any{"project": id, "path": pf.stl, "name": "part"})
	pf.ok(t, "update_settings", map[string]any{"project": id, "values": map[string]any{"wall_loops": 4}})
	contains(t, "list", pf.ok(t, "undo_change", map[string]any{"project": id, "list": true}), "3 (now)", "changed wall_loops", "2 | ", "1 | ")

	out := pf.ok(t, "undo_change", map[string]any{"project": id})
	front := frontOf(t, out)
	if front["revision"] != 4 || front["restored_revision"] != 2 || front["redo_revision"] != 3 {
		t.Errorf("front %v", front)
	}
	contains(t, "undo", out, "back to how it was at revision 2", "- changed wall_loops", `"revision": 3}`)
	if strings.Contains(out, "last slice") {
		t.Error("a project without a slice has no old slice")
	}
	contains(t, "redo", pf.ok(t, "undo_change", map[string]any{"project": id, "revision": 3}), "revision 3, saved as revision 5")
	if e := pf.errText(t, "undo_change", map[string]any{"project": id, "revision": 3, "list": true}); !strings.Contains(e, "contradict") {
		t.Errorf("list with a revision: %s", e)
	}
}

func TestDuplicateProjectReply(t *testing.T) {
	pf := newProjFixture(t)
	id := pf.withModel(t, "Cube")
	out := pf.ok(t, "duplicate_project", map[string]any{"project": id, "name": "Try"})
	front := frontOf(t, out)
	if front["name"] != "Try" || front["project"] == id || front["revision"] != 1 {
		t.Errorf("front %v", front)
	}
	contains(t, "reply", out, "independent", "Next:")
	if e := pf.errText(t, "duplicate_project", map[string]any{"project": id, "name": "try"}); !strings.Contains(e, "already") {
		t.Errorf("a taken name: %s", e)
	}
}
