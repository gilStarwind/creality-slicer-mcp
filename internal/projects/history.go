package projects

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// Every change keeps the version it replaces in the project's history folder,
// as r<revision>.3mf with a record r<revision>.json, so Undo can bring it back.
// Undo is itself a change: the revision rises and the replaced version is kept
// too, so an undo can be undone.
const historyDirName = "history"

// What the history holds at most after a change; the newest version always
// stays. An undo prunes at undoSlack times these limits only: it keeps the
// version it replaces, and must not push out the ones further undos go to.
const (
	undoSlack          = 3
	maxHistoryVersions = 20
	maxHistoryBytes    = 200 << 20
)

// Version is a kept version of a project: its record in the history folder.
type Version struct {
	Revision int       `json:"revision"`
	Saved    time.Time `json:"saved"`
	// Change says in words which change made this version ("" when unknown).
	Change string `json:"change,omitempty"`
	// SameAs is the revision whose content this version repeats (an undo made
	// it); 0 for a version with content of its own.
	SameAs     int         `json:"same_as,omitempty"`
	Objects    int         `json:"objects"`
	Plates     int         `json:"plates"`
	SourcePath string      `json:"source_path,omitempty"`
	Spools     []SpoolLink `json:"spools,omitempty"`
}

// content is the revision whose content the version has.
func (v Version) content() int {
	if v.SameAs > 0 {
		return v.SameAs
	}
	return v.Revision
}

func versionOf(m *meta) Version {
	return Version{Revision: m.Revision, Saved: m.Updated, Change: m.Change, SameAs: m.SameAs, Objects: m.Objects, Plates: m.Plates,
		SourcePath: m.SourcePath, Spools: m.Spools}
}

// currentRecord repeats the record of the current version in the history folder:
// an older build of this server that rewrites job.json (after a slice, say)
// drops the fields it does not know.
const currentRecord = "current.json"

// noteCurrent writes the current record, best effort.
func (s *Store) noteCurrent(id string, m *meta) {
	if s.cfg.NoHistory || m.Revision <= 1 {
		return
	}
	if data, err := json.Marshal(versionOf(m)); err == nil && os.MkdirAll(s.historyDir(id), 0o755) == nil {
		_ = domain.WriteFileAtomic(filepath.Join(s.historyDir(id), currentRecord), append(data, '\n'), 0o600)
	}
}

// currentVersion is the version a project is at.
func (s *Store) currentVersion(id string, m *meta) Version {
	v := versionOf(m)
	if v.Change != "" || v.SameAs > 0 {
		return v
	}
	if data, err := os.ReadFile(filepath.Join(s.historyDir(id), currentRecord)); err == nil {
		var noted Version
		if json.Unmarshal(data, &noted) == nil && noted.Revision == v.Revision {
			v.Change, v.SameAs = noted.Change, noted.SameAs
		}
	}
	return v
}

func (s *Store) historyDir(id string) string { return filepath.Join(s.dir(id), historyDirName) }

func historyFile(dir string, revision int) string {
	return filepath.Join(dir, fmt.Sprintf("r%d.3mf", revision))
}

func historyRecord(dir string, revision int) string {
	return filepath.Join(dir, fmt.Sprintf("r%d.json", revision))
}

