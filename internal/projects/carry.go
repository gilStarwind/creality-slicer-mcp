package projects

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/catalog"
	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// fileObject is an object of a model file. Its Mesh is all of its model parts
// together, which is what add_model places.
type fileObject struct {
	mesh.Placed
	// parts are the parts of the object in the coordinates of Mesh, a normal one
	// first; empty for a file that holds a plain mesh.
	parts []filePart
	// from is what a slicer project says about the object; nil for other files.
	from *fileSettings
}

// modelFile is what a model file holds. The warnings are about the file.
type modelFile struct {
	objects  []fileObject
	left     []leftObject
	warnings []string
}

// leftObject is an object of a file that cannot be added; why names it.
type leftObject struct{ name, why string }

type filePart struct {
	name, subtype string
	mesh          *mesh.Mesh
	config        threemf.KVs
}

// fileSettings are the settings of an object in a slicer project.
type fileSettings struct {
	config         threemf.KVs
	ranges         []threemf.LayerRange
	roles          map[string]int // the role filaments of the whole project
	skipped        []string       // the parts that were left out, and why
	lost           []string       // what add_model cannot carry over
	profile        bool           // a variable layer height, which hides the ranges, is among lost
	colours, types []string       // of the filaments of the file
}

// partKinds are the part subtypes a file can have, with their older names.
var partKinds = map[string]string{
	threemf.SubtypeNormal: threemf.SubtypeNormal, "ModelPart": threemf.SubtypeNormal,
	threemf.SubtypeNegative: threemf.SubtypeNegative, "NegativeVolume": threemf.SubtypeNegative,
	threemf.SubtypeModifier: threemf.SubtypeModifier, "ParameterModifier": threemf.SubtypeModifier,
	threemf.SubtypeSupportEnforcer: threemf.SubtypeSupportEnforcer, "SupportEnforcer": threemf.SubtypeSupportEnforcer,
	threemf.SubtypeSupportBlocker: threemf.SubtypeSupportBlocker, "SupportBlocker": threemf.SubtypeSupportBlocker,
}

// fileParts reads the parts of an object of a slicer project, moved by the
// transform of the instance. The first one is normal, as AddObject needs it; the
// others keep their order. It returns none for an object without model parts.
// skipped names the parts that cannot be used. A mesh over the size limit is an
// error: the file is refused.
func fileParts(sp *threemf.Project, o *threemf.Object, item mesh.Matrix) (out []filePart, skipped []string, err error) {
	first := -1
	for _, p := range o.Parts {
		name := strconv.Quote(p.Name)
		if p.Name == "" {
			name = strconv.Itoa(p.ID)
		}
		kind, ok := partKinds[p.Subtype]
		if !ok {
			skipped = append(skipped, fmt.Sprintf("part %s was left out: its kind %q is not known", name, p.Subtype))
			continue
		}
		m, err := sp.LoadMesh(p)
		if errors.Is(err, mesh.ErrTooLarge) {
			return nil, nil, err
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("part %s was left out: it cannot be read (%v)", name, err))
			continue
		}
		if len(m.Triangles) == 0 {
			continue
		}
		if first < 0 && kind == threemf.SubtypeNormal {
			first = len(out)
		}
		out = append(out, filePart{p.Name, kind, m.Transformed(p.ComponentTransform).Transformed(item), partConfig(o, p)})
	}
	if first < 0 {
		return nil, skipped, nil
	}
	head := out[first]
	copy(out[1:first+1], out[:first])
	out[0] = head
	return out, skipped, nil
}

// unreadData says which data of the objects the reader of a slicer project could
// not read. Its other warnings are about what add_model leaves behind anyway.
func unreadData(sp *threemf.Project) []string {
	var out []string
	for _, w := range sp.Warnings {
		w = strings.TrimSuffix(w, " (kept as it is)")
		switch {
		case strings.HasPrefix(w, "Metadata/layer_config_ranges.xml:"):
			out = append(out, fmt.Sprintf("height ranges of the file could not be read and are missing (%s); set_height_ranges adds new ones", w))
		case strings.HasPrefix(w, "Metadata/model_settings.config:"):
			out = append(out, fmt.Sprintf("names, part kinds, filaments or settings of the objects could not be read and are missing (%s)", w))
		}
	}
	return out
}

