package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sairaph/creality-slicer-mcp/internal/projects"
)

type checkInput struct {
	Project string `json:"project"`
}

type findingFront struct {
	Code  string `yaml:"code"`
	Plate int    `yaml:"plate,omitempty"`
}

type checkFront struct {
	baseFront `yaml:",inline"`
	Ready     bool           `yaml:"ready"`
	Problems  []findingFront `yaml:"problems,omitempty"`
	Notes     []findingFront `yaml:"notes,omitempty"`
}

func (s *Server) checkProject(ctx context.Context, _ *mcp.CallToolRequest, in checkInput) (*mcp.CallToolResult, any, error) {
	be, fail := s.projectsOrFail(ctx)
	if fail != nil {
		return fail, nil, nil
	}
	res, err := be.Store.Check(in.Project)
	if err != nil {
		return projFailure(err), nil, nil
	}
	front := checkFront{baseFront: base(res.Info), Ready: len(res.Problems) == 0}
	var b strings.Builder
	list := func(title string, ws []projects.Warning) []findingFront {
		if len(ws) == 0 {
			return nil
		}
		var out []findingFront
		fmt.Fprintf(&b, "\n\n%s\n", title)
		for _, w := range ws {
			out = append(out, findingFront{w.Code, w.Plate})
			fmt.Fprintf(&b, "\n- %s", oneLine(w.Message))
		}
		return out
	}
	next := "slice_project."
	if front.Ready {
		b.WriteString("Ready to slice: the check found no problem.")
	} else {
		fmt.Fprintf(&b, "Not ready: %d problem(s) to fix before slicing.", len(res.Problems))
		next = "fix the problems, then check_project again. get_view shows the plate."
	}
	front.Problems = list("Problems:", res.Problems)
	front.Notes = list("Worth knowing:", res.Notes)
	b.WriteString("\n\nThe check does not judge the shape of a model: overhangs without supports, thin walls and a small first layer are for get_view and the sliced preview.")
	return successResult(front, nextLine(b.String(), next)), nil, nil
}
