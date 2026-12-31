package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sairaph/creality-slicer-mcp/internal/projects"
)

func (s *Server) registerHistoryTools() {
	addTool(s.mcpServer, "check_project", inputSchema[checkInput](nil), s.checkProject)
	addTool(s.mcpServer, "duplicate_project", inputSchema[duplicateInput](nil), s.duplicateProject)
	addTool(s.mcpServer, "undo_change", withRange(inputSchema[undoInput](map[string]string{"list": "false", "include_screenshot": "true"}), 1, 1e6, "revision"), s.undoChange)
}

// --- duplicate_project ---

type duplicateInput struct {
	Project string  `json:"project"`
	Name    *string `json:"name,omitempty"`
}

type duplicateFront struct {
	baseFront `yaml:",inline"`
	Objects   int `yaml:"objects"`
	Plates    int `yaml:"plates"`
}

func (s *Server) duplicateProject(ctx context.Context, _ *mcp.CallToolRequest, in duplicateInput) (*mcp.CallToolResult, any, error) {
	be, fail := s.projectsOrFail(ctx)
	if fail != nil {
		return fail, nil, nil
	}
	info, err := be.Store.Duplicate(in.Project, deref(in.Name))
	if err != nil {
		return projFailure(err), nil, nil
	}
	front := duplicateFront{baseFront: base(info), Objects: len(info.Objects), Plates: len(info.Plates)}
	body := fmt.Sprintf("Copied the project to `%s` (id `%s`). The two are independent: a change to one does not touch the other. The copy has no slice and no earlier versions.", oneLine(info.Name), info.ID)
	return successResult(front, nextLine(body, fmt.Sprintf("change the copy with {\"project\": \"%s\"}, or slice_project.", info.ID))), nil, nil
}

// --- undo_change ---

type undoInput struct {
	Project           string `json:"project"`
	Revision          *int   `json:"revision,omitempty"`
	List              *bool  `json:"list,omitempty"`
	IncludeScreenshot *bool  `json:"include_screenshot,omitempty"`
}

type versionFront struct {
	Revision int    `yaml:"revision"`
	Change   string `yaml:"change,omitempty"`
	SameAs   int    `yaml:"same_as,omitempty"`
}

type undoFront struct {
	baseFront    `yaml:",inline"`
	Restored     int            `yaml:"restored_revision,omitempty"`
	RedoRevision int            `yaml:"redo_revision,omitempty"`
	Undone       []string       `yaml:"undone,omitempty"`
	Earlier      []versionFront `yaml:"earlier,omitempty"`
}

func (s *Server) undoChange(ctx context.Context, _ *mcp.CallToolRequest, in undoInput) (*mcp.CallToolResult, any, error) {
	be, fail := s.projectsOrFail(ctx)
	if fail != nil {
		return fail, nil, nil
	}
	if boolOr(in.List, false) {
		if in.Revision != nil {
			return invalidInput("list and revision contradict each other.", "Pass list true to see the versions, or a revision to go back to it."), nil, nil
		}
		return s.listVersions(be, in.Project), nil, nil
	}
	rev := 0
	if in.Revision != nil {
		rev = *in.Revision
	}
	res, err := be.Store.Undo(in.Project, rev)
	if err != nil {
		return projFailure(err), nil, nil
	}
	info := res.Info
	front := undoFront{baseFront: base(info), Restored: res.Restored.Revision, RedoRevision: res.Replaced.Revision, Undone: res.Undone}
	var b strings.Builder
	fmt.Fprintf(&b, "The project is back to how it was at revision %d, saved as revision %d.", res.Restored.Revision, info.Revision)
	if len(res.Undone) > 0 {
		b.WriteString("\n\nUndone:\n")
		for _, c := range res.Undone {
			b.WriteString("- " + oneLine(c) + "\n")
		}
	}
	text := strings.TrimRight(b.String(), "\n")
	if info.LastSlice != nil {
		text += "\n\nThe last slice is older than this change: slice again before printing."
	}
	text += fmt.Sprintf("\n\nTo take this back, call undo_change with {\"project\": \"%s\", \"revision\": %d}.", info.ID, res.Replaced.Revision)
	out := successResult(front, nextLine(text, "get_project to see the project, undo_change again to step further back, or slice_project."))
	return s.withScreenshot(be, out, in.IncludeScreenshot, info.ID, 0, nil, false), nil, nil
}

func (s *Server) listVersions(be ProjectBackend, ref string) *toolResult {
	hist, err := be.Store.History(ref)
	if err != nil {
		return projFailure(err)
	}
	info, err := be.Store.GetProject(hist.ProjectID)
	if err != nil {
		return projFailure(err)
	}
	front := undoFront{baseFront: base(info)}
	var b strings.Builder
	b.WriteString("revision | saved (UTC) | objects | plates | made by\n")
	row := func(v projects.Version, note string) {
		change := orDefault(v.Change, "not recorded")
		fmt.Fprintf(&b, "%d%s | %s | %d | %d | %s\n", v.Revision, note, timeText(v.Saved), v.Objects, v.Plates, pipeSafe(change))
	}
	row(hist.Current, " (now)")
	for _, v := range hist.Earlier {
		front.Earlier = append(front.Earlier, versionFront{Revision: v.Revision, Change: v.Change, SameAs: v.SameAs})
		row(v, "")
	}
	if len(hist.Earlier) == 0 {
		return successResult(front, nextLine(b.String()+"\nNo earlier version is kept yet: the next change keeps the present one.", "update_settings or another change, or slice_project."))
	}
	return successResult(front, nextLine(b.String()+"\nThe newest 20 versions are kept, fewer when they are large.", fmt.Sprintf("undo_change with {\"project\": \"%s\"} to undo the last change, or with a revision to go back to it.", info.ID)))
}