func settingsOf(sp *threemf.Project, o *threemf.Object) *fileSettings {
	s := &fileSettings{config: o.Config, ranges: o.LayerRanges}
	if sp.Settings != nil {
		s.roles = map[string]int{}
		for _, k := range roleFilamentKeys {
			s.roles[k] = atoi0(sp.Settings.String(k))
		}
		s.colours, s.types = sp.Settings.List("filament_colour"), sp.Settings.List("filament_type")
	}
	if o.Painted().Any() {
		s.lost = append(s.lost, "painting")
	}
	if o.LayerHeightProfile != "" {
		s.profile = true
		s.lost = append(s.lost, "the variable layer height")
	}
	if o.BrimPoints != "" {
		s.lost = append(s.lost, "the brim ears")
	}
	if o.IsCut() {
		s.lost = append(s.lost, "the cut information")
	}
	for _, p := range o.Parts {
		if p.HasText() {
			s.lost = append(s.lost, "the text or emboss data (its shape stays)")
			break
		}
	}
	return s
}

// carried is what an object gets in this project besides its place.
type carried struct {
	slot   int // the filament of the object
	config threemf.KVs
	parts  []filePart
	ranges []threemf.LayerRange
}

// carry fits an object of a file to this project: which filaments and settings
// it keeps. l is the rotation and scale it gets, and want the filament asked for:
// with one, all of the object prints with it; with 0 every part keeps the
// filament number of the file. The notes say what is not as in the file, the
// clashes which of its filaments are others here.
func (h *handle) carry(it fileObject, l mesh.Matrix, want, nfil int) (c carried, notes, clashes []string) {
	c = carried{slot: max(want, 1), parts: it.parts}
	src := it.from
	if src == nil {
		return c, nil, nil
	}
	notes = append(notes, src.skipped...)
	used, dropped := map[int]bool{}, map[string]bool{} // used: the filaments of the file
	// prints is false for a part that prints nothing: its filaments are not used.
	keep := func(kvs threemf.KVs, scope catalog.Scope, prints bool) threemf.KVs {
		var out threemf.KVs
		for _, kv := range kvs {
			if kv.Key == "" { // a metadata element of another kind, like face_count
				continue
			}
			var errs keyErrors
			var v any = kv.Value
			if o, ok := h.s.cfg.Catalog.Get(kv.Key); ok && o.IsVector {
				var elems []any
				for _, e := range strings.Split(kv.Value, ",") {
					if o.Nullable && strings.TrimSpace(e) == "nil" {
						elems = append(elems, nil)
					} else {
						elems = append(elems, e)
					}
				}
				v = elems
			}
			if _, ok := h.validate(kv.Key, v, scope, false, &errs); !ok {
				dropped[kv.Key] = true
				continue
			}
			if isFilamentKey(kv.Key) {
				// 0 is no filament of its own, which for a feature overrides the project.
				if n := atoi0(kv.Value); n > 0 {
					if prints {
						used[n] = true
					}
					if want > 0 || n > nfil {
						continue
					}
				} else if kv.Key == "extruder" {
					continue
				}
			}
			out.Set(kv.Key, kv.Value)
		}
		return out
	}
	config := append(threemf.KVs(nil), src.config...)
	own := max(atoi0(config.Value("extruder")), 1)
	config.Delete("extruder") // it goes to the slot
	if want == 0 && own <= nfil {
		c.slot = own
	}
	parts := append([]filePart(nil), it.parts...)
	if len(parts) == 1 { // the slicer ignores the filament of an only part: the object gets it
		only := append(threemf.KVs(nil), parts[0].config...)
		if n := atoi0(only.Value("extruder")); n > 0 {
			if own = n; want == 0 && n <= nfil {
				c.slot = n
			}
		}
		only.Delete("extruder")
		parts[0].config = only
	}
	c.config = keep(config, catalog.ScopeObject, true)
	c.parts = parts
	for i, p := range parts {
		if p.subtype == threemf.SubtypeNormal && atoi0(p.config.Value("extruder")) == 0 {
			used[own] = true
		}
		p.config = keep(p.config, catalog.ScopePart, p.subtype == threemf.SubtypeNormal || p.subtype == threemf.SubtypeModifier)
		parts[i] = p
	}
	// The heights of a range are counted from the bottom of the object: they grow
	// with it, and mean nothing once it is tilted.
	if len(src.ranges) > 0 {
		if up := l[8]; !rangesValid(src.ranges) {
			notes = append(notes, "its height ranges overlap or are not valid in the file and were left out; set_height_ranges adds new ones")
		} else if !upright(l) {
			notes = append(notes, fmt.Sprintf("the object is tilted, so its %d height range(s) were left out; set_height_ranges adds new ones", len(src.ranges)))
		} else {
			for _, r := range src.ranges {
				r.Options = keep(r.Options, catalog.ScopeLayerRange, true)
				if len(r.Options) == 0 {
					continue
				}
				if math.Abs(up-1) > 1e-6 {
					r.MinZ, r.MaxZ = math.Round(r.MinZ*up*1e4)/1e4, math.Round(r.MaxZ*up*1e4)/1e4
				}
				c.ranges = append(c.ranges, r)
			}
			if math.Abs(up-1) > 1e-6 && len(c.ranges) > 0 {
				notes = append(notes, "its height ranges were scaled with it; their layer heights are as in the file")
			}
		}
	}
	var missing []int
	for _, n := range sortedNumbers(used) {
		if n > nfil {
			missing = append(missing, n)
		}
	}
	switch {
	case want > 0 && len(used) > 1:
		notes = append(notes, fmt.Sprintf("all of it prints with filament %d as asked, not with the filaments it has in the file; leave filament out to keep those", want))
	case want == 0 && len(missing) > 0:
		notes = append(notes, fmt.Sprintf("the file uses filament %s but this project has %d filament(s), so what used it prints with filament %d; add the filament with set_presets first to keep it", numbers(missing), nfil, c.slot))
	}
	if want == 0 && h.p.Settings != nil {
		colours, types := h.p.Settings.List("filament_colour"), h.p.Settings.List("filament_type")
		for _, n := range sortedNumbers(used) {
			was, now := filamentText(src.colours, src.types, n), filamentText(colours, types, n)
			if was != "" && now != "" && was != now {
				clashes = append(clashes, fmt.Sprintf("filament %d is %s in the file and %s in this project", n, was, now))
			}
		}
	}
	if len(dropped) > 0 {
		notes = append(notes, fmt.Sprintf("settings of the file that do not fit here were left out: %s", strings.Join(sortedKeys(dropped), ", ")))
	}
	if len(src.lost) > 0 {
		note := fmt.Sprintf("add_model does not carry over %s; open_project keeps everything", strings.Join(src.lost, ", "))
		if src.profile && len(c.ranges) > 0 {
			note += ". Without the variable layer height its height ranges now take effect"
		}
		notes = append(notes, note)
	}
	return c, notes, clashes
}

