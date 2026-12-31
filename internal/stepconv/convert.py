"""Turn a STEP file into one binary STL per solid with Open CASCADE (OCP).

Usage: python -I convert.py <step> <out dir> <linear mm> <angular rad>
                            <max solids> <max triangles> <max seconds>

Writes <out dir>/manifest.json, and <out dir>/<n>.stl for every solid. A file
that cannot be converted is an "error" in the manifest. The STEP file is only read.
"""
import json
import os
import re
import signal
import sys

SRC, OUT = sys.argv[1], sys.argv[2]
LINEAR, ANGULAR = float(sys.argv[3]), float(sys.argv[4])
MAX_SOLIDS, MAX_TRIANGLES, MAX_SECONDS = (int(v) for v in sys.argv[5:8])

# The caller ends this process when it takes too long. The alarm is for a caller
# that died: its default action also ends the process inside native code.
if hasattr(signal, "alarm"):
    signal.alarm(MAX_SECONDS)


def finish(manifest):
    with open(os.path.join(OUT, "manifest.json"), "w", encoding="utf-8") as f:
        json.dump(manifest, f)
    sys.stdout.flush()
    os._exit(0)  # skips the slow teardown of the native library


def fail(code, message):
    finish({"error": code, "message": message})


try:
    from OCP.Bnd import Bnd_Box
    from OCP.BRep import BRep_Tool
    from OCP.BRepBndLib import BRepBndLib
    from OCP.BRepGProp import BRepGProp
    from OCP.BRepMesh import BRepMesh_IncrementalMesh
    from OCP.GProp import GProp_GProps
    from OCP.IFSelect import IFSelect_ReturnStatus
    from OCP.Quantity import Quantity_Color
    from OCP.STEPCAFControl import STEPCAFControl_Reader
    from OCP.StepData import StepData_UndefinedEntity
    from OCP.StepGeom import StepGeom_CartesianTransformationOperator
    from OCP.StepRepr import StepRepr_MappedItem, StepRepr_Representation, StepRepr_RepresentationRelationship
    from OCP.StepShape import StepShape_ManifoldSolidBrep, StepShape_ShapeDefinitionRepresentation, StepShape_SolidModel
    from OCP.StlAPI import StlAPI_Writer
    from OCP.TCollection import TCollection_ExtendedString
    from OCP.TDataStd import TDataStd_Name
    from OCP.TDF import TDF_Label, TDF_LabelSequence
    from OCP.TDocStd import TDocStd_Document
    from OCP.TopAbs import TopAbs_ShapeEnum
    from OCP.TopExp import TopExp_Explorer
    from OCP.TopLoc import TopLoc_Location
    from OCP.TopoDS import TopoDS
    from OCP.XCAFDoc import XCAFDoc_ColorType, XCAFDoc_DocumentTool, XCAFDoc_ShapeTool
except ImportError as e:
    fail("no_opencascade", str(e))


# Tells the caller that this Python has Open CASCADE: what fails from here on is
# the file, not the Python.
open(os.path.join(OUT, "loaded"), "w").close()

# Names a program gives to what the user did not name: the number of an assembly
# entry (NAUO7), an address in the document of Open CASCADE (=>[0:1:1:2]).
MADE_UP = re.compile(r"NAUO\s*\d+|=>\[[\d:]*\]", re.IGNORECASE)


def name_of(label, occurrence=False):
    attr = TDataStd_Name()
    if label.IsNull() or not label.FindAttribute(TDataStd_Name.GetID_s(), attr):
        return ""
    name = attr.Get().ToExtString().strip()
    # An occurrence without a name gets a number; for a product it is a part number.
    if MADE_UP.fullmatch(name) or (occurrence and re.fullmatch(r"\d+", name)):
        return ""
    # Names Open CASCADE makes up for shapes the file does not name.
    if name in ("SOLID", "COMPOUND", "COMPSOLID", "SHELL", "ASSEMBLY") or name.startswith("Open CASCADE STEP translator"):
        return ""
    return name


