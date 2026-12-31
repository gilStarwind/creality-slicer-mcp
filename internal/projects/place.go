package projects

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
)

// placed is one instance the automatic placement works on.
type placed struct {
	objectID, instanceID int
	name                 string
	transform            mesh.Matrix
	m                    *mesh.Mesh
}

// planePlacements lists the instances of a plate that have geometry.
func (h *handle) plateInstances(plate int) []placed {
	pl := h.p.Plate(plate)
	if pl == nil {
		return nil
	}
	var out []placed
	for _, in := range pl.Instances {
		o := h.p.Object(in.ObjectID)
		items := h.p.ItemsOf(in.ObjectID)
		if o == nil || in.InstanceID < 0 || in.InstanceID >= len(items) {
			continue
		}
		m, err := h.objectMesh(o)
		if err != nil {
			continue
		}
		out = append(out, placed{in.ObjectID, in.InstanceID, o.Name, h.itemT(in.ObjectID, in.InstanceID), m})
	}
	return out
}

// autoPlace is the tools' own "orient" and "arrange", applied to the project
// (the slicer's placement is never used, so the result is the same whatever
// the installed version does). Orient lays every instance on its largest flat
// face; arrange packs the instances of the plate with the same rules as
// add_model (gap, margin, wipe tower kept free), largest first. Both keep the
// scale and write the new transforms into the project. The result says by how
// many degrees arrange turned an instance about Z.
func (h *handle) autoPlace(plate int, orient, arrange bool) (map[instanceKey]float64, error) {
	turns := map[instanceKey]float64{}
	insts := h.plateInstances(plate)
	if orient {
		for i, p := range insts {
			scale, rot := decompose(p.transform)
			L := linearFor(scale, rot)
			flat, ok := mesh.LayFlat(p.m.Transformed(L))
			if !ok {
				continue
			}
			L = L.Then(flat)
			oldB, _ := bboxOf(p.m, p.transform)
			newB, ok := bboxOf(p.m, L)
			if !ok {
				continue
			}
			oc, nc := center3(oldB), center3(newB)
			T := L
			T[9], T[10], T[11] = oc[0]-nc[0], oc[1]-nc[1], -float64(newB.Min[2])
			if T != p.transform {
				if err := h.setItemT(p.objectID, p.instanceID, T); err != nil {
					return nil, errf(CodeInternal, "", "%v", err)
				}
				insts[i].transform = T
			}
		}
	}
	if arrange {
		// Side by side as boxes, else by outline.
		to, err := h.arrangeBoxes(plate, insts)
		if err != nil {
			var ok bool
			if to, turns, ok = h.arrangeOutlines(plate, insts); !ok {
				if len(insts) > 1 && h.plateSequence(plate) != "by object" {
					for _, p := range insts {
						if h.tooLarge(part{p.m, p.transform, h.needsBox(h.p.Object(p.objectID), nil)}, true) {
							b, _ := bboxOf(p.m, p.transform)
							s := size3(b)
							return nil, conflictf("scale it down or split it",
								"cannot arrange plate %d: %q (%.1f x %.1f mm) does not fit even on the empty plate with a %g mm margin to the bed edge", plate, p.name, s[0], s[1], PlacementMargin)
						}
					}
					return nil, conflictf("remove or shrink objects, move some to another plate, or place them yourself with update_object",
						"cannot arrange plate %d: its %d objects do not all fit, neither side by side nor by their outlines, with a %g mm gap between objects and a %g mm margin to the bed edge",
						plate, len(insts), PlacementGap, PlacementMargin)
				}
				return nil, err
			}
		}
		for i, p := range insts {
			if to[i] == p.transform {
				continue
			}
			if err := h.setItemT(p.objectID, p.instanceID, to[i]); err != nil {
				return nil, errf(CodeInternal, "", "%v", err)
			}
		}
	}
	h.touchPlate(plate)
	return turns, nil
}

// arrangeBoxes packs the bounding boxes of the instances and returns the new
// transforms in the same order.
func (h *handle) arrangeBoxes(plate int, insts []placed) ([]mesh.Matrix, error) {
	type item struct {
		at      int
		c       [3]float64
		w, d, h float64
	}
	to := make([]mesh.Matrix, len(insts))
	items := make([]item, 0, len(insts))
	for i, p := range insts {
		to[i] = p.transform
		b, ok := bboxOf(p.m, p.transform)
		if !ok {
			continue
		}
		s := size3(b)
		items = append(items, item{i, center3(b), s[0], s[1], s[2]})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].w*items[i].d > items[j].w*items[j].d })
	var taken []rect
	var takenH []float64
	for _, it := range items {
		h.placeHeight = it.h
		h.takenHeights = takenH
		x, y, ok := h.findSpot(plate, it.w, it.d, taken)
		if !ok {
			return nil, conflictf("remove or shrink objects, move some to another plate, or place them yourself with update_object",
				"cannot arrange plate %d: %q (%.1f x %.1f mm) does not fit with a %g mm gap between objects and a %g mm margin to the bed edge",
				plate, insts[it.at].name, it.w, it.d, PlacementGap, PlacementMargin)
		}
		if math.Abs(x-it.c[0]) > 1e-9 || math.Abs(y-it.c[1]) > 1e-9 {
			to[it.at][9] += x - it.c[0]
			to[it.at][10] += y - it.c[1]
		}
		taken = append(taken, rect{x - it.w/2, y - it.d/2, x + it.w/2, y + it.d/2})
		takenH = append(takenH, it.h)
	}
	return to, nil
}

