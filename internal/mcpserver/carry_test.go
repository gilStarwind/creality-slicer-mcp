package mcpserver

import (
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/projects"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

func TestInnerText(t *testing.T) {
	normal := func(filament int) projects.PartInfo {
		return projects.PartInfo{Subtype: threemf.SubtypeNormal, Filament: filament}
	}
	modifier := projects.PartInfo{Subtype: threemf.SubtypeModifier, Filament: 3}
	for _, tc := range []struct {
		o    projects.ObjectInfo
		want string
	}{
		{projects.ObjectInfo{Filament: 1, Parts: []projects.PartInfo{normal(0)}}, ""},
		{projects.ObjectInfo{Filament: 1, Parts: []projects.PartInfo{normal(0), modifier}}, ", 2 parts"},
		{projects.ObjectInfo{Filament: 2, Parts: []projects.PartInfo{normal(0), normal(1), normal(2)}, Ranges: 1}, ", 3 parts with filaments 1, 2, 1 height range(s)"},
	} {
		if got := innerText(tc.o); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