def colour_of(tool, what):
    for kind in (XCAFDoc_ColorType.XCAFDoc_ColorSurf, XCAFDoc_ColorType.XCAFDoc_ColorGen):
        c = Quantity_Color()
        try:
            found = tool.GetColor(what, kind, c)
        except TypeError:  # labels are a static overload in some versions
            found = tool.GetColor_s(what, kind, c)
        if found:
            text = Quantity_Color.ColorToHex_s(c)  # a TCollection_AsciiString, "#RRGGBB"
            return text if isinstance(text, str) else text.ToCString()
    return ""


def explore(shape, kind, avoid=None):
    e = TopExp_Explorer(shape, kind) if avoid is None else TopExp_Explorer(shape, kind, avoid)
    while e.More():
        yield e.Current()
        e.Next()


def unresolved(model):
    """How many references in the file lead to an entity it does not have."""
    check = model.GlobalCheck(True)
    return sum("unresolved ref" in str(check.CFail(i, True)).lower() for i in range(1, check.NbFails() + 1))


# The entities, with their parameters (from 1), that hold only colours, styles or
# product categories: the geometry is complete without what they refer to. Not
# the item a style is for: when that is missing, geometry is missing.
DECORATION = {
    "STYLED_ITEM": (2,), "OVER_RIDING_STYLED_ITEM": (2,), "PRESENTATION_STYLE_ASSIGNMENT": (1,),
    "PRESENTATION_STYLE_BY_CONTEXT": (1,), "SURFACE_STYLE_USAGE": (2,), "SURFACE_SIDE_STYLE": (2,),
    "SURFACE_STYLE_FILL_AREA": (1,), "SURFACE_STYLE_RENDERING": (2,), "SURFACE_STYLE_RENDERING_WITH_PROPERTIES": (2, 3),
    "FILL_AREA_STYLE": (2,), "FILL_AREA_STYLE_COLOUR": (2,), "CURVE_STYLE": (2, 3, 4), "POINT_STYLE": (2, 3, 4),
    "MECHANICAL_DESIGN_GEOMETRIC_PRESENTATION_REPRESENTATION": (2,),
    "PRODUCT_RELATED_PRODUCT_CATEGORY": (3,), "PRODUCT_CATEGORY_RELATIONSHIP": (3, 4),
}


def only_decoration(path, dangling):
    """Whether all the unresolved references are in DECORATION. Read from the text:
    Open CASCADE does not say which entity holds a reference inside a list."""
    with open(path, "rb") as f:
        text = f.read().decode("latin-1")
    text = re.sub(r"'(?:[^']|'')*'|/\*.*?\*/", lambda m: "''" if m[0][0] == "'" else " ", text, flags=re.DOTALL)
    entities = [m for m in (re.fullmatch(r"\s*#(\d+)\s*=(.*)", s, re.DOTALL) for s in text.split(";")) if m]
    known, dead = {int(m[1]) for m in entities}, 0
    for m in entities:
        if all(int(r) in known for r in re.findall(r"#(\d+)", m[2])):
            continue
        simple = re.fullmatch(r"\s*(\w+)\s*\((.*)\)\s*", m[2], re.DOTALL)
        allowed = DECORATION.get(simple[1].upper(), ()) if simple else ()
        depth, param = 0, 1
        for token in re.findall(r"[(),]|#\d+", simple[2] if allowed else ""):
            if token[0] == "#":
                if int(token[1:]) not in known:
                    dead += 1
                    if param not in allowed:
                        return False
            elif token == ",":
                param += depth == 0
            else:
                depth += 1 if token == "(" else -1
        if not allowed:
            return False
    return dead >= dangling