// keepVersion copies the project file as it is on disk into the history; m is
// its record. Call it under the write lock, before the file is replaced.
func (s *Store) keepVersion(id string, m *meta) error {
	if s.cfg.NoHistory || m.Revision < 1 {
		return nil // revision 0 is a project that is still being created
	}
	dir := s.historyDir(id)
	failed := func(err error) error {
		return errf(CodeInternal, "check that the projects folder is writable and has room, then repeat the call",
			"nothing was changed: the current version could not be kept for undo: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return failed(err)
	}
	if err := copyFileAtomic(filepath.Join(s.dir(id), projectFile), historyFile(dir, m.Revision)); err != nil {
		return failed(err)
	}
	// The record comes last: a version without one is not listed.
	data, err := json.MarshalIndent(s.currentVersion(id, m), "", "  ")
	if err != nil {
		return failed(err)
	}
	if err := domain.WriteFileAtomic(historyRecord(dir, m.Revision), append(data, '\n'), 0o600); err != nil {
		return failed(err)
	}
	return nil
}

// versions lists the kept versions older than the revision current, newest first.
func (s *Store) versions(id string, current int) []Version {
	dir := s.historyDir(id)
	var out []Version
	for _, rev := range historyRevisions(dir) {
		if rev >= current {
			continue // left by a change that did not finish
		}
		data, err := os.ReadFile(historyRecord(dir, rev))
		if err != nil {
			continue
		}
		var v Version
		if json.Unmarshal(data, &v) != nil || v.Revision != rev {
			continue
		}
		if _, err := os.Stat(historyFile(dir, rev)); err != nil {
			continue
		}
		out = append(out, v)
	}
	return out
}

var historyNameRE = regexp.MustCompile(`^r(\d+)\.(3mf|json)$`)

// historyRevisions lists the revisions with a file in the history folder,
// newest first.
func historyRevisions(dir string) []int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	seen := map[int]bool{}
	var out []int
	for _, e := range entries {
		m := historyNameRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if rev, err := strconv.Atoi(m[1]); err == nil && !seen[rev] {
			seen[rev] = true
			out = append(out, rev)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out
}

// pruneHistory removes the oldest versions beyond the limits, best effort.
func (s *Store) pruneHistory(id string, maxVersions int, maxBytes int64) {
	dir := s.historyDir(id)
	var total int64
	for i, rev := range historyRevisions(dir) {
		if info, err := os.Stat(historyFile(dir, rev)); err == nil {
			total += info.Size()
		}
		if i == 0 || (i < maxVersions && total <= maxBytes) {
			continue
		}
		_ = os.Remove(historyRecord(dir, rev))
		_ = os.Remove(historyFile(dir, rev))
	}
}

// History is the current version of a project and the earlier ones that are kept.
type History struct {
	ProjectID string
	Current   Version
	Earlier   []Version // newest first
}

// History lists the versions Undo can go back to.
func (s *Store) History(ref string) (*History, error) {
	var out *History
	err := s.read(ref, func(h *handle) error {
		out = &History{ProjectID: h.id, Current: s.currentVersion(h.id, h.meta), Earlier: s.versions(h.id, h.meta.Revision)}
		return nil
	})
	return out, err
}

// UndoResult reports an undo.
type UndoResult struct {
	Info *Info
	// Replaced is the version that was current; it is kept, so the undo can be
	// undone. Restored is the version whose content is back.
	Replaced, Restored Version
	// Undone lists the changes that were taken back, newest first; empty when a
	// revision was given.
	Undone []string
}

// Undo brings back the content of an earlier version: the one before the last
// change (revision 0; repeated calls step further back), or the given one.
func (s *Store) Undo(ref string, revision int) (*UndoResult, error) {
	if revision < 0 {
		return nil, invalidf("give a revision from the history, or none to undo the last change", "%d is not a revision", revision)
	}
	res := &UndoResult{}
	err := s.write(ref, func(h *handle) error {
		cur := s.currentVersion(h.id, h.meta)
		// Without a revision: the version right before the content the project has.
		// When that one was not kept, an older one is never taken in its place.
		want := revision
		if want == 0 {
			want = cur.content() - 1
		}
		kept := s.versions(h.id, cur.Revision)
		var target *Version
		for i := range kept {
			if kept[i].Revision == want {
				target = &kept[i]
				break
			}
		}
		if target == nil {
			var revs []string
			for _, v := range kept {
				revs = append(revs, strconv.Itoa(v.Revision))
			}
			switch {
			case revision > 0 && revision == cur.Revision:
				return invalidf("give an earlier revision, or none to undo the last change", "the project is at revision %d already", revision)
			case revision > 0 && len(revs) > 0:
				return notFoundf("kept revisions: "+strings.Join(revs, ", "), "project %s keeps no revision %d", h.id, revision)
			case len(revs) > 0 && want > 0:
				return conflictf("give one of the kept revisions to go back to it: "+strings.Join(revs, ", "),
					"the version of project %s before its last change (revision %d) was not kept", h.id, want)
			case len(revs) > 0:
				return conflictf("give one of the kept revisions to go back to it: "+strings.Join(revs, ", "), "project %s has no earlier change to undo", h.id)
			}
			return conflictf("changes are kept from the first one made with this version of the server", "project %s has nothing to undo", h.id)
		}
		p, err := threemf.Open(historyFile(s.historyDir(h.id), target.Revision))
		if err != nil {
			return errf(CodeInternal, "go back to another revision", "revision %d of project %s cannot be read: %v", target.Revision, h.id, err)
		}
		p.Now = s.now
		h.p.Close()
		h.p, h.meshes = p, nil
		h.meta.Spools, h.meta.SourcePath = target.Spools, target.SourcePath
		h.sameAs = target.content()
		h.what = fmt.Sprintf("went back to revision %d", target.Revision)
		h.touchAll()
		res.Replaced, res.Restored = cur, *target
		if revision == 0 {
			res.Undone = undoneChange(cur, kept)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res.Info, err = s.info(ref); err != nil {
		return nil, err
	}
	return res, nil
}

// undoneChange is the change that made the content of cur, when it is known.
func undoneChange(cur Version, kept []Version) []string {
	made := cur
	for _, v := range kept {
		if cur.SameAs > 0 && v.Revision == cur.SameAs {
			made = v
		}
	}
	if made.Change == "" || made.SameAs > 0 {
		return nil
	}
	return []string{made.Change}
}

// Duplicate copies a project under a new id: its objects, settings, presets and
// spool links, without its slices, G-code and history. Without a name the copy
// is called "<name> copy".
func (s *Store) Duplicate(ref, name string) (*Info, error) {
	name = strings.TrimSpace(name)
	items, err := s.List()
	if err != nil {
		return nil, errf(CodeInternal, "", "%v", err)
	}
	taken := func(n string) bool {
		for _, it := range items {
			if strings.EqualFold(it.Name, n) || strings.EqualFold(it.ID, n) {
				return true
			}
		}
		return false
	}
	if name != "" && taken(name) {
		return nil, conflictf("choose another name, or give none", "there is already a project called %q", name)
	}
	var id string
	// The writer lock makes sure the copy never sees a half written save.
	err = s.write(ref, func(h *handle) error {
		if name == "" {
			name = h.meta.Name + " copy"
			for n := 2; taken(name); n++ {
				name = fmt.Sprintf("%s copy %d", h.meta.Name, n)
			}
		}
		var err error
		if id, err = s.makeProjectDir(name); err != nil {
			return err
		}
		m := &meta{Name: name, Created: s.now(), Updated: s.now(), Revision: 1, Change: "copied from " + h.id, SourcePath: h.meta.SourcePath,
			Objects: len(h.p.Objects), Plates: len(h.p.Plates), Printer: h.meta.Printer, Spools: h.meta.Spools}
		if h.p.Settings != nil {
			m.Printer = h.p.Settings.String("printer_settings_id")
		}
		err = copyFile(filepath.Join(h.dir, projectFile), filepath.Join(s.dir(id), projectFile))
		if err == nil {
			err = s.writeMeta(id, m)
		}
		if err != nil {
			_ = removeAll(s.dir(id))
			return errf(CodeInternal, "check that the projects folder is writable and has room, then repeat the call", "copying the project failed: %v", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.info(id)
}

// settingsChangeText names the settings of an update for the history.
func settingsChangeText(scope string, req SettingsRequest) string {
	keys := sortedValueKeys(req.Values)
	text := strings.Join(keys[:min(len(keys), 4)], ", ")
	if n := len(keys) - 4; n > 0 {
		text += fmt.Sprintf(" and %d more", n)
	}
	text = "changed " + text
	if scope == ScopeProject {
		return text
	}
	if targets := len(req.Targets); targets > 1 {
		return fmt.Sprintf("%s of %d targets", text, targets)
	} else if targets == 1 {
		return text + " of " + req.Targets[0]
	}
	if req.Target != "" {
		return text + " of " + req.Target
	}
	return text
}
