package projects

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

func setWalls(t *testing.T, e *testEnv, id string, n int) {
	t.Helper()
	if _, err := e.st.UpdateSettings(id, SettingsRequest{Values: map[string]any{"wall_loops": n}}); err != nil {
		t.Fatal(err)
	}
}

func walls(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	v, err := e.st.SettingValue(id, "wall_loops")
	if err != nil {
		t.Fatal(err)
	}
	return v.Value
}

func undo(t *testing.T, e *testEnv, id string, rev int) *UndoResult {
	t.Helper()
	res, err := e.st.Undo(id, rev)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestUndoStepsBackAndCanBeUndone(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Undo").ID // revision 1, 3 walls
	e.addBox(t, id, "cube", 20, 20, 20)
	setWalls(t, e, id, 4)
	setWalls(t, e, id, 5) // revision 4

	res := undo(t, e, id, 0)
	if walls(t, e, id) != "4" || res.Info.Revision != 5 || res.Restored.Revision != 3 || res.Replaced.Revision != 4 {
		t.Fatalf("first undo: %s walls, %+v", walls(t, e, id), res)
	}
	if !reflect.DeepEqual(res.Undone, []string{"changed wall_loops"}) {
		t.Errorf("undone %q", res.Undone)
	}
	// Again steps further back instead of bringing the undone change back.
	if undo(t, e, id, 0); walls(t, e, id) != "3" {
		t.Errorf("second undo: %s walls", walls(t, e, id))
	}
	if res = undo(t, e, id, 0); len(res.Info.Objects) != 0 || !strings.HasPrefix(strings.Join(res.Undone, ""), "added ") {
		t.Errorf("third undo: %d objects, undone %q", len(res.Info.Objects), res.Undone)
	}
	_, err := e.st.Undo(id, 0)
	wantCode(t, err, CodeConflict)
	// Any kept revision can be brought back, the undone ones too.
	if undo(t, e, id, 4); walls(t, e, id) != "5" {
		t.Errorf("redo: %s walls", walls(t, e, id))
	}
	// From there undo steps back from what was restored.
	if undo(t, e, id, 0); walls(t, e, id) != "4" {
		t.Errorf("undo after the redo: %s walls", walls(t, e, id))
	}
	// A new change after an undo is undone on its own.
	setWalls(t, e, id, 9)
	if undo(t, e, id, 0); walls(t, e, id) != "4" {
		t.Errorf("undo of a change after an undo: %s walls", walls(t, e, id))
	}
	if undo(t, e, id, 0); walls(t, e, id) != "3" {
		t.Errorf("and one more: %s walls", walls(t, e, id))
	}

	for _, bad := range []struct {
		rev  int
		code string
	}{{-1, CodeInvalidInput}, {99, CodeNotFound}} {
		_, err := e.st.Undo(id, bad.rev)
		wantCode(t, err, bad.code)
	}
	info, _ := e.st.GetProject(id)
	_, err = e.st.Undo(id, info.Revision)
	wantCode(t, err, CodeInvalidInput)
}

func TestUndoMakesTheSliceStale(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Stale").ID
	e.addBox(t, id, "cube", 20, 20, 20)
	setWalls(t, e, id, 4)
	if _, err := e.st.Slice(id, SliceOptions{}); err != nil {
		t.Fatal(err)
	}
	if res := undo(t, e, id, 0); res.Info.LastSlice == nil || !res.Info.LastSlice.Stale {
		t.Errorf("last slice %+v", res.Info.LastSlice)
	}
}

func TestUndoOfAReplacedProject(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Target").ID
	e.addBox(t, id, "cube", 20, 20, 20)
	other := e.newProject(t, "Other").ID
	file := filepath.Join(t.TempDir(), "other.3mf")
	if _, err := e.st.Export(other, file, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.OpenProject(OpenRequest{Path: file, Into: id}); err != nil {
		t.Fatal(err)
	}
	if info, _ := e.st.GetProject(id); len(info.Objects) != 0 {
		t.Fatal("the content was not replaced")
	}
	res := undo(t, e, id, 0)
	if len(res.Info.Objects) != 1 || !strings.Contains(strings.Join(res.Undone, ""), "other.3mf") {
		t.Errorf("after the undo: %d objects, undone %q", len(res.Info.Objects), res.Undone)
	}
	if m, err := e.st.readMeta(id); err != nil || m.SourcePath != "" {
		t.Errorf("source path %q %v", m.SourcePath, err)
	}
}

func TestHistoryIsBoundedAndListed(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Long").ID
	for i := 0; i < maxHistoryVersions+5; i++ {
		setWalls(t, e, id, 4+i%2)
	}
	hist, err := e.st.History(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Earlier) != maxHistoryVersions || hist.Earlier[0].Revision != hist.Current.Revision-1 || hist.Current.Change != "changed wall_loops" {
		t.Errorf("%d earlier, current %+v", len(hist.Earlier), hist.Current)
	}
	entries, _ := os.ReadDir(e.st.historyDir(id))
	if len(entries) != 2*maxHistoryVersions+1 { // and the current record
		t.Errorf("%d files in the history", len(entries))
	}
	// Over the size limit the newest version still stays.
	e.st.pruneHistory(id, maxHistoryVersions, 1)
	if hist, _ = e.st.History(id); len(hist.Earlier) != 1 || hist.Earlier[0].Revision != hist.Current.Revision-1 {
		t.Errorf("after the size limit: %+v", hist.Earlier)
	}
	undo(t, e, id, 0)
}

func TestUndoReachesTheOldestKeptVersion(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Deep").ID
	for i := 0; i < maxHistoryVersions; i++ {
		setWalls(t, e, id, 4+i%2)
	}
	for i := 0; i < maxHistoryVersions; i++ {
		undo(t, e, id, 0)
	}
	if walls(t, e, id) != "3" {
		t.Errorf("%s walls after undoing everything", walls(t, e, id))
	}
	_, err := e.st.Undo(id, 0)
	wantCode(t, err, CodeConflict)
	// The next change brings the history back to its size.
	setWalls(t, e, id, 8)
	if hist, _ := e.st.History(id); len(hist.Earlier) != maxHistoryVersions {
		t.Errorf("%d versions after a change", len(hist.Earlier))
	}
	if undo(t, e, id, 0); walls(t, e, id) != "3" {
		t.Errorf("%s walls", walls(t, e, id))
	}
}

// asOlderBuild rewrites job.json as a build that knows no history does.
func asOlderBuild(t *testing.T, e *testEnv, id string, changes int) {
	t.Helper()
	m, err := e.st.readMeta(id)
	if err != nil {
		t.Fatal(err)
	}
	m.Change, m.SameAs = "", 0
	m.Revision += changes
	if err := e.st.writeMeta(id, m); err != nil {
		t.Fatal(err)
	}
}

func TestUndoNextToAnOlderBuild(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Mixed").ID
	setWalls(t, e, id, 4)
	setWalls(t, e, id, 5) // revision 3
	undo(t, e, id, 0)     // revision 4, the content of 2
	// It only recorded a slice: the undo still steps back, not forward.
	asOlderBuild(t, e, id, 0)
	if undo(t, e, id, 0); walls(t, e, id) != "3" {
		t.Errorf("%s walls", walls(t, e, id))
	}
	// It changed the project and kept nothing: undo does not skip over that.
	setWalls(t, e, id, 6)
	asOlderBuild(t, e, id, 2)
	_, err := e.st.Undo(id, 0)
	wantCode(t, err, CodeConflict)
	if !strings.Contains(err.Error(), "was not kept") || walls(t, e, id) != "6" {
		t.Errorf("%v, %s walls", err, walls(t, e, id))
	}
	// The next change is kept again.
	setWalls(t, e, id, 7)
	if undo(t, e, id, 0); walls(t, e, id) != "6" {
		t.Errorf("%s walls", walls(t, e, id))
	}
}

func TestUndoAfterAnInterruptedReplacement(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Aside").ID
	setWalls(t, e, id, 4) // revision 2
	m, err := e.st.readMeta(id)
	if err != nil {
		t.Fatal(err)
	}
	// open_project into stopped after it moved the file aside.
	if err := e.st.keepVersion(id, m); err != nil {
		t.Fatal(err)
	}
	m.Pending = true
	if err := e.st.writeMeta(id, m); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(e.st.dir(id), projectFile)
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	if info, err := e.st.GetProject(id); err != nil || info.Revision != 3 {
		t.Fatalf("%+v %v", info, err)
	}
	if undo(t, e, id, 0); walls(t, e, id) != "4" {
		t.Errorf("%s walls", walls(t, e, id))
	}
}

func TestARefusedChangeKeepsNoVersion(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Refused").ID
	if _, err := e.st.UpdateSettings(id, SettingsRequest{Values: map[string]any{"no_such_key": 1}}); err == nil {
		t.Fatal("accepted")
	}
	if hist, _ := e.st.History(id); len(hist.Earlier) != 0 {
		t.Errorf("versions %+v", hist.Earlier)
	}
	_, err := e.st.Undo(id, 0)
	wantCode(t, err, CodeConflict)
}

func TestAnUnreadableVersionLeavesTheProject(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Damaged").ID
	setWalls(t, e, id, 4)
	writeFile(t, historyFile(e.st.historyDir(id), 1), "not a 3mf")
	_, err := e.st.Undo(id, 0)
	wantCode(t, err, CodeInternal)
	if walls(t, e, id) != "4" {
		t.Error("the project changed")
	}
	if info, _ := e.st.GetProject(id); info.Revision != 2 {
		t.Errorf("revision %d", info.Revision)
	}
}

func TestDuplicateIsIndependent(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Lamp").ID
	e.addBox(t, id, "cube", 20, 20, 20)
	setWalls(t, e, id, 4)
	if _, err := e.st.Slice(id, SliceOptions{}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(e.st.dir(id), metaFile))
	if err != nil {
		t.Fatal(err)
	}
	dup, err := e.st.Duplicate(id, "")
	if err != nil {
		t.Fatal(err)
	}
	if dup.ID == id || dup.Name != "Lamp copy" || dup.Revision != 1 || len(dup.Objects) != 1 || dup.LastSlice != nil || walls(t, e, dup.ID) != "4" {
		t.Errorf("copy %+v", dup)
	}
	if after, _ := os.ReadFile(filepath.Join(e.st.dir(id), metaFile)); string(after) != string(before) {
		t.Error("the original changed")
	}
	if again, err := e.st.Duplicate(id, ""); err != nil || again.Name != "Lamp copy 2" {
		t.Errorf("second copy %+v %v", again, err)
	}
	setWalls(t, e, dup.ID, 7)
	if walls(t, e, id) != "4" {
		t.Error("a change to the copy reached the original")
	}
	if _, err := e.st.Slice(dup.ID, SliceOptions{}); err != nil {
		t.Errorf("the copy does not slice: %v", err)
	}
	_, err = e.st.Duplicate(id, " lamp COPY ")
	wantCode(t, err, CodeConflict)
	_, err = e.st.Duplicate("nothing", "x")
	wantCode(t, err, CodeNotFound)
}

func TestSpoolLinksFollowUndoAndCopies(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Spools").ID
	links := []SpoolLink{{Slot: "1A"}}
	if err := e.st.write(id, func(h *handle) error { h.meta.Spools = links; h.touchAll(); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := e.st.write(id, func(h *handle) error { h.meta.Spools = nil; h.touchAll(); return nil }); err != nil {
		t.Fatal(err)
	}
	undo(t, e, id, 0)
	if m, _ := e.st.readMeta(id); !reflect.DeepEqual(m.Spools, links) {
		t.Errorf("after the undo %+v", m.Spools)
	}
	dup, err := e.st.Duplicate(id, "Two")
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := e.st.readMeta(dup.ID); !reflect.DeepEqual(m.Spools, links) {
		t.Errorf("in the copy %+v", m.Spools)
	}
}

// A project whose current file cannot be read is not changed by a failed keep.
func TestAChangeFailsWhenItsVersionCannotBeKept(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Full").ID
	writeFile(t, e.st.historyDir(id), "a file in the way of the folder")
	_, err := e.st.UpdateSettings(id, SettingsRequest{Values: map[string]any{"wall_loops": 6}})
	var ae *Error
	if !errors.As(err, &ae) || !strings.Contains(ae.Message, "nothing was changed") {
		t.Fatalf("error %v", err)
	}
	if walls(t, e, id) != "3" {
		t.Error("the change was saved")
	}
	p, err := threemf.Open(filepath.Join(e.st.dir(id), projectFile))
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
}