def distorts(op):
    """Whether a transformation operator scales, mirrors or is not readable. Axes may be missing, of
    any length and not quite at right angles; the standard makes them so from z on."""
    if op is None or isinstance(op, StepData_UndefinedEntity):  # a placement it could not read
        return True
    if not isinstance(op, StepGeom_CartesianTransformationOperator):
        return False
    if op.LocalOrigin() is None:  # Open CASCADE could not read it and would not apply it
        return True
    if op.HasScale() and abs(op.Scale() - 1) > 1e-6:
        return True

    def axis(has, get, default):
        d = get() if has() else None
        if d is None:
            return default
        v = [d.DirectionRatiosValue(i) for i in range(1, d.NbDirectionRatios() + 1)]
        v += [0.0] * (3 - len(v))
        size = sum(c * c for c in v) ** 0.5
        return [c / size for c in v] if size else default

    x = axis(op.HasAxis1, op.Axis1, [1.0, 0.0, 0.0])
    y = axis(op.HasAxis2, op.Axis2, [0.0, 1.0, 0.0])
    z = axis(op.HasAxis3, op.Axis3, [0.0, 0.0, 1.0]) if hasattr(op, "HasAxis3") else [0.0, 0.0, 1.0]
    # The triple product is negative for left-handed axes, 0 when they say nothing.
    return ((x[1] * y[2] - x[2] * y[1]) * z[0] + (x[2] * y[0] - x[0] * y[2]) * z[1] + (x[0] * y[1] - x[1] * y[0]) * z[2]) < -1e-6


def survey(model):
    """What the file describes: its solid bodies, those of them that belong to a
    product, and the placements used there that Open CASCADE gets wrong."""
    # Found by identity: Open CASCADE's own graph cannot be asked from Python. The
    # list keeps the objects alive, so an entity is the same object every time.
    entities = [model.Value(i) for i in range(1, model.NbEntities() + 1)]
    total = sum(isinstance(e, StepShape_ManifoldSolidBrep) for e in entities)
    links, todo = {}, []
    for e in entities:
        if isinstance(e, StepShape_ShapeDefinitionRepresentation):
            todo.append(e.UsedRepresentation())
        elif isinstance(e, StepRepr_RepresentationRelationship):
            a, b = e.Rep1(), e.Rep2()
            bad = False
            if hasattr(e, "TransformationOperator"):  # other relationships place nothing
                op = e.TransformationOperator()
                bad = distorts(op and op.Value())
            links.setdefault(id(a), []).append((b, bad))
            links.setdefault(id(b), []).append((a, False))  # counted once
    if not todo:  # no product at all: everything counts
        todo = [e for e in entities if isinstance(e, StepRepr_Representation)]
    seen, reached, distorted, sure = set(), set(), 0, True
    while todo:
        rep = todo.pop()
        if rep is None or id(rep) in seen:
            continue
        seen.add(id(rep))
        for other, bad in links.get(id(rep), ()):
            distorted += bad
            todo.append(other)
        if rep.Items() is None:
            sure = False
            continue
        for i in range(1, rep.NbItems() + 1):
            item = rep.ItemsValue(i)
            if isinstance(item, StepShape_ManifoldSolidBrep):
                reached.add(id(item))
            elif isinstance(item, StepRepr_MappedItem):
                distorted += distorts(item.MappingTarget())
                source = item.MappingSource()
                todo.append(source and source.MappedRepresentation())
            elif item is None or isinstance(item, StepShape_SolidModel):
                sure = False  # it may be built from bodies
    return total, len(reached) if reached and sure else total, distorted