// rolesBehind names the role filaments the file sets for the whole project that
// are others here, when an object goes by them; "" when there are none. added is
// what each of the items gets here, ov are the settings asked for. A 1 is not
// reported: other slicers write it for the object's own filament.
func (h *handle) rolesBehind(items []fileObject, added []carried, ov map[string]string) string {
	var out []string
	for _, k := range roleFilamentKeys {
		here := 0
		if h.p.Settings != nil {
			here = atoi0(h.p.Settings.String(k))
		}
		if _, asked := ov[k]; asked {
			continue
		}
		for i, it := range items {
			if it.from == nil || it.from.roles[k] <= 1 || it.from.roles[k] == here {
				continue
			}
			n := it.from.roles[k]
			if _, own := it.from.config.Get(k); own || here == 0 && added[i].onlyUses(n, k) ||
				strings.HasPrefix(k, "support_") && !h.supported(added[i], ov) {
				continue
			}
			out = append(out, fmt.Sprintf("%s (%d in the file, %d here)", k, n, here))
			break
		}
	}
	if len(out) == 0 {
		return ""
	}
	return fmt.Sprintf("the file sets %s for its whole project, which stays behind; update_settings sets it here", strings.Join(out, ", "))
}

// onlyUses reports whether everything of the object that has no role filament
// key of its own prints with filament n anyway.
func (c carried) onlyUses(n int, key string) bool {
	uses := func(kvs threemf.KVs, slot int) bool {
		if _, own := kvs.Get(key); own {
			return true
		}
		if e := atoi0(kvs.Value("extruder")); e > 0 {
			slot = e
		}
		return slot == n
	}
	for _, p := range c.parts {
		// A modifier or a range without a filament prints with that of the part it is in.
		if p.subtype == threemf.SubtypeNormal && !uses(p.config, c.slot) || p.subtype == threemf.SubtypeModifier && !uses(p.config, n) {
			return false
		}
	}
	for _, r := range c.ranges {
		if !uses(r.Options, n) {
			return false
		}
	}
	return true
}

// supported reports whether the object gets supports or a raft here, with the
// settings asked for (ov) on top of its own.
func (h *handle) supported(c carried, ov map[string]string) bool {
	get := func(key string) string {
		if v := ov[key]; v != "" {
			return v
		}
		if v := c.config.Value(key); v != "" {
			return v
		}
		return h.objectSetting(nil, key)
	}
	return get("enable_support") == "1" || atoi0(get("enforce_support_layers")) > 0 || atoi0(get("raft_layers")) > 0
}