// arrangeOutlines packs the outlines of the instances, turned about Z where that
// is needed, and returns the new transforms and the turns. A plate that is packed
// well already stays as it is.
func (h *handle) arrangeOutlines(plate int, insts []placed) ([]mesh.Matrix, map[instanceKey]float64, bool) {
	pk := h.packerFor(plate, nil)
	if pk == nil {
		return nil, nil, false
	}
	to, turns := make([]mesh.Matrix, len(insts)), map[instanceKey]float64{}
	parts := make([]part, len(insts))
	for i, p := range insts {
		to[i] = p.transform
		parts[i] = part{p.m, p.transform, h.needsBox(h.p.Object(p.objectID), nil)}
	}
	if pk.keeps(parts) {
		return to, turns, true
	}
	for i := range parts {
		parts[i].l = linear(parts[i].l)
	}
	spots, ok := pk.pack(parts, true)
	if !ok {
		return nil, nil, false
	}
	for i, p := range insts {
		to[i] = spots[i].apply(p.transform)
		if t := spots[i].turn; t != 0 {
			turns[instanceKey{p.objectID, p.instanceID}] = t
		}
	}
	return to, turns, true
}

// AutoPlace applies orient and/or arrange to a plate (0 = every plate with
// objects) as a project change, for slice_project and for direct use.
func (s *Store) AutoPlace(ref string, plate int, orient, arrange bool) (*Info, error) {
	if !orient && !arrange {
		return nil, invalidf("choose orient, arrange or both", "nothing to do")
	}
	err := s.write(ref, func(h *handle) error {
		h.what = "arranged objects"
		_, err := h.autoPlaceScope(plate, orient, arrange)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.info(ref)
}

// ObjectMove is one object the tools' own placement moved: where it was and
// where it is now, as positions on its plate (the centre of its bounding box),
// whether orient turned it, and by how many degrees about Z (counterclockwise
// seen from above) arrange turned it to make everything fit.
type ObjectMove struct {
	ObjectID int
	Name     string
	Plate    int
	From, To [2]float64
	Rotated  bool
	Turned   float64 `json:",omitempty"`
}

// turnedText names the objects that were turned to make everything fit, or is
// empty when none was.
func turnedText(moves []ObjectMove) string {
	by := map[float64][]string{}
	var angles []float64
	for _, m := range moves {
		if m.Turned == 0 {
			continue
		}
		if by[m.Turned] == nil {
			angles = append(angles, m.Turned)
		}
		by[m.Turned] = append(by[m.Turned], m.Name)
	}
	if len(angles) == 0 {
		return ""
	}
	sort.Float64s(angles)
	parts := make([]string, len(angles))
	for i, a := range angles {
		parts[i] = fmt.Sprintf("%s by %g degrees", compactNames(by[a], len(by[a])), a)
	}
	return "turned about Z (counterclockwise from above) so that everything fits: " + strings.Join(parts, "; ")
}

func (h *handle) autoPlaceScope(plate int, orient, arrange bool) ([]ObjectMove, error) {
	if plate != 0 && h.p.Plate(plate) == nil {
		return nil, notFoundf("call get_project to see the plates", "project %s has no plate %d", h.id, plate)
	}
	var moves []ObjectMove
	for _, pl := range h.p.Plates {
		if (plate != 0 && pl.Index != plate) || len(pl.Instances) == 0 {
			continue
		}
		before := h.plateInstances(pl.Index)
		turns, err := h.autoPlace(pl.Index, orient, arrange)
		if err != nil {
			return nil, err
		}
		for _, b := range before {
			ob, ok1 := bboxOf(b.m, b.transform)
			now := h.itemT(b.objectID, b.instanceID)
			nb, ok2 := bboxOf(b.m, now)
			if !ok1 || !ok2 {
				continue
			}
			oc, nc := center3(ob), center3(nb)
			mv := ObjectMove{ObjectID: b.objectID, Name: b.name, Plate: pl.Index, From: [2]float64{round6(oc[0]), round6(oc[1])}, To: [2]float64{round6(nc[0]), round6(nc[1])}}
			mv.Turned = turns[instanceKey{b.objectID, b.instanceID}]
			was := turned(linear(b.transform), mv.Turned)
			for i := 0; i < 9; i++ {
				if math.Abs(was[i]-now[i]) > 1e-9 {
					mv.Rotated = true
				}
			}
			if math.Abs(mv.From[0]-mv.To[0]) > 0.05 || math.Abs(mv.From[1]-mv.To[1]) > 0.05 || mv.Rotated || mv.Turned != 0 {
				moves = append(moves, mv)
			}
		}
	}
	return moves, nil
}