def main():
    doc = TDocStd_Document(TCollection_ExtendedString("step"))
    reader = STEPCAFControl_Reader()
    reader.SetNameMode(True)
    reader.SetColorMode(True)
    if reader.ReadFile(SRC) != IFSelect_ReturnStatus.IFSelect_RetDone:
        fail("unreadable", "Open CASCADE cannot read it: the file is damaged, cut off or not STEP")
    # Open CASCADE reads a damaged file without an error and leaves out what it
    # cannot build, so the file is checked here.
    checked, dangling, described, expected, distorted = True, 0, 0, 0, 0
    try:
        model = reader.Reader().StepModel()
        dangling = unresolved(model)
        if dangling and not only_decoration(SRC, dangling):
            fail("incomplete", "%d reference(s) in it lead to data that is missing" % dangling)
        described, expected, distorted = survey(model)
    except (AttributeError, TypeError):  # a version of OCP that names this differently
        checked = False
    if distorted:
        fail("distorted", "it places %d part(s) scaled, mirrored or with a transformation that cannot be read, and Open CASCADE would leave that out" % distorted)
    if not reader.Transfer(doc):
        fail("unreadable", "Open CASCADE found no geometry it can convert")

    shapes = XCAFDoc_DocumentTool.ShapeTool_s(doc.Main())
    colours = XCAFDoc_DocumentTool.ColorTool_s(doc.Main())
    solids, loose = [], 0  # solids: (name, colour, shape)

    def walk(label, loc, name, colour):
        nonlocal loose
        target = label
        if XCAFDoc_ShapeTool.IsReference_s(label):
            target = TDF_Label()
            XCAFDoc_ShapeTool.GetReferredShape_s(label, target)
            loc = loc.Multiplied(XCAFDoc_ShapeTool.GetLocation_s(label))
        name = name_of(label, target is not label) or name_of(target) or name
        colour = colour_of(colours, label) or colour_of(colours, target) or colour
        if XCAFDoc_ShapeTool.IsAssembly_s(target):
            parts = TDF_LabelSequence()
            XCAFDoc_ShapeTool.GetComponents_s(target, parts)
            for i in range(1, parts.Length() + 1):
                walk(parts.Value(i), loc, name, colour)
            return
        shape = XCAFDoc_ShapeTool.GetShape_s(target)
        for solid in explore(shape, TopAbs_ShapeEnum.TopAbs_SOLID):
            solids.append((name, colour_of(colours, solid) or colour, solid.Moved(loc)))
            if len(solids) > MAX_SOLIDS:
                fail("too_many_solids", "it has more than %d solids" % MAX_SOLIDS)
        loose += sum(1 for _ in explore(shape, TopAbs_ShapeEnum.TopAbs_FACE, TopAbs_ShapeEnum.TopAbs_SOLID))

    roots = TDF_LabelSequence()
    shapes.GetFreeShapes(roots)
    for i in range(1, roots.Length() + 1):
        walk(roots.Value(i), TopLoc_Location(), "", "")
    # A part that is used several times is one body: its solids share a TShape.
    made = len({solid.TShape() for _, _, solid in solids})
    if made > expected:  # bodies without a product came along: they count too
        expected = described
    lost = expected - made
    if lost > 0:
        fail("incomplete", "%d of its %d solid bodies are missing or cannot be built" % (lost, expected))
    if not solids:
        fail("no_solids", "it holds no solid bodies (%d loose surface(s))" % loose)

    # LINEAR holds up to 1000 mm across; above that (a file in the wrong unit, a
    # building) the deviation grows with the size, or the mesh would never end.
    box = Bnd_Box()
    for _, _, solid in solids:
        BRepBndLib.Add_s(solid, box, False)
    x0, y0, z0, x1, y1, z1 = box.Get()
    linear = LINEAR * max(1.0, max(x1 - x0, y1 - y0, z1 - z0) / 1000.0)

    out, total = [], 0
    for n, (name, colour, solid) in enumerate(solids):
        BRepMesh_IncrementalMesh(solid, linear, False, ANGULAR, True)
        for face in explore(solid, TopAbs_ShapeEnum.TopAbs_FACE):
            t = BRep_Tool.Triangulation_s(TopoDS.Face_s(face), TopLoc_Location())
            total += t.NbTriangles() if t is not None else 0
        if total > MAX_TRIANGLES:
            fail("too_many_triangles", "its mesh has more than %d triangles" % MAX_TRIANGLES)
        props = GProp_GProps()
        # With a tolerance: the default integration was 6% off on a thin disc.
        BRepGProp.VolumeProperties_s(solid, props, 1e-3)
        writer = StlAPI_Writer()
        writer.ASCIIMode = False
        if not writer.Write(solid, os.path.join(OUT, "%d.stl" % n)):
            fail("not_meshed", "solid %d (%s) could not be turned into a mesh" % (n + 1, name or "no name"))
        out.append({"name": name, "colour": colour, "volume": abs(props.Mass())})
    finish({"solids": out, "loose_faces": loose, "tolerance": linear, "unchecked": not checked,
            "unused_bodies": described - expected, "dead_styles": dangling})


try:
    main()
except Exception as e:  # pybind11 turns the exceptions of Open CASCADE into these
    fail("failed", "%s: %s" % (type(e).__name__, e))