// rangesValid reports whether height ranges are valid and do not overlap.
func rangesValid(ranges []threemf.LayerRange) bool {
	sorted := append([]threemf.LayerRange(nil), ranges...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].MinZ < sorted[j].MinZ })
	for i, r := range sorted {
		if !(r.MinZ >= 0 && r.MaxZ > r.MinZ) || math.IsInf(r.MaxZ, 0) || i > 0 && r.MinZ < sorted[i-1].MaxZ {
			return false
		}
	}
	return true
}

// upright reports whether a rotation and scale leaves the object standing as it
// was: only turned about Z.
func upright(l mesh.Matrix) bool {
	const eps = 1e-5
	return math.Abs(l[2]) < eps && math.Abs(l[5]) < eps && math.Abs(l[6]) < eps && math.Abs(l[7]) < eps && l[8] > eps
}

// filamentText is a filament of a project as "PLA #FFFFFF", "" when unknown.
func filamentText(colours, types []string, n int) string {
	if n > len(colours) || n > len(types) {
		return ""
	}
	colour := strings.ToUpper(strings.TrimSpace(colours[n-1]))
	if len(colour) == 9 { // #RRGGBBAA
		colour = colour[:7]
	}
	return types[n-1] + " " + colour
}

func sortedNumbers(set map[int]bool) []int {
	var out []int
	for n := range set {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func numbers(ns []int) string {
	var out []string
	for _, n := range ns {
		out = append(out, strconv.Itoa(n))
	}
	return strings.Join(out, ", ")
}

// boxed reports whether the object takes the room of its whole box, with the
// settings asked for (ov) on top of its own.
func (h *handle) boxed(c carried, ov map[string]string) bool {
	for _, p := range c.parts {
		if p.subtype == threemf.SubtypeSupportEnforcer {
			return true
		}
	}
	own := map[string]string{}
	for _, kv := range c.config {
		own[kv.Key] = kv.Value
	}
	for k, v := range ov {
		own[k] = v
	}
	return h.needsBox(nil, own)
}

// addPlaced adds an object to the project: spec with what c holds. With two or
// more parts it gets each of them in its place.
func (h *handle) addPlaced(spec threemf.ObjectSpec, c carried) (*threemf.Object, error) {
	spec.Extruder, spec.Config = c.slot, c.config
	if len(c.parts) > 0 {
		spec.Mesh = c.parts[0].mesh
	}
	o, err := h.p.AddObject(spec)
	if err != nil {
		return nil, err
	}
	if len(c.parts) > 0 {
		for _, kv := range c.parts[0].config {
			if err := h.p.SetPartOverride(o.ID, o.Parts[0].ID, kv.Key, kv.Value); err != nil {
				return nil, err
			}
		}
	}
	if len(c.parts) > 1 {
		if c.parts[0].name != "" {
			o.Parts[0].Name = c.parts[0].name
		}
		// AddObject centres the first mesh: that point is the origin of the object.
		origin := centreOf(c.parts[0].mesh)
		for _, p := range c.parts[1:] {
			at := centreOf(p.mesh)
			tr := mesh.Translate(at[0]-origin[0], at[1]-origin[1], at[2]-origin[2])
			centred := p.mesh.Transformed(mesh.Translate(-at[0], -at[1], -at[2]))
			if _, err := h.p.AddPart(o.ID, threemf.PartSpec{Subtype: p.subtype, Name: p.name, Mesh: centred, Transform: &tr, Config: p.config}); err != nil {
				return nil, err
			}
		}
	}
	return o, nil
}

// addRanges gives an object its height ranges, once it has its settings: a range
// without a layer height, which the slicer crashes on, gets that of the object.
func (h *handle) addRanges(o *threemf.Object, ranges []threemf.LayerRange) error {
	if len(ranges) == 0 {
		return nil
	}
	out := make([]threemf.LayerRange, len(ranges))
	for i, r := range ranges {
		r.Options = append(threemf.KVs(nil), r.Options...)
		if r.Options.Value("layer_height") == "" {
			r.Options.Set("layer_height", h.baseLayerHeight(o))
		}
		out[i] = r
	}
	return h.p.SetLayerRanges(o.ID, out)
}

func centreOf(m *mesh.Mesh) [3]float64 {
	b, _ := m.BBox()
	c := b.Center()
	return [3]float64{float64(c[0]), float64(c[1]), float64(c[2])}
}
