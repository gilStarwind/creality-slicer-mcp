#!/usr/bin/env python3
"""Acceptance harness for creality-slicer-mcp (NOT part of `go test`).

Drives the installed product binary over MCP stdio (newline-delimited
JSON-RPC), builds throwaway 'acc-' projects, slices real G-code with the
installed Creality Print and checks the result. See README.md next to this
file. Python 3 standard library only.

Safety rules (also in the README):
  * every project this script creates is named 'acc-...' and is ALWAYS deleted
    in a finally block (also on Ctrl-C / SIGTERM); projects that existed before
    the run are never touched;
  * it never touches, signals or kills any Creality Print process: the only
    process it ever stops is the product binary it spawned itself;
  * it never contacts a printer; models are ASCII STL boxes written to a
    temporary directory.

Result words: PASS (hard checks held), FAIL (a hard check broke), OBSERVE
(exploratory, nothing asserted beyond "the call worked"; read the notes) and
SKIP (an OPTIONAL precondition is missing, the reason is given) and ERROR (a hard
prerequisite such as the K2 Plus printer preset was not found: a harness error,
the run exits 2). Exit 0 needs at least one PASS and no FAIL or ERROR.
"""

import argparse
import json
import os
import queue
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time

# The user's real CFS: T1A Creality Hyper ABS, T1B undefined, T1C and T1D Generic PLA.
# The catalog ids below ASSUME Creality Hyper ABS (03001) and Generic PLA (00001); other filaments carry other ids.
ABS_CATALOG = "03001"   # exact K2 Plus preset 'Hyper ABS @Creality K2 Plus 0.4 nozzle'
PLA_CATALOG = "00001"   # Generic PLA
BLACK = "#000000"
PINK = "#ff37af"
PRINTER_FAMILY = "Creality K2 Plus"   # --printer-family overrides; the preset is '<family> <nozzle> nozzle'
PRINTER_FMT = "{family} {nozzle} nozzle"
NOZZLES = ["0.4", "0.6", "0.8"]
ABS_COLOUR = "#FF8800"
PLA_COLOUR = "#1E90FF"
PREFIX = "acc-"
CALL_TIMEOUT = 180.0  # seconds for any non-slice call

# Tools and arguments this script uses. Missing ones fail fast at startup.
NEEDED = {
    "get_slicer_status": [],
    "list_projects": [],
    "list_presets": ["type", "printer", "filament_type", "source", "page"],
    "describe_setting": ["key"],
    "search_settings": ["query"],
    "create_project": ["name", "printer", "process", "filaments", "spools", "bed_type"],
    "create_calibration": ["test", "filament", "start", "end", "step", "results", "name", "printer"],
    "add_model": ["project", "path", "filament", "name", "position", "copies", "scale"],
    "update_settings": ["project", "scope", "values"],
    "set_presets": ["project", "printer", "process", "filaments"],
    "set_layer_actions": ["project", "plate", "actions"],
    "manage_plates": ["project", "action", "plate", "values"],
    "slice_project": ["project", "arrange", "overrides", "wait", "background", "timeout"],
    "get_slice_status": ["job_id", "wait", "cancel"],
    "get_project": ["project"],
    "delete_project": ["project", "confirm"],
}
# Tools whose absence skips only the scenarios that need them.
OPTIONAL_TOOLS = {"create_calibration", "set_layer_actions", "get_slice_status", "search_settings", "manage_plates"}


# --------------------------------------------------------------------------
# Minimal YAML subset parser (the reply front matter is plain go-yaml output)
# --------------------------------------------------------------------------

_KEY_RE = re.compile(r"^((?:\"[^\"]*\")|(?:'[^']*')|(?:[^\s\"'\[{#-][^:]*?|-[^\s:][^:]*?))\s*:(?:\s+(.*))?$")


def _scalar(s):
    s = s.strip()
    if s == "" or s in ("~", "null"):
        return None
    if s[0] == '"' and s[-1] == '"' and len(s) >= 2:
        try:
            return json.loads(s)
        except ValueError:
            return s[1:-1]
    if s[0] == "'" and s[-1] == "'" and len(s) >= 2:
        return s[1:-1].replace("''", "'")
    if s[0] == "[" and s[-1] == "]":
        try:
            return json.loads(s)
        except ValueError:
            inner = s[1:-1].strip()
            return [_scalar(p) for p in inner.split(",")] if inner else []
    if s in ("true", "false"):
        return s == "true"
    if re.fullmatch(r"-?\d+", s):
        return int(s)
    if re.fullmatch(r"-?\d+\.\d*(e[-+]?\d+)?|-?\.\d+", s, re.I):
        return float(s)
    return s


def parse_yaml(text):
    raw = []
    for ln in text.split("\n"):
        if not ln.strip() or ln.lstrip().startswith("#"):
            continue
        raw.append([len(ln) - len(ln.lstrip(" ")), ln.strip()])
    pos = [0]

    def is_item(c):
        return c == "-" or c.startswith("- ")

    def node(indent):
        if pos[0] >= len(raw):
            return None
        return lst(indent) if is_item(raw[pos[0]][1]) else mp(indent)

    def lst(indent):
        out = []
        while pos[0] < len(raw) and raw[pos[0]][0] == indent and is_item(raw[pos[0]][1]):
            rest = raw[pos[0]][1][1:].strip()
            if not rest:
                pos[0] += 1
                if pos[0] < len(raw) and raw[pos[0]][0] > indent:
                    out.append(node(raw[pos[0]][0]))
                else:
                    out.append(None)
            elif _KEY_RE.match(rest) and not rest.startswith(("[", "{")):
                raw[pos[0]] = [indent + 2, rest]
                out.append(mp(indent + 2))
            else:
                pos[0] += 1
                out.append(_scalar(rest))
        return out

    def mp(indent):
        out = {}
        while pos[0] < len(raw) and raw[pos[0]][0] == indent and not is_item(raw[pos[0]][1]):
            m = _KEY_RE.match(raw[pos[0]][1])
            if not m:
                pos[0] += 1
                continue
            key = _scalar(m.group(1))
            key = str(key) if key is not None else ""
            rest = (m.group(2) or "").strip()
            pos[0] += 1
            if rest in ("|", ">", "|-", ">-", "|+", ">+"):
                parts = []
                while pos[0] < len(raw) and raw[pos[0]][0] > indent:
                    parts.append(raw[pos[0]][1])
                    pos[0] += 1
                out[key] = "\n".join(parts)
            elif rest == "":
                if pos[0] < len(raw) and raw[pos[0]][0] > indent:
                    out[key] = node(raw[pos[0]][0])
                elif pos[0] < len(raw) and raw[pos[0]][0] == indent and is_item(raw[pos[0]][1]):
                    out[key] = lst(indent)
                else:
                    out[key] = None
            else:
                out[key] = _scalar(rest)
        return out

    try:
        return node(raw[0][0]) if raw else {}
    except Exception:  # tolerant: a parse problem must never kill a run
        return {}


def split_front(text):
    m = re.match(r"^---[ \t]*\n(.*?)\n---[ \t]*(?:\n(.*))?$", text, re.S)
    if not m:
        return {}, text
    front = parse_yaml(m.group(1))
    return (front if isinstance(front, dict) else {}), (m.group(2) or "")


class Reply:
    def __init__(self, is_error, text):
        self.is_error = bool(is_error)
        self.text = text or ""
        self.front, self.body = split_front(self.text)

    @property
    def ok(self):
        return not self.is_error

    @property
    def code(self):
        e = self.front.get("error")
        if isinstance(e, dict):
            return str(e.get("code") or "")
        m = re.search(r"^\s*code:\s*(\S+)", self.text, re.M)
        return m.group(1).strip("\"'") if m else ""

    @property
    def message(self):
        e = self.front.get("error")
        if isinstance(e, dict):
            return str(e.get("message") or "") + " " + str(e.get("hint") or "")
        return self.body

    def field(self, name):
        """A structured value of the reply: error.<name>, error.fields.<name>, <name> or fields.<name> (None if absent)."""
        e = self.front.get("error")
        spots = []
        if isinstance(e, dict):
            spots.append(e)
            if isinstance(e.get("fields"), dict):
                spots.append(e["fields"])
        spots.append(self.front)
        if isinstance(self.front.get("fields"), dict):
            spots.append(self.front["fields"])
        for sp in spots:
            if name in sp and sp[name] is not None:
                return sp[name]
        return None

    def short(self, n=240):
        s = re.sub(r"\s+", " ", self.message if self.is_error else self.body).strip()
        return s[:n]


# --------------------------------------------------------------------------
# MCP client
# --------------------------------------------------------------------------


class ScenarioFail(Exception):
    pass


class Skip(Exception):
    pass


class HarnessError(Exception):
    """A hard prerequisite (printer, process or system filament preset) was not found: not a quiet skip."""


class ScenarioTimeout(Exception):
    pass


class ServerDied(Exception):
    pass


class Client:
    def __init__(self, exe):
        # start_new_session: a terminal Ctrl-C reaches only this script, so the
        # server stays alive long enough for the cleanup deletes.
        # POSIX: start_new_session; Windows: CREATE_NEW_PROCESS_GROUP (start_new_session is POSIX only).
        extra = {}
        if os.name == "nt":
            extra["creationflags"] = subprocess.CREATE_NEW_PROCESS_GROUP
        else:
            extra["start_new_session"] = True
        self.p = subprocess.Popen([exe, "mcp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL, text=True, encoding="utf-8", errors="replace",
                                  bufsize=1, **extra)
        self.q = queue.Queue()
        self.n = 0
        try:
            threading.Thread(target=self._read, daemon=True).start()
            self.req("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                    "clientInfo": {"name": "acceptance", "version": "1"}}, 60)
            self._send({"jsonrpc": "2.0", "method": "notifications/initialized"})
        except BaseException:
            # initialize timed out, the server died or we were interrupted: do not leak the child we just spawned.
            # Only our own child (self.p) is ever stopped, never any other process.
            self._kill_own_child()
            raise

    def _kill_own_child(self):
        p = self.p
        try:
            p.stdin.close()
        except Exception:
            pass
        try:
            if p.poll() is None:
                p.terminate()
            p.wait(timeout=10)
        except Exception:
            try:
                p.kill()
                p.wait(timeout=10)
            except Exception:
                pass

    def alive(self):
        return self.p.poll() is None

    def _read(self):
        for line in self.p.stdout:
            try:
                self.q.put(json.loads(line))
            except ValueError:
                pass
        self.q.put(None)

    def _send(self, obj):
        try:
            self.p.stdin.write(json.dumps(obj) + "\n")
            self.p.stdin.flush()
        except (BrokenPipeError, ValueError, OSError):
            raise ServerDied("the MCP server process is gone")

    def req(self, method, params, timeout):
        self.n += 1
        mid = self.n
        self._send({"jsonrpc": "2.0", "id": mid, "method": method, "params": params})
        end = time.time() + timeout
        while True:
            left = end - time.time()
            if left <= 0:
                raise ScenarioTimeout("no reply to %s within %.0fs" % (method, timeout))
            try:
                r = self.q.get(timeout=left)
            except queue.Empty:
                raise ScenarioTimeout("no reply to %s within %.0fs" % (method, timeout))
            if r is None:
                raise ServerDied("the MCP server closed its output")
            if r.get("id") == mid:  # late replies of older timed-out calls are skipped
                return r

    def call(self, name, args, timeout=CALL_TIMEOUT):
        r = self.req("tools/call", {"name": name, "arguments": args}, timeout)
        if "error" in r and "result" not in r:
            msg = json.dumps(r["error"])
            return Reply(True, "---\nerror:\n  code: rpc_error\n  message: %s\n---\n%s" % (json.dumps(msg), msg))
        res = r.get("result", {})
        txt = "\n".join(c.get("text", "") for c in res.get("content", []) if c.get("type") == "text")
        return Reply(res.get("isError"), txt)

    def close(self):
        try:
            self.p.stdin.close()
        except Exception:
            pass
        try:
            self.p.wait(timeout=10)
        except Exception:
            # Our own child only: never any other process.
            try:
                self.p.terminate()
                self.p.wait(timeout=10)
            except Exception:
                pass


# --------------------------------------------------------------------------
# Models: ASCII STL boxes
# --------------------------------------------------------------------------


def write_box_stl(path, x, y, z):
    v = [(0, 0, 0), (x, 0, 0), (x, y, 0), (0, y, 0), (0, 0, z), (x, 0, z), (x, y, z), (0, y, z)]
    faces = [(0, 2, 1), (0, 3, 2), (4, 5, 6), (4, 6, 7), (0, 1, 5), (0, 5, 4),
             (1, 2, 6), (1, 6, 5), (2, 3, 7), (2, 7, 6), (3, 0, 4), (3, 4, 7)]
    normals = [(0, 0, -1), (0, 0, -1), (0, 0, 1), (0, 0, 1), (0, -1, 0), (0, -1, 0),
               (1, 0, 0), (1, 0, 0), (0, 1, 0), (0, 1, 0), (-1, 0, 0), (-1, 0, 0)]
    lines = ["solid box"]
    for f, nrm in zip(faces, normals):
        lines.append("  facet normal %d %d %d" % nrm)
        lines.append("    outer loop")
        for i in f:
            lines.append("      vertex %g %g %g" % v[i])
        lines.append("    endloop")
        lines.append("  endfacet")
    lines.append("endsolid box")
    with open(path, "w", encoding="utf-8") as fh:
        fh.write("\n".join(lines) + "\n")
    return path


# --------------------------------------------------------------------------
# G-code parser (tolerant: asserts only keys that exist)
# --------------------------------------------------------------------------

_NUM = re.compile(r"-?\d+(?:\.\d+)?")


def nums(v):
    return [float(x) for x in _NUM.findall(str(v))] if v is not None else []


def first_num(v, default=None):
    n = nums(v)
    return n[0] if n else default


class Gcode:
    def __init__(self, path):
        self.path = path
        self.header = {}
        self.tools = []          # tool selections in order (ints)
        self.nozzle = []         # (tool, S, cmd)
        self.bed = []            # (S, cmd)
        self.bed_after = []      # (S, cmd) seen after the first layer-change marker
        self.bed_note = ""
        self.seen_layer = False
        self.layer_kinds = {}    # layer marker kind -> count (the G-code layer count is the largest, see layer_count)
        self.chamber = []        # (S, cmd)
        self.fan_on = 0
        self.fan_off = 0
        self.centers = []        # EXCLUDE_OBJECT_DEFINE CENTER values
        self.start_print = []    # START_PRINT macro calls: dicts of upper-case field -> number (or text)
        self.tool_set_temps = {}  # tool -> positive M104 S values in order, from its FIRST select to the next layer marker
        self.layer_markers = 0   # layer markers seen so far (all kinds)
        sel_layer = {}           # tool -> layer_markers when it was first selected
        pend = []                # (tool, S) of M104 without a T parameter, not yet confirmed by a layer marker / end of file
        cur = None
        with open(path, "r", encoding="utf-8", errors="replace") as fh:
            for line in fh:
                s = line.strip()
                if not s:
                    continue
                if s.startswith(";"):
                    lm = re.match(r";\s*(LAYER_CHANGE|CHANGE_LAYER|LAYER:|layer num/total_layer_count)", s, re.I)
                    if lm:
                        self.seen_layer = True
                        self.layer_markers += 1
                        kind = lm.group(1).upper()
                        self.layer_kinds[kind] = self.layer_kinds.get(kind, 0) + 1
                        for pt, pv in pend:
                            self.tool_set_temps.setdefault(pt, []).append(pv)
                        pend = []
                    m = re.match(r";\s*([^=]+?)\s+=\s+(.*)$", s)
                    if m:
                        self.header.setdefault(m.group(1).strip(), m.group(2).strip())
                    continue
                code = s.split(";", 1)[0].strip()
                if not code:
                    continue
                m = re.match(r"^T(\d+)\b", code)
                if m:
                    cur = int(m.group(1))
                    self.tools.append(cur)
                    sel_layer.setdefault(cur, self.layer_markers)
                    pend = []   # M104 values just before a select are the preheat of the tool being selected
                    continue
                word = code.split()[0].upper()
                if word == "M8200" and re.search(r"\bL\b", code):
                    pend = []   # K2 filament-load toolchange marker: what came before is a preheat of the next tool
                elif word in ("M104", "M109"):
                    sm = re.search(r"\bS(-?[\d.]+)", code)
                    tm = re.search(r"\bT(\d+)", code)
                    if sm:
                        mt = int(tm.group(1)) if tm else cur
                        self.nozzle.append((mt, float(sm.group(1)), word))
                        if (word == "M104" and mt is not None and float(sm.group(1)) > 0 and mt in sel_layer
                                and sel_layer[mt] == self.layer_markers):
                            if tm:
                                self.tool_set_temps.setdefault(mt, []).append(float(sm.group(1)))
                            else:
                                # no T parameter: belongs to the selected tool only if no select / toolchange marker
                                # follows before the next layer marker (else it was the next tool's preheat)
                                pend.append((mt, float(sm.group(1))))
                elif word in ("M140", "M190"):
                    sm = re.search(r"\bS(-?[\d.]+)", code)
                    if sm:
                        self.bed.append((float(sm.group(1)), word))
                        if self.seen_layer:
                            self.bed_after.append((float(sm.group(1)), word))
                elif word in ("M141", "M191"):
                    sm = re.search(r"\bS(-?[\d.]+)", code)
                    if sm:
                        self.chamber.append((float(sm.group(1)), word))
                elif word == "M106":
                    sm = re.search(r"\bS(-?[\d.]+)", code)
                    if sm and float(sm.group(1)) == 0:
                        self.fan_off += 1
                    else:
                        self.fan_on += 1
                elif word == "M107":
                    self.fan_off += 1
                elif word == "START_PRINT":
                    # K2 / K2 Plus: temperatures are macro fields (EXTRUDER_TEMP, BED_TEMP, ...), not M104/M140;
                    # the M140 S0 / M104 S0 lines before it are a reset.
                    fields = {}
                    for k, v in re.findall(r"\b([A-Za-z_][A-Za-z0-9_]*)=(\S+)", code):
                        try:
                            fields[k.upper()] = float(v)
                        except ValueError:
                            fields[k.upper()] = v
                    if fields:
                        self.start_print.append(fields)
                elif word == "EXCLUDE_OBJECT_DEFINE":
                    cm = re.search(r"CENTER=([-\d.]+),([-\d.]+)", code)
                    if cm:
                        self.centers.append((float(cm.group(1)), float(cm.group(2))))
        for pt, pv in pend:
            self.tool_set_temps.setdefault(pt, []).append(pv)

    def hnum(self, key, default=None):
        return first_num(self.header.get(key), default)

    def hnums(self, key):
        return nums(self.header.get(key))

    @property
    def layer_count(self):
        """Layers counted from the G-code layer markers (0 when there are none). Slicers may write more than one
        marker kind per layer, so the count of the most frequent kind is used, never the sum."""
        return max(self.layer_kinds.values()) if self.layer_kinds else 0

    def wait_temps(self, tool):
        """Positive M109 temperatures set while tool is the ACTIVE tool (an M104 before a T<n> is a preheat of the
        NEXT tool, so M104 is never attributed here)."""
        return sorted(set(s for t, s, w in self.nozzle if w == "M109" and t == tool and s > 0))

    def tools_used(self):
        return sorted(set(self.tools))

    def nozzle_by_tool(self):
        out = {}
        for tool, s, _ in self.nozzle:
            if s > 0:
                out.setdefault(tool, set()).add(s)
        return out

    def start_field(self, name):
        """First positive numeric START_PRINT field (e.g. EXTRUDER_TEMP, BED_TEMP), else None."""
        for f in self.start_print:
            v = f.get(name)
            if isinstance(v, float) and v > 0:
                return v
        return None

    def bed_first(self):
        """First-layer bed temperature: the START_PRINT BED_TEMP macro field (K2 / K2 Plus; the M140 S0 before it is
        a reset and never counts), else M190/M140 after the first layer marker, else a header initial-layer key
        that matches a temperature in the G-code, else the first positive (a preheat may be taken; see bed_note)."""
        sp = self.start_field("BED_TEMP")
        if sp is not None:
            self.bed_note = "from START_PRINT BED_TEMP"
            return sp
        pos = [(s, c) for s, c in self.bed_after if s > 0]
        if pos:
            for s, c in pos:
                if c == "M190":
                    self.bed_note = "from the first M190 after the first layer marker"
                    return s
            self.bed_note = "from the first M140 after the first layer marker"
            return pos[0][0]
        seen = set(s for s, _ in self.bed)
        for k, v in self.header.items():
            if k.endswith("_temp_initial_layer") and "plate" in k:
                for n in nums(v):
                    if n > 0 and n in seen:
                        self.bed_note = "from header %s" % k
                        return n
        for s, _ in self.bed:
            if s > 0:
                self.bed_note = "NOTE: no layer marker or header key found; first positive bed command used (may be a preheat)"
                return s
        return None

    def chamber_cmds(self):
        return sorted(set(c for _, c in self.chamber))

    def summary(self):
        nt = {("T%s" % k if k is not None else "T?"): sorted(int(x) for x in v)
              for k, v in self.nozzle_by_tool().items()}
        sp = "; ".join(" ".join("%s=%s" % (k, int(v) if isinstance(v, float) and v == int(v) else v)
                                for k, v in f.items()) for f in self.start_print)
        return ("tools=%s start_print=[%s] nozzle=%s bed=%s chamber=%s fanON=%d fanOFF=%d" % (
            self.tools_used(), sp, nt, sorted(set(int(s) for s, _ in self.bed)),
            sorted(set((int(s), c) for s, c in self.chamber)), self.fan_on, self.fan_off))


# --------------------------------------------------------------------------
# Discovery of presets (cached) and scenario context
# --------------------------------------------------------------------------


def table_rows(body):
    rows = []
    for ln in body.split("\n"):
        if "|" not in ln:
            continue
        ln = ln.strip().lstrip("-*").strip().strip("|")
        cells = [c.strip().strip("`") for c in ln.split("|")]
        if len(cells) < 3 or all(re.fullmatch(r":?-{2,}:?", c) or c == "" for c in cells):
            continue
        if cells[0].lower() in ("name", "preset"):
            continue
        rows.append(cells)
    return rows


class Disc:
    def __init__(self, client):
        self.c = client
        self.cache = {}

    def listing(self, **args):
        key = json.dumps(args, sort_keys=True)
        if key in self.cache:
            return self.cache[key]
        rows = []
        page = 1
        while page < 200:
            r = self.c.call("list_presets", dict(args, page=page))
            if r.is_error:
                self.cache[key] = None
                return None
            rows += table_rows(r.body)
            cur, total = first_num(r.front.get("page")), first_num(r.front.get("total_pages"))
            if cur is not None and total is not None:
                more = cur < total
            else:
                more = re.search(r"Next:\s*page\s*=\s*%d" % (page + 1), r.text) is not None
            if not more:
                break
            page += 1
        self.cache[key] = rows
        return rows

    def printers(self):
        rows = self.listing(type="printer", printer="any") or []
        return [r[0] for r in rows]

    def process(self, printer):
        """Pick a Standard process preset: dict(name, layer)."""
        rows = self.listing(type="process", printer=printer) or []
        best = None
        for r in rows:
            lay = first_num(r[2]) if len(r) > 2 else None
            score = (0 if "Standard" in r[0] else 1, 0 if r[1].lower().startswith("system") else 1)
            if best is None or score < best[0]:
                best = (score, {"name": r[0], "layer": lay})
        return best[1] if best else None

    def filament(self, printer, material):
        """Pick a system filament preset of a material: dict(name, id, temp, source)."""
        rows = self.listing(type="filament", printer=printer, filament_type=material) or []
        best = None
        for r in rows:
            if len(r) < 4:
                continue
            name, source = r[0], r[1]
            if source.lower().startswith("user"):
                continue
            if material == "ABS" and len(r) > 4 and r[4] == ABS_CATALOG:
                rank = -1  # the user's Hyper ABS
            elif name.startswith("CR-%s @" % material):
                rank = 0
            elif name.startswith("Generic %s" % material):
                rank = 1
            elif name.startswith("CR-%s" % material):
                rank = 2
            else:
                rank = 3
            if best is None or (rank, len(name)) < best[0]:
                best = ((rank, len(name)), {
                    "name": name, "source": source,
                    "id": r[4] if len(r) > 4 else "",
                    "temp": first_num(r[5]) if len(r) > 5 else None})
        return best[1] if best else None

    def user_preset(self, printer, needle):
        rows = self.listing(type="filament", printer="any", source="user") or []
        for r in rows:
            if needle.lower() in r[0].lower():
                return r[0]
        return None


class Ctx:
    """One scenario's workspace: project helpers, checks, notes."""

    def __init__(self, run, scen):
        self.run = run
        self.scen = scen
        self.disc = run.disc
        self.fails = []
        self.notes = []
        self.tmp = tempfile.mkdtemp(prefix="acc-stl-", dir=run.tmproot)
        self.deadline = time.time() + scen["timeout"]
        self.projects = []
        self.seq = 0
        self.last_job = None
        self.gcodes = 0

    @property
    def c(self):
        return self.run.client  # may be a fresh client after a server restart

    # ---- bookkeeping
    def note(self, msg):
        self.notes.append(msg)

    def check(self, cond, msg):
        if not cond:
            self.fails.append(msg)
        return bool(cond)

    def skip(self, reason):
        raise Skip(reason)

    def die(self, msg):
        raise ScenarioFail(msg)

    # ---- calls
    def call(self, _tool, /, _t=CALL_TIMEOUT, **args):
        """Call a tool. _tool and _t are the harness's own (positional-only / underscore) names so that they can
        never collide with a tool argument such as slice_project's own `timeout`; all **args go to the tool."""
        left = self.deadline - time.time()
        if left <= 0:
            raise ScenarioTimeout("scenario timeout")
        return self.c.call(_tool, args, min(_t, left))

    def must(self, _tool, /, **args):
        r = self.call(_tool, **args)
        if r.is_error:
            raise ScenarioFail("%s failed: [%s] %s" % (_tool, r.code, r.short()))
        return r

    def v72_by_layer_skip(self, nfilaments):
        """Creality Print 7.2 crashes on 2+ filaments printed by layer (docs/tools.md, warning v72_by_layer_crash)."""
        if nfilaments >= 2 and self.run.dialect == "v72":
            self.skip("Creality Print 7.2 (dialect v72) crashes slicing 2+ filaments by layer "
                      "(docs/tools.md: warning v72_by_layer_crash); not sliced")

    def require_tool(self, tool):
        if tool not in self.run.tools:
            self.skip("tool %s is not offered by this build" % tool)

    def require_arg(self, tool, arg):
        """Skip when a documented optional argument is missing from the tool schema (instead of a later confusing FAIL)."""
        if tool in self.run.tools and arg not in self.run.tools[tool]:
            self.skip("tool %s does not offer the documented argument '%s' in this build; scenario not run" % (tool, arg))

    # ---- presets
    def printer(self, nozzle):
        family = getattr(self.run.args, "printer_family", None) or PRINTER_FAMILY
        name = PRINTER_FMT.format(family=family, nozzle=nozzle)
        if name not in self.disc.printers():
            raise HarnessError("required printer preset '%s' not found (list_presets type=printer printer=any). "
                               "The printer family required is '%s'; use --printer-family NAME to test another "
                               "(the preset must be called '<family> <nozzle> nozzle')." % (name, family))
        return name

    def bed(self, printer):
        """(bed side, printable height) in mm of a printer preset, read from the G-code header (printable_area,
        printable_height) of a one-cube probe slice, cached per run. The size scenarios scale from it, so
        --printer-family needs no hard-coded 350."""
        if printer in self.run.bed_cache:
            return self.run.bed_cache[printer]
        pid, _, _ = self.mk("bedprobe", printer, ["PLA"])
        self.add_must(pid, self.cube())
        g = self.slice_ok(pid).gcode()
        area = nums(g.header.get("printable_area"))
        side = max(area) if area else None
        height = g.hnum("printable_height")
        if not side or not height:
            raise HarnessError("cannot derive the bed size of %s: header printable_area=%r printable_height=%r" % (
                printer, g.header.get("printable_area"), g.header.get("printable_height")))
        self.run.bed_cache[printer] = (float(side), float(height))
        self.note("bed of %s from the G-code header: %g x %g x %g mm" % (printer, side, side, height))
        return self.run.bed_cache[printer]

    def process(self, printer):
        p = self.disc.process(printer)
        if not p:
            raise HarnessError("no process preset found for %s" % printer)
        return p

    def fil(self, printer, material):
        f = self.disc.filament(printer, material)
        if not f:
            raise HarnessError("no %s system filament preset found for %s" % (material, printer))
        return f

    def colour(self, material):
        return ABS_COLOUR if material == "ABS" else PLA_COLOUR

    # ---- models
    def stl(self, name, x, y, z):
        return write_box_stl(os.path.join(self.tmp, name + ".stl"), x, y, z)

    def cube(self):
        return self.stl("cube20", 20, 20, 20)

    # ---- projects
    def pname(self, tag):
        self.seq += 1
        slug = re.sub(r"[^a-z0-9]+", "-", ("%s-%s" % (self.scen["id"], tag)).lower()).strip("-")
        return "%s%s-%d" % (PREFIX, slug[:48], self.seq)

    def mk_raw(self, tag, **args):
        """create_project; registers the id for deletion. Returns the Reply."""
        for opt in ("spools", "bed_type"):
            if opt in args:
                self.require_arg("create_project", opt)
        args["name"] = self.pname(tag)
        r = self.call("create_project", **args)
        if r.ok:
            pid = r.front.get("project")
            if pid:
                self.projects.append(str(pid))
                self.run.created.append(str(pid))
                self.run.created_ever.add(str(pid))
            else:
                # Never leave an unknown project behind: find it by name.
                self.run.unknown_names.append(args["name"])
        return r

    def mk(self, tag, printer, mats, bed_type=None, process=None, spools=None):
        """Project with discovered presets for materials (e.g. ['ABS','PLA'])."""
        args = {"printer": printer}
        proc = process or self.process(printer)
        if isinstance(proc, dict):
            args["process"] = proc["name"]
        if spools is not None:
            args["spools"] = spools
        else:
            args["filaments"] = [{"preset": self.fil(printer, m)["name"], "colour": self.colour(m)} for m in mats]
        if bed_type:
            args["bed_type"] = bed_type
        r = self.mk_raw(tag, **args)
        if r.is_error:
            raise ScenarioFail("create_project failed: [%s] %s" % (r.code, r.short()))
        return str(r.front["project"]), r, (proc if isinstance(proc, dict) else None)

    def add(self, pid, path, **kw):
        kw.setdefault("include_screenshot", False)
        return self.call("add_model", project=pid, path=path, **kw)

    def add_must(self, pid, path, **kw):
        r = self.add(pid, path, **kw)
        if r.is_error:
            raise ScenarioFail("add_model failed: [%s] %s" % (r.code, r.short()))
        return r

    def by_object(self, pid):
        self.must("manage_plates", project=pid, action="set", plate=1,
                  values={"print_sequence": self.run.seq_value("object")})

    # ---- slicing
    def slice(self, pid, **kw):
        """Slice and return SliceResult (ok False when the slice was refused)."""
        left = self.deadline - time.time()
        kw.setdefault("wait", int(max(1, min(600, left - 10))))
        kw.setdefault("timeout", int(max(30, min(1800, left - 5))))
        r = self.call("slice_project", _t=kw["wait"] + 60, project=pid, **kw)
        while r.ok and r.front.get("state") == "running" and not kw.get("background"):
            job = r.front.get("job_id")
            self.last_job = job
            if not job:
                break
            r = self.call("get_slice_status", _t=100, job_id=job, wait=30)
        return SliceResult(self, r)

    def slice_ok(self, pid, **kw):
        sr = self.slice(pid, **kw)
        if not sr.ok:
            raise ScenarioFail("slice failed: [%s] %s" % (sr.reply.code, sr.reply.short(400)))
        if sr.warnings:
            self.note("warnings: " + " | ".join(w[:170] for w in sr.warnings))
        return sr


class SliceResult:
    def __init__(self, ctx, reply):
        self.ctx = ctx
        self.reply = reply
        f = reply.front
        self.ok = reply.ok and f.get("state") == "finished"
        self.state = f.get("state")
        self.plates = [p for p in (f.get("plates") or []) if isinstance(p, dict)]
        w = f.get("warnings") or []
        self.warnings = [str(x) for x in (w if isinstance(w, list) else [w])]
        self.handoff = [h for h in (f.get("handoff") or []) if isinstance(h, dict)]
        self._g = None

    @property
    def plate(self):
        return self.plates[0] if self.plates else {}

    @property
    def layers(self):
        return self.plate.get("layers")

    def tools(self, i=0):
        if i < len(self.handoff):
            return [t for t in (self.handoff[i].get("tools") or []) if isinstance(t, dict)]
        return []

    def slot_map(self, i=0):
        out = {}
        if i < len(self.handoff):
            for e in self.handoff[i].get("slot_map") or []:
                if isinstance(e, dict):
                    out[e.get("filament")] = e.get("slot")
        return out

    def gcode(self, i=0):
        paths = [h.get("gcode_path") for h in self.handoff if h.get("gcode_path")]
        if i >= len(paths) or not os.path.isfile(paths[i]):
            raise ScenarioFail("G-code file missing for plate %d (%s)" % (i + 1, paths[i] if i < len(paths) else "no handoff"))
        g = Gcode(paths[i])
        keep = self.ctx.run.keep_dir
        if keep:
            self.ctx.gcodes += 1
            dst = os.path.join(keep, "%s_%d.gcode" % (re.sub(r"[^A-Za-z0-9_.-]", "_", self.ctx.scen["id"]), self.ctx.gcodes))
            try:
                os.makedirs(keep, exist_ok=True)
                shutil.copyfile(paths[i], dst)
            except OSError as e:
                if not self.ctx.run.keep_warned:
                    self.ctx.run.keep_warned = True
                    print("WARNING: --keep-gcode could not copy G-code to %s: %s (further copy failures are not repeated)" % (keep, e))
        return g

    def purge_note(self):
        p = self.plate
        bits = []
        for k in ("changes", "prime_tower_g", "prime_tower_s", "flush_g", "flush_changes", "total_g"):
            if k in p:
                bits.append("%s=%s" % (k, p[k]))
        return "purge: " + ", ".join(bits) if bits else "purge: no multi-filament data"


# --------------------------------------------------------------------------
# Run state
# --------------------------------------------------------------------------

SCENARIOS = []


def scenario(group, name, observe=False, timeout=900):
    def deco(fn):
        SCENARIOS.append({"group": group, "name": name, "id": "%s/%s" % (group, name),
                          "fn": fn, "observe": observe, "timeout": timeout})
        return fn
    return deco


class Run:
    def __init__(self, args):
        self.args = args
        self.client = None
        self.disc = None
        self.tools = {}
        self.created = []
        self.created_ever = set()   # every id recorded from a create reply: the only ids ever deleted
        self.unknown_names = []
        self.dialect = ""
        self.restarts = 0
        self.recovered = []
        self.tmproot = tempfile.mkdtemp(prefix="acc-run-")
        self.keep_dir = args.keep_gcode
        self.keep_warned = False
        self._seq = {}
        self.bed_cache = {}         # printer preset -> (bed side mm, printable height mm), from a probe slice's header

    def seq_value(self, word):
        """Value of print_sequence containing word ('object' or 'layer')."""
        if word in self._seq:
            return self._seq[word]
        val = "by " + word
        r = self.client.call("describe_setting", {"key": "print_sequence"})
        if r.ok:
            for v, _ in enum_pairs(r.front.get("enum")):
                if word in v.lower():
                    val = v
                    break
        self._seq[word] = val
        return val


def enum_pairs(e):
    out = []
    if isinstance(e, dict):
        out = [(str(k), str(v)) for k, v in e.items()]
    elif isinstance(e, list):
        for it in e:
            if isinstance(it, dict):
                for k, v in it.items():
                    out.append((str(k), str(v)))
            else:
                s = str(it)
                k, _, v = s.partition(":")
                out.append((k.strip(), v.strip() or k.strip()))
    elif isinstance(e, str):
        for ln in e.split("\n"):
            k, _, v = ln.partition(":")
            if k.strip():
                out.append((k.strip(), v.strip() or k.strip()))
    return out


# --------------------------------------------------------------------------
# Shared assertions
# --------------------------------------------------------------------------


def expected_layers(lh, objects=1, by_object=False):
    """(expected, tolerance) of the G-code layer count for 20 mm cubes. By layer the objects share layers, so the
    count is round(20/lh) (+-1); by object they print one after another, so it is the sum over the objects
    (objects * round(20/lh), +-1 per object)."""
    per = round(20.0 / lh)
    n = max(1, objects) if by_object else 1
    return per * n, n


def check_layers(ctx, sr, g, objects=1, by_object=False):
    """The G-code layer count (marker lines) must match round(20/layer_height); the reply's layer count too when
    the reply has one. A missing layer_height or no layer markers is a FAIL, never a silent skip."""
    lh = g.hnum("layer_height")
    if not lh:
        ctx.check(False, "no layer_height in the G-code header; the layer count cannot be checked")
        return lh
    exp, tol = expected_layers(lh, objects, by_object)
    how = ("%d objects by object: %d x round(20/%.2f)" % (objects, objects, lh)) if by_object and objects > 1 \
        else "round(20/%.2f)" % lh
    gl = g.layer_count
    if not gl:
        ctx.check(False, "no layer markers (LAYER_CHANGE / CHANGE_LAYER / ;LAYER: / layer num/total_layer_count) in the G-code; "
                         "the layer count cannot be checked")
    else:
        ctx.check(abs(gl - exp) <= tol,
                  "G-code layers %s, expected about %s=%d (+-%d for the first layer)" % (gl, how, exp, tol))
    if sr.layers:
        ctx.check(abs(sr.layers - exp) <= tol,
                  "reply layers %s, expected about %s=%d (+-%d for the first layer)" % (sr.layers, how, exp, tol))
    else:
        ctx.note("the slice reply carries no plate layer count; only the G-code count (%s) was checked" % (gl or "none"))
    return lh


def reply_warnings(r):
    """Real warning signals of a tool reply only: a `warnings` front matter key, body lines under a Warnings heading,
    or body lines starting with Warning / Note:. Never the project or name lines."""
    out = []
    w = r.front.get("warnings") if isinstance(r.front, dict) else None
    if w:
        out += [str(x).strip() for x in (w if isinstance(w, list) else [w]) if str(x).strip()]
    in_sec = False
    for ln in (r.body or "").split("\n"):
        t = ln.strip()
        if re.match(r"^(#+\s*|\*\*)?warnings?\s*:?\s*(\*\*)?$", t, re.I):
            in_sec = True
            continue
        if in_sec:
            if not t or t.startswith("#"):
                in_sec = False
                continue
            out.append(t.lstrip("-* ").strip())
        elif re.match(r"^[-*\s]*(warning\b|note:)", t, re.I):
            out.append(t.lstrip("-* ").strip())
    return out


def warn_text(r):
    ws = reply_warnings(r)
    return "tool warned: " + " | ".join(w[:240] for w in ws[:3]) if ws else "tool did not warn"


def check_nozzle_temp(ctx, g, preset, label):
    """Observed nozzle temperatures (M104/M109 S>0 and START_PRINT EXTRUDER_TEMP) must include one within 10 degrees
    of the PRESET's nozzle temperature. A preset without a known temperature is a FAIL (no silent skip)."""
    temps = sorted(set([s for _, s, _ in g.nozzle if s > 0] +
                       [f["EXTRUDER_TEMP"] for f in g.start_print
                        if isinstance(f.get("EXTRUDER_TEMP"), float) and f["EXTRUDER_TEMP"] > 0]))
    hdr = g.hnums("nozzle_temperature") + g.hnums("nozzle_temperature_initial_layer")
    want = preset.get("temp") if isinstance(preset, dict) else preset
    if not temps:
        ctx.check(False, "%s: no M104/M109 with S>0 or START_PRINT EXTRUDER_TEMP found" % label)
        return
    if not want:
        ctx.check(False, "%s: the preset's nozzle temperature could not be determined (list_presets gave none), so "
                         "the G-code temperatures %s cannot be checked" % (label, [int(t) for t in temps]))
        return
    ctx.check(any(abs(t - want) <= 10 for t in temps),
              "%s: nozzle temps %s do not reach the preset's %s" % (label, [int(t) for t in temps], int(want)))
    ctx.note("%s nozzle temps %s (preset %s, header %s)" % (label, [int(t) for t in temps], want, hdr))


def check_tool_temps(ctx, g, wants, label):
    """Tool Ti must run the preset temperature of filament i+1 (wants[i]). It checks, each within 10 C of the preset:
    (1) the header nozzle_temperature array entry of tool i; (2) the nozzle temperature the G-code really sets for
    tool i: the LAST M104 S>0 after the tool's first T<n> select and before the next layer marker (so T0 is judged
    before the first LAYER_CHANGE, a later tool at its first toolchange layer; an M104 before a select is a preheat
    of the NEXT tool and is never attributed to the current tool, nor is an M104 without a T parameter that is
    followed by another select or a toolchange marker before the next layer marker), plus START_PRINT EXTRUDER_TEMP for the first tool selected; (3) M109 lines
    while the tool is active, when the file has any (K2 G-code has none). A tool for which no G-code temperature is
    found at all FAILS with a clear message; it is never skipped silently."""
    hdr = g.hnums("nozzle_temperature")
    first = g.tools[0] if g.tools else None
    sp = g.start_field("EXTRUDER_TEMP")
    for i, w in enumerate(wants):
        if not w:
            ctx.check(False, "%s: the preset nozzle temperature of T%d could not be determined" % (label, i))
            continue
        if i < len(hdr):
            ctx.check(abs(hdr[i] - w) <= 10, "%s: header nozzle_temperature for T%d is %s, the filament preset says %s" % (
                label, i, int(hdr[i]), int(w)))
        else:
            ctx.check(False, "%s: header nozzle_temperature %s has no entry for T%d" % (label, [int(x) for x in hdr], i))
        sets = g.tool_set_temps.get(i, [])
        got = None
        if sets:
            got = sets[-1]
            what = "last M104 after T%d is selected" % i
        elif i == first and sp is not None:
            got = sp
            what = "START_PRINT EXTRUDER_TEMP (no M104 after T%d is selected)" % i
        if got is None:
            ctx.check(False, "%s: no per-tool nozzle temperature found in the G-code for T%d (no M104 S>0 after its first "
                             "select and before the next layer marker, no START_PRINT EXTRUDER_TEMP for it)" % (label, i))
        else:
            ctx.check(abs(got - w) <= 10, "%s: G-code nozzle temperature of T%d is %s (%s), the filament preset says %s" % (
                label, i, int(got), what, int(w)))
        if i == first and sp is not None:
            ctx.check(abs(sp - w) <= 10, "%s: START_PRINT EXTRUDER_TEMP %s for the first tool T%d does not match the preset's %s" % (
                label, int(sp), i, int(w)))
        mt = g.wait_temps(i)
        if mt:
            ctx.check(any(abs(t - w) <= 10 for t in mt), "%s: M109 temps %s while T%d is active do not match the preset's %s" % (
                label, [int(t) for t in mt], i, int(w)))
    ctx.note("%s: preset temps by tool %s, header %s, G-code M104 by tool %s, START_PRINT %s, M109 while active %s" % (
        label, [int(w) if w else None for w in wants], [int(x) for x in hdr],
        {("T%d" % t): [int(x) for x in v] for t, v in sorted(g.tool_set_temps.items())},
        int(sp) if sp is not None else None,
        {("T%d" % i): [int(t) for t in g.wait_temps(i)] for i in range(len(wants))}))


def describe_chamber(ctx, g, label):
    act = g.header.get("activate_chamber_temp_control")
    ctrl = str(act).strip().strip('"') in ("1", "true") if act is not None else None
    cham = g.hnums("chamber_temperature")
    cmds = g.chamber_cmds()
    ctx.note("%s chamber: activate=%s chamber_temperature=%s codes=%s bed=%s fan(on/off)=%d/%d" % (
        label, act, cham, cmds or "none", sorted(set(int(s) for s, _ in g.bed)), g.fan_on, g.fan_off))
    if ctrl and any(c > 0 for c in cham):
        ctx.check(bool(cmds), "%s: chamber control is on in the preset but no M141/M191 appears" % label)


# --------------------------------------------------------------------------
# [baseline]
# --------------------------------------------------------------------------


@scenario("baseline", "k2plus-0.4-pla-cube", timeout=900)
def sc_baseline(ctx):
    """Single-colour PLA 20 mm cube on the K2 Plus 0.4: slice, layers, nozzle and bed in the header."""
    pr = ctx.printer("0.4")
    pid, _, proc = ctx.mk("pla", pr, ["PLA"])
    ctx.add_must(pid, ctx.cube())
    sr = ctx.slice_ok(pid)
    g = sr.gcode()
    check_layers(ctx, sr, g)
    nd = g.hnum("nozzle_diameter")
    ctx.check(nd == 0.4, "header nozzle_diameter is %s, expected 0.4" % nd)
    area = nums(g.header.get("printable_area"))
    if area:
        family = getattr(ctx.run.args, "printer_family", None) or PRINTER_FAMILY
        if family == PRINTER_FAMILY:
            ctx.check(max(area) == 350, "printable_area max is %s, expected 350 for %s" % (max(area), family))
        else:
            ctx.check(max(area) > 0, "printable_area max is %s" % max(area))
            ctx.note("--printer-family %s: bed %g mm taken from the header, the 350 check is K2 Plus only" % (family, max(area)))
    else:
        ctx.note("no printable_area key in the header; bed size not asserted")
    ctx.note("layers=%s time_s=%s %s" % (sr.layers, sr.plate.get("time_s"), g.summary()))


# --------------------------------------------------------------------------
# [abs-pla]
# --------------------------------------------------------------------------


def single_material(ctx, mat):
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk(mat.lower(), pr, [mat])
    ctx.add_must(pid, ctx.cube())
    sr = ctx.slice_ok(pid)
    g = sr.gcode()
    check_layers(ctx, sr, g)
    check_nozzle_temp(ctx, g, ctx.fil(pr, mat), mat)
    describe_chamber(ctx, g, mat)
    ctx.note("header: nozzle_temperature=%s hot_plate_temp=%s filament_settings_id=%s" % (
        g.header.get("nozzle_temperature"), g.header.get("hot_plate_temp"), g.header.get("filament_settings_id")))


@scenario("abs-pla", "abs-only")
def sc_abs(ctx):
    """(a) ABS only: nozzle temp near the preset; chamber/bed/fan codes observed."""
    single_material(ctx, "ABS")


@scenario("abs-pla", "pla-only")
def sc_pla(ctx):
    """(b) PLA only: same checks."""
    single_material(ctx, "PLA")


def abs_pla_two(ctx):
    """ABS (filament 1) + PLA (filament 2) printed BY OBJECT with arrange true: the only way Creality Print slices
    them (by layer it refuses with FILAMENTS_DIFFERENT_TEMP, see abs-pla/by-layer-refused)."""
    pr = ctx.printer("0.4")
    fa, fp = ctx.fil(pr, "ABS"), ctx.fil(pr, "PLA")
    pid, _, _ = ctx.mk("two", pr, ["ABS", "PLA"])
    ctx.by_object(pid)
    ctx.add_must(pid, ctx.cube(), filament=1, name="abs-cube")
    ctx.add_must(pid, ctx.cube(), filament=2, name="pla-cube")
    sr = ctx.slice_ok(pid, arrange=True)
    g = sr.gcode()
    ctx.check(set(g.tools_used()) >= {0, 1}, "both T0 and T1 should be selected, saw %s" % g.tools_used())
    check_tool_temps(ctx, g, [fa.get("temp"), fp.get("temp")], "ABS+PLA")
    cols = [c.lower() for c in re.findall(r"#[0-9A-Fa-f]{6}", g.header.get("filament_colour", ""))]
    if cols:
        ctx.check(cols[:2] == [ABS_COLOUR.lower(), PLA_COLOUR.lower()],
                  "header filament_colour %s does not follow ABS then PLA" % cols[:2])
    ctx.note(sr.purge_note())
    ctx.note(g.summary())
    for w in sr.warnings:
        if re.search(r"chamber|bed|soft|temperature|purge", w, re.I):
            ctx.note("relevant warning: " + w[:200])


@scenario("abs-pla", "by-layer-refused")
def sc_abs_pla_refused(ctx):
    """(c) ABS + PLA printed BY LAYER: Creality Print refuses (slicer_error FILAMENTS_DIFFERENT_TEMP, exit -62)."""
    ctx.v72_by_layer_skip(2)
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("refused", pr, ["ABS", "PLA"])
    ctx.add_must(pid, ctx.cube(), filament=1, position=[120, 175])
    ctx.add_must(pid, ctx.cube(), filament=2, position=[230, 175])
    sr = ctx.slice(pid)
    if sr.ok:
        ctx.check(False, "ABS + PLA printed by layer finished, expected the refusal FILAMENTS_DIFFERENT_TEMP (-62)")
        return
    rp = sr.reply
    ctx.check(rp.code == "slicer_error", "code is %r, expected slicer_error" % rp.code)
    name, code = rp.field("exit_name"), rp.field("exit_code")
    ctx.check(name is not None and str(name) == "FILAMENTS_DIFFERENT_TEMP",
              "structured field exit_name is %r, expected FILAMENTS_DIFFERENT_TEMP" % (name,))
    ctx.check(code is not None and first_num(code) == -62, "structured field exit_code is %r, expected -62" % (code,))
    e = rp.front.get("error")
    hint = e.get("hint") if isinstance(e, dict) else None
    ctx.note("message: " + rp.short(400))
    ctx.note("hint: %s" % (hint if hint else "no separate hint field in the error"))


@scenario("abs-pla", "abs-plus-pla-by-object-arrange")
def sc_abs_pla_object(ctx):
    """(d) Same two filaments printed by object with arrange true."""
    abs_pla_two(ctx)


@scenario("abs-pla", "layer-action-material-change", observe=True)
def sc_layer_action(ctx):
    """(e) One ABS cube, a colour change to PLA at layer 50 via set_layer_actions (documented path)."""
    ctx.require_tool("set_layer_actions")
    ctx.v72_by_layer_skip(2)
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("layer", pr, ["ABS", "PLA"])
    ctx.add_must(pid, ctx.cube(), filament=1)
    r = ctx.call("set_layer_actions", project=pid, plate=1,
                 actions=[{"layer": 50, "type": "color_change", "filament": 2}])
    if r.is_error:
        ctx.note("set_layer_actions refused: [%s] %s" % (r.code, r.short(300)))
        return
    sr = ctx.slice_ok(pid)
    g = sr.gcode()
    ctx.note("tools used %s; %s" % (g.tools_used(), sr.purge_note()))
    m = re.search(r"Layer actions[^\n]*\n(?:.*\n){0,6}", sr.reply.body)
    if m:
        ctx.note("layer actions block: " + re.sub(r"\s+", " ", m.group(0))[:300])


# --------------------------------------------------------------------------
# [cfs]  spools: slot 1 = ABS = T1A, slot 3 = PLA = T1C
# --------------------------------------------------------------------------


def spool(slot, mat, fid, colour, status="defined"):
    return {"slot": slot, "catalog_id": fid, "material": mat, "colour": colour,
            "status": status, "name": "acc %s" % mat}


def cfs_pair(ctx, order, tag):
    """Two spools sliced BY OBJECT with arrange true (ABS + PLA by layer is refused: FILAMENTS_DIFFERENT_TEMP)."""
    pr = ctx.printer("0.4")
    sp = {"ABS": spool("T1A", "ABS", ABS_CATALOG, BLACK), "PLA": spool("T1C", "PLA", PLA_CATALOG, BLACK)}
    pid, r, _ = ctx.mk(tag, pr, None, spools=[sp[m] for m in order])
    fl = [f for f in (r.front.get("filaments") or []) if isinstance(f, dict)]
    wants = []
    for i, m in enumerate(order):
        pname = fl[i].get("preset") if i < len(fl) else None
        rows = ctx.disc.listing(type="filament", printer=pr, filament_type=m) or []
        t = next((first_num(r_[5]) for r_ in rows if len(r_) > 5 and pname and r_[0] == pname), None)
        wants.append(t if t else ctx.fil(pr, m).get("temp"))
    ctx.by_object(pid)
    for i in range(len(order)):
        ctx.add_must(pid, ctx.cube(), filament=i + 1)
    sr = ctx.slice_ok(pid, arrange=True)
    want = {0: sp[order[0]]["slot"], 1: sp[order[1]]["slot"]}
    got = sr.slot_map()
    ctx.check(got == want, "slot_map %s, expected %s" % (got, want))
    ctx.note("slot_map=%s tools=%s" % (got, [(t.get("tool"), t.get("type"), t.get("spool_slot")) for t in sr.tools()]))
    g = sr.gcode()
    ctx.check(set(g.tools_used()) >= {0, 1}, "both T0 and T1 should be selected, saw %s" % g.tools_used())
    check_tool_temps(ctx, g, wants, "+".join(order))
    ctx.note(g.summary())
    return sr


@scenario("cfs", "spools-abs-then-pla")
def sc_cfs_a(ctx):
    """(a) T1A ABS + T1C PLA in that order: filament 0 -> T1A, filament 1 -> T1C."""
    cfs_pair(ctx, ["ABS", "PLA"], "abs-pla")


@scenario("cfs", "spools-pla-then-abs")
def sc_cfs_b(ctx):
    """(b) Swapped order: slot_map follows the order (0 -> T1C, 1 -> T1A)."""
    cfs_pair(ctx, ["PLA", "ABS"], "pla-abs")


@scenario("cfs", "undefined-spool-refused")
def sc_cfs_c(ctx):
    """(c) A spool with status 'undefined' in T1B must be refused with invalid_input."""
    pr = ctx.printer("0.4")
    r = ctx.mk_raw("undef", printer=pr, spools=[spool("T1A", "ABS", ABS_CATALOG, BLACK),
                                                {"slot": "T1B", "material": "PLA", "status": "undefined"}])
    ctx.check(r.is_error and r.code == "invalid_input",
              "expected invalid_input, got %s" % ("error " + r.code if r.is_error else "a created project"))
    ctx.note("reply: " + r.short(240))


@scenario("cfs", "two-pla-spools-same-material")
def sc_cfs_d(ctx):
    """(d) Two PLA spools T1C and T1D: each gets its own tool and slot."""
    ctx.v72_by_layer_skip(2)
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("pla2", pr, None, spools=[spool("T1C", "PLA", PLA_CATALOG, BLACK),
                                                 spool("T1D", "PLA", PLA_CATALOG, PINK)])
    ctx.add_must(pid, ctx.cube(), filament=1, position=[120, 175])
    ctx.add_must(pid, ctx.cube(), filament=2, position=[230, 175])
    sr = ctx.slice_ok(pid)
    ctx.check(sr.slot_map() == {0: "T1C", 1: "T1D"}, "slot_map %s, expected {0: T1C, 1: T1D}" % sr.slot_map())
    ctx.note(sr.purge_note())


@scenario("cfs", "five-spools-one-cfs", observe=True)
def sc_cfs_e(ctx):
    """(e) Five spools (T1A-T1D and T2A) with one CFS of four slots: does the tool warn or refuse?"""
    pr = ctx.printer("0.4")
    sps = [spool("T1A", "ABS", ABS_CATALOG, BLACK), spool("T1B", "PLA", PLA_CATALOG, "#FF0000"),
           spool("T1C", "PLA", PLA_CATALOG, BLACK), spool("T1D", "PLA", PLA_CATALOG, PINK),
           spool("T2A", "PLA", PLA_CATALOG, "#AA22AA")]
    r = ctx.mk_raw("five", printer=pr, spools=sps)
    if r.is_error:
        ctx.note("refused: [%s] %s" % (r.code, r.short(300)))
    else:
        ctx.note("create_project accepted 5 spools on one CFS; %s" % warn_text(r))
        ctx.note("first lines: " + r.short(300))


@scenario("cfs", "catalog-exact-vs-generic", observe=True)
def sc_cfs_f(ctx):
    """(f) catalog_id 03001 (Hyper ABS) must match exactly; 00001 (Generic PLA) is observed (exact or generic)."""
    pr = ctx.printer("0.4")
    rows = ctx.disc.listing(type="filament", printer=pr, filament_type="ABS") or []
    if not any(len(r_) > 4 and r_[4] == ABS_CATALOG for r_ in rows):
        ctx.skip("no filament preset with filament_id %s exists for %s; the exact-match check cannot apply" % (ABS_CATALOG, pr))
    r = ctx.mk_raw("match", printer=pr, spools=[spool("T1A", "ABS", ABS_CATALOG, BLACK),
                                                spool("T1C", "PLA", PLA_CATALOG, BLACK)])
    if r.is_error:
        ctx.note("refused: [%s] %s" % (r.code, r.short(300)))
        return
    fl = [f for f in (r.front.get("filaments") or []) if isinstance(f, dict)]
    matches = [f.get("match") for f in fl]   # None when the reply has no match field
    ctx.note("presets %s, match fields %s" % ([f.get("preset") for f in fl], matches))
    if len(matches) == 2 and matches[0] is not None:
        ctx.check(str(matches[0]) == "exact", "catalog_id %s gave match %s, expected exact" % (ABS_CATALOG, matches[0]))
        ctx.note("catalog_id %s (Generic PLA) gave match %s" % (PLA_CATALOG, matches[1]))
    else:
        ctx.note("OBSERVE: the reply has no match field for the filaments (nothing asserted); body mentions generic: %s" % bool(re.search(r"generic", r.body, re.I)))
    # An id no preset carries must fall back to the Generic preset of the material.
    r2 = ctx.mk_raw("nomatch", printer=pr, spools=[spool("T1C", "PLA", "99999", BLACK)])
    if r2.ok:
        m = [f.get("match") for f in (r2.front.get("filaments") or []) if isinstance(f, dict)]
        ctx.note("unknown catalog_id 99999 gave match %s" % m)
        if m and m[0] is not None:
            ctx.check(str(m[0]) == "generic", "unknown catalog_id gave match %s, expected generic" % m[0])
        else:
            ctx.note("OBSERVE: no match field for the unknown catalog_id; generic fallback not asserted")
    else:
        ctx.note("unknown catalog_id refused: [%s] %s" % (r2.code, r2.short(200)))


# --------------------------------------------------------------------------
# [nozzle]
# --------------------------------------------------------------------------


def nozzle_case(ctx, nozzle, mats):
    """Two-filament cases (ABS + PLA) are sliced BY OBJECT with arrange true; by layer they are refused."""
    pr = ctx.printer(nozzle)
    proc = ctx.process(pr)
    pid, _, _ = ctx.mk("n" + nozzle, pr, mats, process=proc)
    multi = len(mats) > 1
    if not multi:
        ctx.add_must(pid, ctx.cube(), filament=1)
    else:
        ctx.by_object(pid)
        for i in range(len(mats)):
            ctx.add_must(pid, ctx.cube(), filament=i + 1)
    sr = ctx.slice_ok(pid, **({"arrange": True} if multi else {}))
    g = sr.gcode()
    if multi:
        ctx.check(set(g.tools_used()) >= {0, 1}, "both T0 and T1 should be selected, saw %s" % g.tools_used())
        ctx.note("per-tool nozzle temps %s; %s" % ({("T%s" % k if k is not None else "T? (before first tool select)"): sorted(int(x) for x in v) for k, v in g.nozzle_by_tool().items()}, g.summary()))
    nd = g.hnum("nozzle_diameter")
    ctx.check(nd == float(nozzle), "header nozzle_diameter %s, expected %s" % (nd, nozzle))
    lh = g.hnum("layer_height")
    if proc.get("layer") and lh:
        ctx.check(abs(lh - proc["layer"]) < 1e-6, "header layer_height %s differs from process preset %s" % (lh, proc["layer"]))
    check_layers(ctx, sr, g, objects=len(mats), by_object=multi)
    ctx.note("process=%s layer_height=%s layers=%s tools=%s" % (proc["name"], lh, sr.layers, g.tools_used()))


for _n in NOZZLES:
    for _label, _mats in (("abs", ["ABS"]), ("pla", ["PLA"]), ("abs-pla", ["ABS", "PLA"])):
        def _mk(n=_n, m=_mats):
            def fn(ctx):
                nozzle_case(ctx, n, m)
            fn.__doc__ = "(a) %s nozzle, %s: header nozzle_diameter, layer height and a finished slice." % (n, "+".join(m))
            return fn
        scenario("nozzle", "%s-%s" % (_n, _label), timeout=1200)(_mk())


@scenario("nozzle", "switch-04-to-06-to-08-via-set-presets", observe=True, timeout=1800)
def sc_nozzle_switch(ctx):
    """(b) Change a 0.4 project to 0.6 then 0.8: observe what set_presets demands, then complete the change."""
    pr4 = ctx.printer("0.4")
    pid, _, _ = ctx.mk("switch", pr4, ["PLA"])
    ctx.add_must(pid, ctx.cube())
    for n in ("0.6", "0.8"):
        pr = ctx.printer(n)
        proc = ctx.process(pr)
        pla = ctx.fil(pr, "PLA")
        r = ctx.call("set_presets", project=pid, printer=pr)
        ctx.note("%s: printer-only change -> %s" % (n, "accepted" if r.ok else "refused [%s] %s" % (r.code, r.short(260))))
        r = ctx.call("set_presets", project=pid, printer=pr, process=proc["name"],
                     filaments=[{"preset": pla["name"], "colour": PLA_COLOUR}], include_screenshot=False)
        if r.is_error:
            raise ScenarioFail("complete change to %s failed: [%s] %s" % (n, r.code, r.short(300)))
        sr = ctx.slice_ok(pid)
        g = sr.gcode()
        nd = g.hnum("nozzle_diameter")
        ctx.check(nd == float(n), "after change to %s the header nozzle_diameter is %s" % (n, nd))
        ctx.note("%s: sliced, nozzle_diameter=%s layer_height=%s" % (n, nd, g.hnum("layer_height")))


@scenario("nozzle", "user-preset-cr-abs-04-on-06-refused", observe=True)
def sc_nozzle_user(ctx):
    """(c) User filament preset 'CR ABS 0.4' on the 0.6 nozzle: expect a refusal listing compatible presets."""
    pr4, pr6 = ctx.printer("0.4"), ctx.printer("0.6")
    name = ctx.disc.user_preset(pr4, "CR ABS 0.4")
    if not name:
        ctx.skip("user preset 'CR ABS 0.4' not found")
    r = ctx.mk_raw("userabs", printer=pr6, filaments=[{"preset": name, "colour": ABS_COLOUR}])
    ctx.check(r.is_error and r.code in ("invalid_input", "conflict"),
              "expected an invalid_input-like refusal, got %s" % ("error " + r.code if r.is_error else "a created project"))
    ctx.note("message: " + r.short(400))


# --------------------------------------------------------------------------
# [bed]
# --------------------------------------------------------------------------


def project_plates(ctx, pid):
    """get_project plates (create_project only returns a plate COUNT): list of dicts with bed_type, first_layer_bed_c."""
    r = ctx.must("get_project", project=pid)
    return [p for p in (r.front.get("plates") or []) if isinstance(p, dict)]


def bed_candidates(ctx):
    """Bed types discovered from describe_setting, else from the error of an invalid bed_type."""
    r = ctx.call("describe_setting", key="curr_bed_type")
    pairs = enum_pairs(r.front.get("enum")) if r.ok else []
    if pairs:
        return pairs
    pr = ctx.printer("0.4")
    pr_r = ctx.mk_raw("probe", printer=pr, filaments=[{"preset": ctx.fil(pr, "PLA")["name"], "colour": PLA_COLOUR}],
                      bed_type="acc-not-a-bed")
    names = sorted(set(re.findall(r"([A-Z][A-Za-z0-9]*(?: [A-Za-z0-9]+)* Plate)", pr_r.text)))
    if pr_r.ok:
        ctx.note("an invalid bed_type was accepted by create_project (silent fallback)")
    return [(n, n) for n in names]


@scenario("bed", "each-bed-type-pla", timeout=2400)
def sc_bed_types(ctx):
    """PLA cube per bed type: M140/M190 equals the reported first_layer_bed_c."""
    pr = ctx.printer("0.4")
    cands = bed_candidates(ctx)
    if not cands:
        ctx.skip("could not discover the bed types (describe_setting curr_bed_type had no enum and the error listed none)")
    ctx.note("candidates: %s" % [c[0] for c in cands])
    tested = 0
    for val, label in cands:
        r = None
        used = None
        for bt in dict.fromkeys([val, label]):
            r = ctx.mk_raw("bed", printer=pr, process=ctx.process(pr)["name"],
                           filaments=[{"preset": ctx.fil(pr, "PLA")["name"], "colour": PLA_COLOUR}], bed_type=bt)
            if r.ok:
                used = bt
                break
        if not r.ok:
            ctx.note("%s: create_project refused: [%s] %s" % (val, r.code, r.short(160)))
            continue
        pid = str(r.front["project"])
        plates = project_plates(ctx, pid)
        got_bt = str(plates[0].get("bed_type")) if plates else None
        ctx.check(got_bt is not None and got_bt.strip().lower() in (str(val).strip().lower(), str(label).strip().lower(), str(used).strip().lower()),
                  "%s: get_project bed_type is %r, not the requested bed type" % (used, got_bt))
        fl = plates[0].get("first_layer_bed_c") if plates else None
        want = first_num(fl[0] if isinstance(fl, list) and fl else fl)
        if not want:
            ctx.note("%s: PLA reports first_layer_bed_c %s (not supported on this bed); not sliced" % (used, fl))
            continue
        ctx.add_must(pid, ctx.cube())
        sr = ctx.slice_ok(pid)
        g = sr.gcode()
        got = g.bed_first()
        ctx.check(got == want, "%s: first-layer bed temp in G-code %s (%s), get_project says first_layer_bed_c %s" % (used, got, g.bed_note, want))
        if g.bed_note.startswith("NOTE"):
            ctx.note("%s: %s" % (used, g.bed_note))
        ctx.note("%s: first_layer_bed_c=%s START_PRINT %s, M140/M190 temps %s" % (used, want, g.start_print, sorted(set(int(s) for s, _ in g.bed))))
        tested += 1
    ctx.check(tested > 0, "no bed type could be sliced")


@scenario("bed", "abs-plus-pla-which-bed-wins", observe=True)
def sc_bed_mixed(ctx):
    """ABS + PLA on one plate (by object, arrange true; by layer is refused): observe the first_layer_bed_c of each,
    the bed temp used and any warning."""
    pr = ctx.printer("0.4")
    pid, r, _ = ctx.mk("mixbed", pr, ["ABS", "PLA"])
    plates = project_plates(ctx, pid)
    ctx.note("first_layer_bed_c per filament: %s" % (plates[0].get("first_layer_bed_c") if plates else "n/a"))
    ctx.by_object(pid)
    ctx.add_must(pid, ctx.cube(), filament=1)
    ctx.add_must(pid, ctx.cube(), filament=2)
    sr = ctx.slice_ok(pid, arrange=True)
    g = sr.gcode()
    ctx.note("bed codes: %s; START_PRINT: %s; first-layer bed (%s): %s" % (
        sorted(set((int(s), c) for s, c in g.bed)), g.start_print, g.bed_note, g.bed_first()))
    for w in sr.warnings:
        if re.search(r"bed|plate|temperature", w, re.I):
            ctx.note("bed-related warning: " + w[:220])


# --------------------------------------------------------------------------
# [size]  K2 Plus 350 x 350 x 350
# --------------------------------------------------------------------------


@scenario("size", "cube-near-edge")
def sc_size_edge(ctx):
    """A cube at about (330,330): the slice works or a clear conflict is reported."""
    pr = ctx.printer("0.4")
    side, _ = ctx.bed(pr)
    pid, _, _ = ctx.mk("edge", pr, ["PLA"])
    near = side - 20  # 330 on the 350 mm K2 Plus bed
    r = ctx.add(pid, ctx.cube(), position=[near, near])
    if r.is_error:
        ctx.check(r.code == "conflict", "add_model gave [%s], expected a clear conflict: %s" % (r.code, r.short()))
        ctx.note("add_model refused: [%s] %s" % (r.code, r.short(300)))
        return
    sr = ctx.slice(pid)
    if sr.ok:
        g = sr.gcode()  # the finished slice must have produced its G-code
        ctx.note("sliced ok; layers=%s; warnings: %s" % (sr.layers, sr.warnings or "none"))
    else:
        ctx.check(sr.reply.is_error and sr.reply.code == "conflict",
                  "expected a finished slice or a clear conflict, got state=%s [%s] %s" % (sr.state, sr.reply.code, sr.reply.short()))
        ctx.note("slice refused: [%s] %s" % (sr.reply.code, sr.reply.short(300)))


@scenario("size", "tall-prism-340")
def sc_size_tall(ctx):
    """A 20x20x(printable height - 10) prism slices (340 mm on the 350 mm K2 Plus)."""
    pr = ctx.printer("0.4")
    _, height = ctx.bed(pr)
    pid, _, _ = ctx.mk("tall", pr, ["PLA"])
    ctx.add_must(pid, ctx.stl("prism", 20, 20, height - 10))
    sr = ctx.slice_ok(pid)
    g = sr.gcode()
    ctx.note("layers=%s time_s=%s layer_height=%s" % (sr.layers, sr.plate.get("time_s"), g.hnum("layer_height")))


@scenario("size", "three-cubes-by-object-arrange")
def sc_size_three(ctx):
    """Three cubes by object with arrange true: slices, and the centres keep more than the cube width apart."""
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("three", pr, ["PLA"])
    ctx.by_object(pid)
    ctx.add_must(pid, ctx.cube(), copies=3)
    sr = ctx.slice_ok(pid, arrange=True)
    g = sr.gcode()
    c = g.centers
    ctx.check(len(c) == 3, "expected 3 EXCLUDE_OBJECT_DEFINE centres in the G-code, found %d" % len(c))
    if len(c) >= 2:
        gap = g.hnum("extruder_clearance_radius")
        if gap is None:
            gap = g.hnum("extruder_clearance_max_radius")
        if gap is None:
            ctx.note("no extruder_clearance_radius in the header; only non-overlap (edge gap > 0) is required")
        # Real clearance between the cubes' edges (axis-aligned 20 mm squares): Euclidean distance between the
        # squares, 0 when they overlap on both axes.
        def edge_gap(a, b):
            return (max(0.0, abs(a[0] - b[0]) - 20.0) ** 2 + max(0.0, abs(a[1] - b[1]) - 20.0) ** 2) ** 0.5
        d = min(edge_gap(a, b) for i, a in enumerate(c) for b in c[i + 1:])
        need = (gap - 0.5) if gap else 0.0
        ctx.check(d > need if not gap else d >= need,
                  "closest cube edges are %.1f mm apart, expected at least the object gap %s" % (d, "%.1f mm" % gap if gap else "(>0)"))
        ctx.note("closest edge-to-edge clearance %.1f mm (cube 20 mm, slicer object gap %s)" % (d, gap))
    moved = sr.reply.front.get("moved")
    if moved:
        ctx.note("moved: %s" % moved)


@scenario("size", "object-larger-than-bed")
def sc_size_huge(ctx):
    """A cube scaled to about 8/7 of the bed side (400 mm on the 350 mm K2 Plus) exceeds the bed: expect a conflict."""
    pr = ctx.printer("0.4")
    side, _ = ctx.bed(pr)
    pid, _, _ = ctx.mk("huge", pr, ["PLA"])
    r = ctx.add(pid, ctx.cube(), scale=max(2, round(side * 8 / 7 / 20)))
    if r.is_error:
        ctx.check(r.code == "conflict", "add_model gave [%s], expected conflict: %s" % (r.code, r.short()))
        ctx.note("refused: [%s] %s" % (r.code, r.short(300)))
        return
    sr = ctx.slice(pid)
    ctx.check(not sr.ok or bool(sr.warnings), "a 400 mm object was added and sliced with no warning")
    ctx.note("add_model accepted it; slice %s; warnings %s" % ("ok" if sr.ok else "refused [%s]" % sr.reply.code, sr.warnings))


# --------------------------------------------------------------------------
# [step]  STEP files; needs a Python with cadquery (CREALITY_SLICER_MCP_STEP_PYTHON when HOME is not the usual one)
# --------------------------------------------------------------------------

STEP_DATA = os.path.join(os.path.dirname(os.path.abspath(__file__)), "data")
STEP_FILE = os.path.join(STEP_DATA, "assembly.step")
# The file: a block 10x20x30 at the origin, a ball of radius 10 at x 40, a pin of radius 5 and height 20 at y 40.
STEP_SIZE = (55.0, 55.0, 35.0)
# An Arm (a Bracket 40x10x6 and a Pin of radius 3 and height 20 lying at its end) at the origin and once more at
# x 100, turned 90 degrees about z; a third Pin at y 60, turned 30 degrees about x. No occurrence has a name.
STEP_NESTED = os.path.join(STEP_DATA, "nested.step")
STEP_NESTED_SIZE = (100.0, 62.598, 20.321)  # 60 + 3 cos 30, 20 cos 30 + 3


def step_case(ctx, path, scale=1.0, scale_arg=None, want=STEP_SIZE, says=""):
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("step", pr, ["PLA", "PLA"])
    before = open(path, "rb").read()
    r = ctx.add(pid, path, **({"scale": scale_arg} if scale_arg else {}))
    if r.is_error and "Open CASCADE, which comes with" in r.text:
        ctx.skip("no Python with Open CASCADE found; set CREALITY_SLICER_MCP_STEP_PYTHON")
    if r.is_error:
        ctx.die("add_model failed: [%s] %s" % (r.code, r.short()))
    ctx.check(open(path, "rb").read() == before, "the STEP file was changed")
    ctx.check(r.front.get("converted_from") == "step", "the reply does not say converted_from: step")
    added = r.front.get("added") or []
    ctx.check(len(added) == 1, "expected one object, got %d" % len(added))
    size = [float(v) for v in added[0]["size"]] if added else [0, 0, 0]
    ctx.check(all(abs(a - b * scale) <= 0.03 * max(1, scale) for a, b in zip(size, want)),
              "size %s, expected %s times %g" % (size, want, scale))
    ctx.check(says in r.text, "the reply does not say %r: %s" % (says, r.short(600)))
    ctx.check(("before scaling" in r.text) == bool(scale_arg), "the deviation is not stated right: %s" % r.short(300))
    return pid, str(added[0]["id"]) if added else ""


@scenario("step", "assembly-slices-with-true-size")
def sc_step_assembly(ctx):
    """An assembly of three named solids: one object with three parts, its true size, a part gets a filament, it slices."""
    pid, obj = step_case(ctx, STEP_FILE)
    body = ctx.must("get_project", project=pid).text
    for name in ("block", "ball", "pin"):
        ctx.check(name in body, "part %s is not listed" % name)
    ctx.v72_by_layer_skip(2)
    ctx.must("update_settings", project=pid, scope="part", target=obj + "/ball", values={"extruder": 2})
    ctx.must("update_settings", project=pid, values={"enable_support": True})
    sr = ctx.slice_ok(pid)
    g = sr.gcode()
    lh = g.hnum("layer_height") or 0.2
    top = (g.hnum("initial_layer_print_height") or lh) + ((sr.layers or 0) - 1) * lh
    ctx.check(abs(top - STEP_SIZE[2]) <= lh, "%s layers reach %g mm, expected 35" % (sr.layers, top))
    ctx.check(g.tools_used() == [0, 1], "tools used %s, expected T0 and T1 (the ball has filament 2)" % g.tools_used())


@scenario("step", "inch-file-has-its-true-size")
def sc_step_inch(ctx):
    """The same assembly in inches is 25.4 times larger; scaled by 0.1 it fits the bed."""
    text = open(STEP_FILE, encoding="utf-8").read()
    mm = "( LENGTH_UNIT() NAMED_UNIT(*) SI_UNIT(.MILLI.,.METRE.) )"
    if mm not in text:
        ctx.die("the test file has no millimetre unit to replace")
    text = text.replace(mm, "( CONVERSION_BASED_UNIT('INCH',#900001) LENGTH_UNIT() NAMED_UNIT(#900003) )")
    at = text.rindex("ENDSEC;")
    text = (text[:at] + "#900001 = LENGTH_MEASURE_WITH_UNIT(LENGTH_MEASURE(25.4),#900002);\n#900002 = " + mm + ";\n"
            "#900003 = DIMENSIONAL_EXPONENTS(1.,0.,0.,0.,0.,0.,0.);\n" + text[at:])
    path = os.path.join(ctx.tmp, "inch.stp")
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(text)
    step_case(ctx, path, scale=2.54, scale_arg=0.1)


def step_edited(ctx, name, edits, extra=""):
    """A copy of the test assembly with regular expression edits, each of which must match, and more entities."""
    text = open(STEP_FILE, encoding="utf-8").read()
    for pattern, new, count in edits:
        text, n = re.subn(pattern, new, text, count=count)
        if not n:
            ctx.die("the test file has nothing that matches %s" % pattern)
    at = text.rindex("ENDSEC;")
    text = text[:at] + extra + text[at:]
    path = os.path.join(ctx.tmp, name)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(text)
    return path


@scenario("step", "nested-assembly-names-and-places")
def sc_step_nested(ctx):
    """Turned sub-assemblies that use a part several times, occurrences without names: product names, true places."""
    pid, obj = step_case(ctx, STEP_NESTED, want=STEP_NESTED_SIZE)
    body = ctx.must("get_project", project=pid).text
    for name in ("Bracket", "Bracket 2", "Pin", "Pin 2", "Pin 3"):
        ctx.check("| %s |" % name in body, "part %s is not listed" % name)
    ctx.check("NAUO" not in body, "a made-up name is listed")


@scenario("step", "unnamed-solids-are-addressable")
def sc_step_unnamed(ctx):
    """Products named by numbers, occurrences not at all: the parts keep the number as "solid <number>", and a setting
    reaches the right one, also when the number is the id of another part."""
    for name, numbers, target, want in (
            ("same", (7, 7, 7), "solid 7 2", ["solid 7", "solid 7 2", "solid 7 3"]),
            ("ids", (3, 1, 2), "solid 1", ["solid 3", "solid 1", "solid 2"]),
            ("partno", (1002345, 1002346, 1002347), "solid 1002346", ["solid 1002345", "solid 1002346", "solid 1002347"])):
        edits = [(r"PRODUCT\('%s','%s'" % (old, old), "PRODUCT('%d','%d'" % (new, new), 1)
                 for old, new in zip(("asm", "block", "ball", "pin"), (9,) + numbers)]
        edits.append((r"(NEXT_ASSEMBLY_USAGE_OCCURRENCE\('\d+',)'\w+'", r"\1''", 0))
        pid, obj = step_case(ctx, step_edited(ctx, name + ".step", edits))
        ctx.must("update_settings", project=pid, scope="part", target=obj + "/" + target, values={"extruder": 2})
        rows = [l.split(" | ") for l in ctx.must("get_project", project=pid).text.splitlines() if "| solid " in l]
        # The ball is the second part, and the one that was changed.
        ctx.check([(r[3], r[-1].strip()) for r in rows] == list(zip(want, ("-", "2", "-"))), "%s: part rows %s" % (name, rows))


# The block becomes two instances of itself: one in its place, one placed by #900012.
STEP_MAPPED = (r"#40 = ADVANCED_BREP_SHAPE_REPRESENTATION\('',\(#11,#41\),#371\)",
               "#40 = SHAPE_REPRESENTATION('',(#11,#900002,#900003),#371)", 1)
STEP_OPERATOR = """#900000 = SHAPE_REPRESENTATION('',(#11,#41),#371);
#900001 = REPRESENTATION_MAP(#11,#900000);
#900002 = MAPPED_ITEM('',#900001,#11);
#900003 = MAPPED_ITEM('',#900001,#900012);
#900010 = CARTESIAN_POINT('',(-60.,0.,0.));
#900012 = CARTESIAN_TRANSFORMATION_OPERATOR_3D('','',$,#900020,#900021,#900010,%s,$);
#900020 = DIRECTION('',(0.,2.,0.));
#900021 = DIRECTION('',(%s,0.,0.));
"""


@scenario("step", "scaled-or-mirrored-instance-refused")
def sc_step_operator(ctx):
    """An instance that is moved and turned is imported in its place; one that is scaled, mirrored or
    written as a complex entity, which Open CASCADE cannot read, is a clear error."""
    # The block is 10x20 in x and y: turned about z and moved to x -60 it starts at x -70.
    step_case(ctx, step_edited(ctx, "turned.step", [STEP_MAPPED], STEP_OPERATOR % ("$", "-1.")), want=(120.0, 55.0, 35.0))
    pid, _, _ = ctx.mk("operator", ctx.printer("0.4"), ["PLA"])
    turned = STEP_OPERATOR % ("$", "-1.")
    unread = turned.replace("CARTESIAN_TRANSFORMATION_OPERATOR_3D('','',$,#900020,#900021,#900010,$,$)",
                            "( CARTESIAN_TRANSFORMATION_OPERATOR(#900020,#900021,#900010,$) CARTESIAN_TRANSFORMATION_OPERATOR_3D($) "
                            "FUNCTIONALLY_DEFINED_TRANSFORMATION('',$) GEOMETRIC_REPRESENTATION_ITEM() REPRESENTATION_ITEM('') )")
    ctx.check(unread != turned, "the complex entity was not written")
    for name, extra in (("scaled", STEP_OPERATOR % ("2.", "-1.")), ("mirrored", STEP_OPERATOR % ("1.", "1.")), ("complex", unread)):
        r = ctx.add(pid, step_edited(ctx, name + ".step", [STEP_MAPPED], extra))
        ctx.check(r.is_error and r.code == "invalid_input" and "scaled, mirrored" in r.text and "real size" in r.text,
                  "%s: expected invalid_input, got %s %s" % (name, r.code, r.short()))
        ctx.note(r.short(200))


@scenario("step", "complete-parts-are-imported")
def sc_step_harmless(ctx):
    """A body that no part uses and dead references in colours and categories do not stop the import; the reply says so."""
    step_case(ctx, step_edited(ctx, "orphan.step", [(r"DATA;", "DATA;", 1)], "#900010 = MANIFOLD_SOLID_BREP('',#42);\n"),
              says="1 solid body(s) of the STEP file belong to no part")
    for name, pattern in (("style", r"(STYLED_ITEM\('color',\()#\d+"), ("category", r"(PRODUCT_RELATED_PRODUCT_CATEGORY\('part',\$,\()#\d+")):
        step_case(ctx, step_edited(ctx, name + ".step", [(pattern, r"\1#999999", 1)]), says="1 reference(s) in the colours or categories")


@scenario("step", "missing-solid-refused")
def sc_step_missing(ctx):
    """A body whose surfaces are missing is an error, not an import without it: a dead reference, an empty shell."""
    pid, _, _ = ctx.mk("missing", ctx.printer("0.4"), ["PLA"])
    for name, edit in (("reference.step", (r"(MANIFOLD_SOLID_BREP\('',)#\d+", r"\1#999999", 1)),
                       ("shell.step", (r"(CLOSED_SHELL\('',\()[^)]*", r"\1", 1))):
        r = ctx.add(pid, step_edited(ctx, name, [edit]))
        if r.is_error and "Open CASCADE, which comes with" in r.text:
            ctx.skip("no Python with Open CASCADE found; set CREALITY_SLICER_MCP_STEP_PYTHON")
        ctx.check(r.is_error and r.code == "invalid_input" and "damaged or incomplete" in r.text,
                  "%s: expected invalid_input, got %s %s" % (name, r.code, r.short()))
        ctx.note(r.short(200))


@scenario("step", "damaged-file-refused")
def sc_step_damaged(ctx):
    """A STEP file cut in half is a clear error and adds nothing."""
    path = os.path.join(ctx.tmp, "cut.step")
    text = open(STEP_FILE, encoding="utf-8").read()
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(text[:len(text) // 2])
    pid, _, _ = ctx.mk("cut", ctx.printer("0.4"), ["PLA"])
    r = ctx.add(pid, path)
    ctx.check(r.is_error and r.code == "invalid_input", "expected invalid_input, got %s %s" % (r.code, r.short()))
    ctx.note(r.short(200))


# --------------------------------------------------------------------------
# [fans]  observation only
# --------------------------------------------------------------------------

FAN_KEYS = ["additional_cooling_fan_speed", "cool_cds_fan_start_at_height", "fan_min_speed", "fan_max_speed",
            "close_fan_the_first_x_layers", "overhang_fan_speed", "overhang_fan_threshold", "fan_cooling_layer_time",
            "slow_down_layer_time", "auxiliary_fan", "chamber_fan", "activate_air_filtration", "during_print_exhaust_fan_speed"]


@scenario("fans", "abs-vs-pla-fan-keys", observe=True)
def sc_fans(ctx):
    """Header fan keys and M106/M107 counts for ABS and PLA; search_settings for exhaust/air/filter/chamber."""
    pr = ctx.printer("0.4")
    for mat in ("ABS", "PLA"):
        pid, _, _ = ctx.mk("fan-" + mat.lower(), pr, [mat])
        ctx.add_must(pid, ctx.cube())
        sr = ctx.slice_ok(pid)
        g = sr.gcode()
        keys = ["%s=%s" % (k, g.header[k]) for k in FAN_KEYS if k in g.header]
        extra = ["%s=%s" % (k, v) for k, v in g.header.items() if re.search(r"fan|exhaust|air_|filtration", k) and k not in FAN_KEYS][:12]
        ctx.note("%s: M106 on=%d, off/M107=%d; %s" % (mat, g.fan_on, g.fan_off, "; ".join(keys + extra) or "no fan keys in header"))
    if "search_settings" in ctx.run.tools:
        for q in ("exhaust", "air", "filter", "chamber"):
            r = ctx.call("search_settings", query=q, level="all")
            lines = [ln.strip() for ln in r.body.split("\n") if "|" in ln][:8] if r.ok else []
            ctx.note("search_settings '%s': %s" % (q, " || ".join(lines) if lines else ("refused " + r.code if r.is_error else "no rows")))


# --------------------------------------------------------------------------
# [calibration]
# --------------------------------------------------------------------------


def wall_moves(path, purges=None):
    """Extruding moves of a G-code file as dicts: z (layer top), kind (;TYPE:), obj, len, vol (mm3), speed (mm/s),
    temp and pa: the values the last M104/M109 and SET_PRESSURE_ADVANCE set before the move.
    purges, a list, takes the mm3/s of every purge in place before the print."""
    x = y = f = z = 0.0
    kind = obj = temp = pa = None
    rel = False
    area = 3.14159265 * 1.75 ** 2 / 4
    out = []
    with open(path, encoding="utf-8", errors="replace") as fh:
        for ln in fh:
            ln = ln.strip()
            if ln.startswith(";TYPE:"):
                kind = ln[6:]
            elif ln.startswith(";Z:"):
                z = float(ln[3:])
            elif ln.startswith("EXCLUDE_OBJECT_START"):
                obj = ln.split("NAME=")[-1]
            elif ln.startswith("SET_PRESSURE_ADVANCE"):
                pa = float(re.search(r"ADVANCE=([\d.]+)", ln).group(1))
            elif re.match(r"M10[49] ", ln):
                temp = first_num(ln.split("S", 1)[-1])
            elif ln in ("G90", "G91"):
                rel = ln == "G91"
            elif re.match(r"G[0-3] ", ln):
                a = {w[0]: float(w[1:]) for w in ln.split(";")[0].split()[1:] if re.match(r"^[A-Z]-?[\d.]+$", w)}
                nx = a.get("X", 0 if rel else x) + (x if rel else 0)
                ny = a.get("Y", 0 if rel else y) + (y if rel else 0)
                f = a.get("F", f)
                d = ((nx - x) ** 2 + (ny - y) ** 2) ** 0.5
                if ln[1] == "1" and a.get("E", 0) > 0 and d > 0:
                    out.append({"z": z, "kind": kind, "obj": obj, "len": d, "vol": a["E"] * area, "speed": f / 60.0,
                                "temp": temp, "pa": pa})
                elif purges is not None and z == 0 and a.get("E", 0) > 2 and d == 0:
                    purges.append(area * f / 60.0)  # extruding in place: the speed is that of the filament
                x, y = nx, ny
    return out


def calibration(ctx, test, **kw):
    """Make the test for Hyper PLA (or the first PLA preset), slice it and return its bands and moves."""
    ctx.require_tool("create_calibration")
    pr = ctx.printer("0.4")
    r = ctx.call("create_calibration", test=test, filament=ctx.fil(pr, "PLA")["name"], printer=pr, name=ctx.pname(test), **kw)
    pid = r.front.get("project")
    if r.is_error or not pid:
        raise ScenarioFail("create_calibration failed: [%s] %s" % (r.code, r.short(300)))
    ctx.projects.append(pid)
    ctx.run.created.append(pid)
    ctx.run.created_ever.add(pid)
    ready = ctx.must("check_project", project=pid)
    ctx.check(ready.front.get("ready") is True, "check_project: not ready: %s" % ready.short(200))
    sr = ctx.slice_ok(pid)
    g = sr.gcode()
    purges = []
    moves = wall_moves(g.path, purges)
    r.front["purges"] = purges
    r.front["config"] = {k: num_of(v) for k, v in re.findall(r"^; (\w+) = (.*)$", open(g.path, encoding="utf-8", errors="replace").read(), re.M)}
    return r.front["values"], moves, r.front


def num_of(v):
    try:
        return float(v.split(",")[0].strip().rstrip("%"))
    except ValueError:
        return v


def line_area(width, layer):
    """Cross section of a line as the slicer counts it, mm2."""
    return layer * (width - layer * (1 - 3.14159265 / 4))


def in_band(m, b):
    return b["from_z"] + 1e-6 < m["z"] <= b["to_z"] + 1e-6


def check_state(ctx, bands, moves, key):
    """Every object line of a band is printed with the value of that band."""
    for b in bands:
        got = sorted(set(m[key] for m in moves if m["obj"] and m["kind"] and m["kind"] != "Custom" and in_band(m, b)), key=str)
        ctx.check(got == [b["value"]], "%s at %s to %s mm is %s, expected %s" % (key, b["from_z"], b["to_z"], got, b["value"]))
    ctx.note("%s: %d bands, %s to %s" % (key, len(bands), bands[0]["value"], bands[-1]["value"]))


@scenario("calibration", "temperature")
def sc_cal_temperature(ctx):
    """Every line of each block is printed after the M104 of that block."""
    bands, moves, _ = calibration(ctx, "temperature")
    check_state(ctx, bands, moves, "temp")


@scenario("calibration", "pressure-advance")
def sc_cal_pa(ctx):
    """Every line of each band is printed after the SET_PRESSURE_ADVANCE of that band."""
    bands, moves, _ = calibration(ctx, "pressure_advance")
    check_state(ctx, bands, moves, "pa")


@scenario("calibration", "flow")
def sc_cal_flow(ctx):
    """The top surface of each tile extrudes its flow ratio times the cross section of the line."""
    bands, moves, front = calibration(ctx, "flow")
    per = {}
    for b in bands:
        label = b["object"].replace(" ", "_") + "_id_"
        ms = [m for m in moves if m["kind"] == "Top surface" and (m["obj"] or "").startswith(label)]
        ctx.check(bool(ms), "no top surface for %s" % b["object"])
        if ms:
            per[b["value"]] = sum(m["vol"] for m in ms) / sum(m["len"] for m in ms) / b["value"]
    if per:
        spread = max(per.values()) / min(per.values()) - 1
        want = line_area(front["config"]["top_surface_line_width"], front["config"]["layer_height"])
        mean = sum(per.values()) / len(per)
        ctx.check(abs(mean / want - 1) < 0.02, "a flow ratio of 1 extrudes %.4f mm3 per mm, expected %.4f" % (mean, want))
        ctx.check(spread < 0.005, "extrusion per mm does not follow the flow ratio (spread %.2f%%)" % (100 * spread))
        ctx.note("%d tiles, mm3 per mm at ratio 1: %.4f, spread %.3f%%" % (len(per), sum(per.values()) / len(per), 100 * spread))


@scenario("calibration", "max-flow")
def sc_cal_max_flow(ctx):
    """The long walls of each band extrude the stated mm3/s; the purge and the prime line stay slow."""
    bands, moves, front = calibration(ctx, "max_flow")
    for i, b in enumerate(bands):
        ms = [m for m in moves if m["kind"] == "Outer wall" and m["len"] > 50 and in_band(m, b)]
        if i == 0:
            ms = [m for m in ms if m["z"] > 0.35]  # the first layer has its own speed
        got = sorted(set(round(m["vol"] / m["len"] * m["speed"], 1) for m in ms))
        ctx.check(bool(got) and all(abs(v - b["value"]) <= 0.15 for v in got),
                  "flow at %s to %s mm is %s mm3/s, expected %s" % (b["from_z"], b["to_z"], got, b["value"]))
    most = min(bands[0]["value"], front["preset_value"])
    first = [m["vol"] / m["len"] * m["speed"] for m in moves if m["obj"] and m["kind"] != "Custom" and 0 < m["z"] <= front["config"]["layer_height"] + 0.01 and m["len"] > 1]
    ctx.check(bool(first) and max(first) <= most * 1.02 + 0.05, "the first layer extrudes %.2f mm3/s, above %s" % (max(first or [0]), most))
    purges = front["purges"]
    ctx.check(bool(purges) and max(purges) <= front["preset_value"] * 1.01 + 0.05, "the purge runs at %s mm3/s, the preset has %s" % (purges, front["preset_value"]))
    pre = [m["vol"] / m["len"] * m["speed"] for m in moves if m["z"] == 0]
    ctx.check(bool(pre), "no prime line found before the first layer")
    if pre:
        ctx.check(max(pre) <= front["preset_value"] + 0.1, "the prime line runs at %.1f mm3/s, above the preset's %s" % (max(pre), front["preset_value"]))
        ctx.note("prime line up to %.1f mm3/s, purge up to %.1f, first layer up to %.1f" % (max(pre), max(purges or [0]), max(first or [0])))
    ctx.note("%d bands, %s to %s mm3/s" % (len(bands), bands[0]["value"], bands[-1]["value"]))


@scenario("calibration", "results")
def sc_cal_results(ctx):
    """Results of earlier tests hold for the whole print of the next one."""
    found = {"nozzle_temperature": 215, "filament_flow_ratio": 0.90, "filament_max_volumetric_speed": 14}
    bands, moves, front = calibration(ctx, "pressure_advance", results=found, start=0.02, end=0.06, step=0.01)
    check_state(ctx, bands, moves, "pa")
    temps = sorted(set(m["temp"] for m in moves if m["obj"] and m["kind"] != "Custom"))
    ctx.check(temps == [215], "the print runs at %s C, expected 215" % temps)
    c = front["config"]
    ctx.check(c["filament_max_volumetric_speed"] == 14, "the flow limit is %s, expected 14" % c["filament_max_volumetric_speed"])
    walls = [m for m in moves if m["obj"] and m["kind"] == "Outer wall" and m["len"] > 50 and m["z"] > c["layer_height"] + 0.01]
    want = 0.90 * line_area(c["outer_wall_line_width"], c["layer_height"])
    got = sum(m["vol"] for m in walls) / max(sum(m["len"] for m in walls), 1e-9)
    ctx.check(abs(got / want - 1) < 0.02, "the walls extrude %.4f mm3 per mm, expected %.4f" % (got, want))


# --------------------------------------------------------------------------
# [failure]
# --------------------------------------------------------------------------


@scenario("failure", "by-object-collision")
def sc_fail_collision(ctx):
    """Two cubes 10 mm apart printed by object, no arrange: slicer_error OBJECT_COLLISION_IN_SEQ_PRINT (-63)."""
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("collide", pr, ["PLA"])
    ctx.by_object(pid)
    ctx.add_must(pid, ctx.cube(), position=[100, 175])
    ctx.add_must(pid, ctx.cube(), position=[130, 175])
    sr = ctx.slice(pid)
    if sr.ok:
        ctx.check(False, "the slice finished although the objects are 10 mm apart by object")
        return
    rp = sr.reply
    ctx.check(rp.code == "slicer_error", "code is %r, expected slicer_error" % rp.code)
    name, code = rp.field("exit_name"), rp.field("exit_code")
    ctx.check(name is not None and str(name) == "OBJECT_COLLISION_IN_SEQ_PRINT",
              "structured field exit_name is %r, expected OBJECT_COLLISION_IN_SEQ_PRINT" % (name,))
    ctx.check(code is not None and first_num(code) == -63, "structured field exit_code is %r, expected -63" % (code,))
    ctx.note(sr.reply.short(300))


@scenario("failure", "slice-without-objects")
def sc_fail_empty(ctx):
    """Slicing a project with no objects is invalid_input."""
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("empty", pr, ["PLA"])
    sr = ctx.slice(pid)
    ctx.check(sr.reply.is_error and sr.reply.code == "invalid_input",
              "expected invalid_input, got %s" % ("error " + sr.reply.code if sr.reply.is_error else "a slice"))
    ctx.note(sr.reply.short(240))


@scenario("failure", "bad-override-and-bad-setting-value")
def sc_fail_override(ctx):
    """A bad value in slice overrides and in update_settings is invalid_input."""
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("badov", pr, ["PLA"])
    ctx.add_must(pid, ctx.cube())
    sr = ctx.slice(pid, overrides={"layer_height": "banana"})
    ctx.check(sr.reply.is_error and sr.reply.code == "invalid_input",
              "slice override: expected invalid_input, got %s" % ("error " + sr.reply.code if sr.reply.is_error else "a slice"))
    r = ctx.call("update_settings", project=pid, scope="project", values={"layer_height": "banana"})
    ctx.check(r.is_error and r.code == "invalid_input",
              "update_settings: expected invalid_input, got %s" % ("error " + r.code if r.is_error else "success"))
    r = ctx.call("update_settings", project=pid, scope="project", values={"acc_no_such_key": 1})
    ctx.note("unknown key via update_settings: %s" % ("[%s] %s" % (r.code, r.short(160)) if r.is_error else "accepted"))


@scenario("failure", "cancel-background-slice", observe=True)
def sc_fail_cancel(ctx):
    """Start a heavy background slice and cancel it through get_slice_status (the product's own job; no GUI involved)."""
    ctx.require_tool("get_slice_status")
    pr = ctx.printer("0.4")
    pid, _, _ = ctx.mk("cancel", pr, ["PLA"])
    ctx.add_must(pid, ctx.stl("big", 200, 200, 200))
    r = ctx.call("slice_project", project=pid, background=True)
    if r.is_error:
        raise ScenarioFail("background slice not started: [%s] %s" % (r.code, r.short()))
    job = r.front.get("job_id")
    ctx.last_job = job
    if not job:
        raise ScenarioFail("no job_id in the background slice reply")
    c = ctx.call("get_slice_status", job_id=job, cancel=True)
    ctx.note("cancel reply: %s" % (("[%s] " % c.code if c.is_error else "") + c.short(200)))
    time.sleep(2)
    s = ctx.call("get_slice_status", job_id=job)
    state = s.front.get("state") or ("error " + s.code if s.is_error else "?")
    ctx.note("state after cancel: %s; text mentions cancelled: %s" % (state, bool(re.search(r"cancel", s.text, re.I))))
    ctx.last_job = None


@scenario("failure", "model-too-tall-for-350", observe=True)
def sc_fail_tall(ctx):
    """A cube scaled to 400 mm tall only: observe whether add_model or the slice refuses it."""
    pr = ctx.printer("0.4")
    _, height = ctx.bed(pr)
    pid, _, _ = ctx.mk("toohigh", pr, ["PLA"])
    r = ctx.add(pid, ctx.cube(), scale=[1, 1, max(2, round(height * 8 / 7 / 20))])
    if r.is_error:
        ctx.note("add_model refused: [%s] %s" % (r.code, r.short(300)))
        return
    ctx.note("add_model accepted the 400 mm tall object; %s" % warn_text(r))
    sr = ctx.slice(pid)
    ctx.note("slice %s: %s" % ("finished" if sr.ok else "[%s %s %s]" % (sr.reply.code, sr.reply.field("exit_name"), sr.reply.field("exit_code")),
                               sr.reply.short(300) if not sr.ok else sr.warnings))


# --------------------------------------------------------------------------
# Runner
# --------------------------------------------------------------------------


def ensure_client(run):
    """Return a live client; when the server process died, close it and start a fresh one (our own binary only)."""
    c = run.client
    if c is not None and c.alive():
        return c
    if c is not None:
        try:
            c.close()
        except Exception:
            pass
        run.client = None  # the old client is closed; a failed respawn must not leave it looking usable
    run.client = Client(run.args.bin)  # Client() stops its own child itself when initialize fails
    if run.disc is not None:
        run.disc.c = run.client
    run.restarts += 1
    return run.client


def _safe_call(run, name, args, timeout):
    """Call a tool for cleanup: restart a dead server once; returns a Reply or None."""
    for _ in range(2):
        try:
            return ensure_client(run).call(name, args, timeout)
        except (ServerDied, ScenarioTimeout):
            if run.client is not None and run.client.alive():
                return None  # alive but silent: do not pile up
        except Exception:
            return None
    return None


def parse_jobs(text):
    """Rows 'job | project | state | elapsed' of the get_slice_status list."""
    out = []
    for ln in text.split("\n"):
        cells = [c.strip() for c in ln.split("|")]
        if len(cells) >= 3 and cells[0].startswith("slice-"):
            out.append({"job": cells[0], "project": cells[1], "state": cells[2]})
    return out


def cancel_jobs_for(run, ids):
    """Cancel every running slice job whose project is one of ids (job ids need not be known), then wait briefly
    until none of them runs. Only the product's own jobs; never a process."""
    ids = set(ids)
    if not ids or "get_slice_status" not in run.tools:
        return
    for _ in range(3):
        r = _safe_call(run, "get_slice_status", {}, 30)
        if r is None or r.is_error:
            return
        mine = [j for j in parse_jobs(r.text) if j["project"] in ids and j["state"] == "running"]
        if not mine:
            return
        for j in mine:
            _safe_call(run, "get_slice_status", {"job_id": j["job"], "cancel": True}, 30)
        end = time.time() + 15
        while time.time() < end:
            time.sleep(1)
            r = _safe_call(run, "get_slice_status", {}, 30)
            if r is None or r.is_error:
                return
            if not [j for j in parse_jobs(r.text) if j["project"] in ids and j["state"] == "running"]:
                return


def delete_project(run, pid):
    """Delete one project this run created (never any other id). Cancels its job first; retries a 'being sliced' conflict."""
    if pid not in run.created_ever:
        return False
    for attempt in range(3):
        if attempt:
            cancel_jobs_for(run, [pid])
            time.sleep(3)
        r = _safe_call(run, "delete_project", {"project": pid, "confirm": pid}, 60)
        if r is None:
            time.sleep(2)
            continue
        if r.ok or r.code == "not_found":
            return True
    return False


def recover_unknown(run):
    """Creates whose reply carried no id: find the project by its EXACT name in list_projects (id | name | ...)
    and record the id, so it is deleted like any other. Nothing is matched by prefix."""
    if not run.unknown_names:
        return
    found = {}
    for page in range(1, 20):
        r = _safe_call(run, "list_projects", {"page": page}, 30)
        if r is None or r.is_error:
            break
        for ln in r.text.split("\n"):
            cells = [c.strip() for c in ln.split("|")]
            if len(cells) >= 2 and cells[1] in run.unknown_names and cells[0]:
                found[cells[1]] = cells[0]
        m = re.search(r"page\s+(\d+)\s+of\s+(\d+)", r.text)
        if not m or int(m.group(1)) >= int(m.group(2)):
            break
    for name, pid in found.items():
        run.created_ever.add(pid)
        run.created.append(pid)
        run.recovered.append(pid)
        run.unknown_names.remove(name)


def cleanup_scenario(run, ctx):
    """Always-run cleanup of one scenario: cancel its jobs, delete its projects, on a fresh client if needed."""
    try:
        cancel_jobs_for(run, ctx.projects)
        recover_unknown(run)
        for pid in list(ctx.projects) + [p for p in run.recovered if p not in ctx.projects]:
            if delete_project(run, pid):
                run.created = [p for p in run.created if p != pid]
                run.recovered = [p for p in run.recovered if p != pid]
    except Exception as e:  # cleanup must never stop the run; final_cleanup retries
        print("    cleanup problem: %r" % (e,))


def run_scenario(run, scen):
    ctx = None
    t0 = time.time()
    status = "PASS"
    try:
        ensure_client(run)
    except Exception as e:
        return {"group": scen["group"], "name": scen["name"], "status": "FAIL",
                "notes": "FAILED: cannot (re)start the MCP server: %r" % (e,), "seconds": 0.0}
    ctx = Ctx(run, scen)
    try:
        try:
            scen["fn"](ctx)
            if ctx.fails:
                status = "FAIL"
            elif scen["observe"]:
                status = "OBSERVE"
        except Skip as e:
            status = "FAIL" if ctx.fails else "SKIP"   # an earlier failed check is never hidden by a later skip
            ctx.notes.insert(0, ("skipped after a failed check: " if ctx.fails else "") + str(e))
        except HarnessError as e:
            status = "FAIL" if ctx.fails else "ERROR"
            ctx.notes.insert(0, "HARNESS ERROR: %s" % e)
        except ScenarioFail as e:
            status = "FAIL"
            ctx.fails.append(str(e))
        except ScenarioTimeout as e:
            status = "FAIL"
            ctx.fails.append("timeout: %s" % e)
        except ServerDied as e:
            status = "FAIL"
            ctx.fails.append("server died: %s (a fresh server is started for the next scenario)" % e)
        except KeyboardInterrupt:
            ctx.fails.append("interrupted")
            raise
        except Exception as e:  # a harness bug must not stop the run
            status = "FAIL"
            ctx.fails.append("harness error: %r" % (e,))
        if ctx.fails:
            status = "FAIL"
    finally:
        # Cancel any running job of this scenario's projects (job id known or not), then delete; also after
        # Ctrl-C, SIGTERM, a timeout or a dead server (a fresh client is started for the deletes).
        cleanup_scenario(run, ctx)
        shutil.rmtree(ctx.tmp, ignore_errors=True)
    parts = ["FAILED: " + "; ".join(ctx.fails)] if ctx.fails else []
    parts += ctx.notes
    notes = " || ".join(parts)
    return {"group": scen["group"], "name": scen["name"], "status": status, "notes": notes,
            "seconds": round(time.time() - t0, 1)}


class shield_signals:
    """Ignore SIGINT and SIGTERM inside the block and restore the old handlers afterwards, so a second Ctrl-C or
    SIGTERM cannot skip the remaining cleanup deletes (every call there is time-bounded). Main thread only; elsewhere
    (signal.signal raises ValueError) it does nothing."""
    SIGS = (signal.SIGINT, signal.SIGTERM)

    def __enter__(self):
        self.old = {}
        for sg in self.SIGS:
            try:
                self.old[sg] = signal.signal(sg, signal.SIG_IGN)
            except (ValueError, OSError):
                pass
        return self

    def __exit__(self, *exc):
        for sg, h in self.old.items():
            try:
                signal.signal(sg, signal.SIG_DFL if h is None else h)
            except (ValueError, OSError):
                pass
        return False


def final_cleanup(run):
    """Delete every project this run created (also after Ctrl-C or a server crash). Never touches others.
    Shielded from SIGINT/SIGTERM while it runs (see shield_signals)."""
    with shield_signals():
        _final_cleanup(run)


def _final_cleanup(run):
    if not run.created and not run.unknown_names:
        return
    cancel_jobs_for(run, list(run.created))
    recover_unknown(run)
    cancel_jobs_for(run, list(run.created))
    left = []
    for pid in list(run.created):
        if not delete_project(run, pid):
            left.append(pid)
    if left:
        print("WARNING: could not delete these acc- projects: %s (delete them with delete_project, confirm = id)" % ", ".join(left))
    if run.unknown_names:
        print("WARNING: could not find the id of these created projects: %s" % ", ".join(run.unknown_names))


def default_bin():
    name = "creality-slicer-mcp" + (".exe" if os.name == "nt" else "")
    return os.path.expanduser(os.path.join("~", ".creality-slicer-mcp", "bin", name))


def parse_args():
    ap = argparse.ArgumentParser(description="Acceptance harness for creality-slicer-mcp (slices for real).")
    ap.add_argument("--bin", default=os.environ.get("CSS_BIN") or default_bin())
    ap.add_argument("--only", help="run scenarios whose group or id contains this text")
    ap.add_argument("--list", action="store_true", help="list scenarios and exit (starts nothing)")
    ap.add_argument("--selftest", action="store_true", help="check the harness's argument plumbing with a fake client (starts nothing)")
    ap.add_argument("--keep-gcode", metavar="DIR", help="copy each scenario's G-code here")
    ap.add_argument("--report", default=None,
                    help="JSON report path (default: acceptance-report.json in the system temp dir, %s)" % tempfile.gettempdir())
    ap.add_argument("--printer-family", default=PRINTER_FAMILY,
                    help="printer preset family; presets are '<family> <nozzle> nozzle' (default: %(default)s)")
    ap.add_argument("--abs-catalog", default=ABS_CATALOG,
                    help="catalog (filament_id) of the ABS spool used by the CFS scenarios (default: %(default)s, Hyper ABS)")
    ap.add_argument("--pla-catalog", default=PLA_CATALOG,
                    help="catalog (filament_id) of the PLA spool used by the CFS scenarios (default: %(default)s, Generic PLA)")
    return ap.parse_args()


def apply_catalogs(args):
    """--abs-catalog / --pla-catalog replace the module defaults every scenario reads."""
    global ABS_CATALOG, PLA_CATALOG
    ABS_CATALOG = str(args.abs_catalog)
    PLA_CATALOG = str(args.pla_catalog)


def selected(args):
    out = []
    for s in SCENARIOS:
        if args.only:
            o = args.only.lower()
            if o != s["group"] and o not in s["id"].lower():
                continue
        out.append(s)
    return out


def exit_decision(results, code=0):
    """(exit code, reason). A prior non-zero code (interrupt, server problem) wins. Exit 0 needs a PASS and no FAIL/ERROR."""
    n = lambda st: sum(1 for r in results if r["status"] == st)
    if code:
        return code, "run aborted early (exit %d): interrupted or server problem" % code
    if n("ERROR"):
        return 2, "HARNESS ERROR: %d scenario(s) hit a missing hard prerequisite (see ERROR rows); not a pass" % n("ERROR")
    if n("FAIL"):
        return 1, "%d scenario(s) FAILED" % n("FAIL")
    if not n("PASS"):
        return 1, "no scenario PASSED (all skipped or observe-only); nothing was verified"
    warn = ""
    if n("SKIP") > n("PASS"):
        warn = "; WARNING: %d scenario(s) were SKIPPED but only %d PASSED, so much of the suite was not verified" % (n("SKIP"), n("PASS"))
    return 0, "%d PASS, no FAIL, no ERROR%s" % (n("PASS"), warn)


def print_table(results):
    w = max([len(r["group"] + "/" + r["name"]) for r in results] + [8])
    print("\n%-*s  %-7s %7s  notes" % (w, "scenario", "result", "secs"))
    for r in results:
        note = r["notes"].replace("\n", " ")
        print("%-*s  %-7s %7.1f  %s" % (w, r["group"] + "/" + r["name"], r["status"], r["seconds"], note[:200] + (" ..." if len(note) > 200 else "")))
    counts = {}
    for r in results:
        counts[r["status"]] = counts.get(r["status"], 0) + 1
    print("\nSummary: " + ", ".join("%s %d" % (k, counts.get(k, 0)) for k in ("PASS", "FAIL", "ERROR", "OBSERVE", "SKIP")))


# --------------------------------------------------------------------------
# --selftest: argument plumbing and cleanup logic against a fake client (no server, no slicer, no sockets)
# --------------------------------------------------------------------------


class FakeClient:
    def __init__(self):
        self.calls = []          # (tool, args, timeout)
        self.jobs_running = True
        self.delete_conflicts = 1

    def alive(self):
        return True

    def close(self):
        pass

    def call(self, name, args, timeout=CALL_TIMEOUT):
        self.calls.append((name, dict(args), timeout))
        if name == "slice_project":
            return Reply(False, "---\nstate: finished\nplates: []\n---\nok")
        if name == "get_slice_status" and not args.get("job_id"):
            state = "running" if self.jobs_running else "cancelled"
            return Reply(False, "---\njobs: 2\n---\n2 slice job(s)\nslice-aaaa1111 | acc-mine | %s | 3s\nslice-bbbb2222 | other-proj | running | 9s" % state)
        if name == "get_slice_status" and args.get("cancel"):
            self.jobs_running = False
            return Reply(False, "---\njob_id: %s\nstate: cancelled\n---\ncancelled" % args["job_id"])
        if name == "delete_project":
            if self.delete_conflicts > 0:
                self.delete_conflicts -= 1
                return Reply(True, "---\nerror:\n  code: conflict\n  message: project is being sliced (job x)\n---\n")
            return Reply(False, "---\nproject: %s\n---\ndeleted" % args["project"])
        return Reply(False, "---\n---\nok")


def selftest():
    import ast
    bad = []

    def expect(cond, msg):
        print("  %-4s %s" % ("ok" if cond else "FAIL", msg))
        if not cond:
            bad.append(msg)

    print("selftest (fake client; nothing is started)")
    run = Run(argparse.Namespace(keep_gcode=None, bin="unused", printer_family=PRINTER_FAMILY))
    fake = FakeClient()
    run.client = fake
    run.tools = {"get_slice_status": [], "slice_project": []}
    try:
        ctx = Ctx(run, {"id": "self/test", "group": "self", "name": "test", "fn": None, "observe": False, "timeout": 900})
        # 1. slice(): the tool's own wait/timeout and the harness timeout stay apart
        ctx.slice("acc-p1")
        name, args, tmo = fake.calls[-1]
        expect(name == "slice_project" and isinstance(args.get("timeout"), int) and isinstance(args.get("wait"), int),
               "slice_project gets its own integer timeout and wait: %s" % args)
        expect(abs(tmo - (args["wait"] + 60)) < 1.0 or tmo <= args["wait"] + 60, "harness timeout is separate: %.0f" % tmo)
        ctx.slice("acc-p1", wait=5, timeout=77, background=True, arrange=True)
        _, args, _ = fake.calls[-1]
        expect(args.get("wait") == 5 and args.get("timeout") == 77 and args.get("background") is True and args.get("project") == "acc-p1",
               "explicit slice arguments pass through unchanged: %s" % args)
        # 2. names that used to collide are plain tool arguments now
        ctx.call("some_tool", _t=11, timeout=7, tool="t", self=1, project="p")
        _, args, tmo = fake.calls[-1]
        expect(args == {"timeout": 7, "tool": "t", "self": 1, "project": "p"} and tmo == 11,
               "ctx.call keeps timeout/tool/self as tool arguments and _t as the harness timeout")
        ctx.must("some_tool", timeout=3, tool="x")
        _, args, _ = fake.calls[-1]
        expect(args == {"timeout": 3, "tool": "x"}, "ctx.must passes timeout/tool through")
        # 3. audit every call site of ctx.call/ctx.must/self.call/self.must in this file
        src = open(os.path.abspath(__file__), encoding="utf-8").read()
        sites = 0
        for n in ast.walk(ast.parse(src)):
            if isinstance(n, ast.Call) and isinstance(n.func, ast.Attribute) and n.func.attr in ("call", "must") \
                    and isinstance(n.func.value, ast.Name) and n.func.value.id in ("ctx", "self"):
                if not n.args or not isinstance(n.args[0], ast.Constant):
                    continue
                sites += 1
                tool = n.args[0].value
                for kw in n.keywords:
                    if kw.arg is None:
                        continue
                    if kw.arg in ("_t", "_tool"):
                        if kw.arg == "_tool" or tool in NEEDED and "_t" in NEEDED[tool]:
                            bad.append("call site line %d misuses %s" % (n.lineno, kw.arg))
                    elif tool in NEEDED and kw.arg not in NEEDED[tool] and kw.arg not in ("include_screenshot", "level", "preview", "plate"):
                        print("  note line %d: %s argument %r is not in NEEDED" % (n.lineno, tool, kw.arg))
        expect(sites > 0 and not [b for b in bad if "call site" in b], "audited %d literal ctx.call/ctx.must sites" % sites)
        # 4. cleanup: cancels only this scenario's running job (job id unknown), then deletes with one conflict retry
        run.created_ever.add("acc-mine")
        run.created.append("acc-mine")
        fake.calls.clear()
        orig_sleep = time.sleep
        time.sleep = lambda _x: None
        try:
            ok = delete_project(run, "acc-mine")
            refused = delete_project(run, "someone-elses-project")
        finally:
            time.sleep = orig_sleep
        cancels = [c for c in fake.calls if c[0] == "get_slice_status" and c[1].get("cancel")]
        dels = [c for c in fake.calls if c[0] == "delete_project"]
        expect(ok and len(dels) == 2 and all(c[1] == {"project": "acc-mine", "confirm": "acc-mine"} for c in dels),
               "delete retried once after a 'being sliced' conflict, confirm = id")
        expect(len(cancels) == 1 and cancels[0][1]["job_id"] == "slice-aaaa1111", "only the job of our own project was cancelled: %s" % cancels)
        expect(refused is False and not any(c[1].get("project") == "someone-elses-project" for c in fake.calls),
               "an id that was not recorded from a create reply is never deleted")
        # 5. structured error fields
        rp = Reply(True, "---\nerror:\n  code: slicer_error\n  message: x\n  fields:\n    exit_code: -63\n    exit_name: OBJECT_COLLISION_IN_SEQ_PRINT\n---\n")
        expect(rp.field("exit_code") == -63 and rp.field("exit_name") == "OBJECT_COLLISION_IN_SEQ_PRINT", "Reply.field reads error.fields")
        # 6. pagination: printer 'any', page 1 of 2 and 2 of 2, the K2 Plus 0.4 preset is on page 2
        class PagedClient(FakeClient):
            def call(self, name, args, timeout=CALL_TIMEOUT):
                self.calls.append((name, dict(args), timeout))
                if name != "list_presets":
                    return Reply(False, "---\n---\nok")
                if args.get("printer") != "any":
                    return Reply(False, "---\ntype: printer\npage: 1\ntotal_pages: 1\n---\nCreality K2 0.4 nozzle | system | 0.4 | 260x260")
                if args.get("page") == 1:
                    return Reply(False, "---\ntype: printer\npage: 1\ntotal_pages: 2\n---\nCreality K2 0.4 nozzle | system | 0.4 | 260x260\nCreality K2 0.6 nozzle | system | 0.6 | 260x260\n")
                return Reply(False, "---\ntype: printer\npage: 2\ntotal_pages: 2\n---\nCreality K2 Plus 0.4 nozzle | system | 0.4 | 350x350\n")
        pc = PagedClient()
        disc = Disc(pc)
        names = disc.printers()
        expect("Creality K2 Plus 0.4 nozzle" in names and "Creality K2 0.4 nozzle" in names and len(pc.calls) == 2,
               "paginated list_presets (printer 'any', 2 pages) finds the K2 Plus 0.4 preset: %s" % names)
        expect(all(c[1].get("printer") == "any" for c in pc.calls), "printer lookup passes printer='any'")
        # 7. a missing printer preset is a HARNESS ERROR (exit 2), not a quiet skip
        class NoPlusClient(FakeClient):
            def call(self, name, args, timeout=CALL_TIMEOUT):
                if name == "list_presets":
                    return Reply(False, "---\npage: 1\ntotal_pages: 1\n---\nCreality K2 0.4 nozzle | system | 0.4 | 260x260\n")
                return super().call(name, args, timeout)
        run.client = NoPlusClient()
        run.disc = Disc(run.client)
        res = run_scenario(run, {"id": "self/missing", "group": "self", "name": "missing", "observe": False, "timeout": 60,
                                 "fn": lambda c: c.printer("0.4")})
        expect(res["status"] == "ERROR" and "HARNESS ERROR" in res["notes"], "missing printer preset gives status ERROR: %s %s" % (res["status"], res["notes"]))
        expect(exit_decision([res])[0] == 2, "ERROR result gives exit code 2")
        expect(exit_decision([{"status": "SKIP"}])[0] == 1 and exit_decision([{"status": "PASS"}, {"status": "SKIP"}])[0] == 0
               and exit_decision([{"status": "PASS"}, {"status": "FAIL"}])[0] == 1, "exit 0 needs a PASS and no FAIL")
        ec, er = exit_decision([{"status": "PASS"}], 130)
        expect(ec == 130 and "aborted" in er, "a prior non-zero code wins in exit_decision: %s %s" % (ec, er))
        ec, er = exit_decision([{"status": "PASS"}, {"status": "SKIP"}, {"status": "SKIP"}])
        expect(ec == 0 and "WARNING" in er, "skips outnumbering passes still exit 0 but warn: %s %s" % (ec, er))
        # a failed check followed by a Skip or a HarnessError is never hidden
        def _fail_then_skip(c):
            c.check(False, "a hard check broke")
            c.skip("a later optional precondition is missing")
        def _fail_then_harness(c):
            c.check(False, "a hard check broke")
            raise HarnessError("later prerequisite missing")
        for fn_, label in ((_fail_then_skip, "Skip"), (_fail_then_harness, "HarnessError")):
            res2 = run_scenario(run, {"id": "self/fs", "group": "self", "name": "fs", "observe": False, "timeout": 60, "fn": fn_})
            expect(res2["status"] == "FAIL" and "a hard check broke" in res2["notes"] and exit_decision([res2])[0] == 1,
                   "ctx.fails then %s ends FAIL (exit 1): %s" % (label, res2["status"]))
        # a missing optional create_project argument skips (with a reason), never a confusing FAIL
        run.tools["create_project"] = ["name", "printer"]
        res3 = run_scenario(run, {"id": "self/arg", "group": "self", "name": "arg", "observe": False, "timeout": 60,
                                  "fn": lambda c: c.mk_raw("x", printer="p", spools=[])})
        expect(res3["status"] == "SKIP" and "spools" in res3["notes"], "missing spools argument skips: %s %s" % (res3["status"], res3["notes"]))
        del run.tools["create_project"]
        # 8. K2 / K2 Plus temperatures are START_PRINT macro fields; M140 S0 is a reset
        tmpd = tempfile.mkdtemp(prefix="acc-selftest-")
        try:
            def gc(name, text):
                fp = os.path.join(tmpd, name)
                with open(fp, "w", encoding="utf-8") as fh:
                    fh.write(text)
                return Gcode(fp)
            g1 = gc("pla.gcode", "; nozzle_diameter = 0.4\nM141 S35;set chamber_temperature\nM140 S0\nM104 S0 \n"
                                 "START_PRINT EXTRUDER_TEMP=220 BED_TEMP=50\nT0\nM104 S240\n;LAYER_CHANGE\nM104 S220\n")
            expect(g1.bed_first() == 50 and g1.bed_note == "from START_PRINT BED_TEMP",
                   "bed_first reads START_PRINT BED_TEMP=50 after M140 S0: %s (%s)" % (g1.bed_first(), g1.bed_note))
            expect(g1.start_field("EXTRUDER_TEMP") == 220 and g1.start_print == [{"EXTRUDER_TEMP": 220.0, "BED_TEMP": 50.0}],
                   "START_PRINT fields parsed: %s" % g1.start_print)
            expect(g1.nozzle_by_tool() == {0: {240.0, 220.0}}, "nozzle by tool ignores the M104 S0 reset: %s" % g1.nozzle_by_tool())
            g2 = gc("abspla.gcode", "M141 S50;set chamber_temperature\nM140 S0\nM104 S0 \nSTART_PRINT EXTRUDER_TEMP=260 BED_TEMP=80\n"
                                    "M104 S280\nT0\nM104 S260\n;LAYER_CHANGE\nM104 S280\nT1\nM104 S240\nM104 S220\n"
                                    "M140 S50 ; set bed temperature\nM104 S220 ; set nozzle temperature\nM141 S0;set chamber_temperature\n")
            expect(g2.bed_first() == 80, "by-object ABS+PLA: first-layer bed is the START_PRINT 80, not the later M140 S50: %s" % g2.bed_first())
            nt = g2.nozzle_by_tool()
            expect(nt.get(0) == {260.0, 280.0} and nt.get(1) == {220.0, 240.0} and g2.tools_used() == [0, 1],
                   "by-object ABS+PLA per-tool nozzle temps T0 [260,280] T1 [220,240]: %s" % {k: sorted(v) for k, v in nt.items()})
            expect(expected_layers(0.08, 2, True) == (500, 2) and expected_layers(0.08, 2, False) == (250, 1)
                   and expected_layers(0.2, 1, True) == (100, 1),
                   "expected layers: by object sums over objects, by layer does not")
            class _Ctx:
                def __init__(self):
                    self.res = []
                    self.msgs = []
                def check(self, c, m):
                    self.res.append(bool(c))
                    if not c:
                        self.msgs.append(m)
                def note(self, m):
                    self.msgs.append("note: " + m)
            class _Sr:
                def __init__(self, layers):
                    self.layers = layers
            def layered(name, n, lh="0.08"):
                return gc(name, "; layer_height = %s\n" % lh + "".join(";LAYER_CHANGE\nG1 X1\n" for _ in range(n)))
            cx = _Ctx()
            check_layers(cx, _Sr(498), layered("lh.gcode", 498), objects=2, by_object=True)
            check_layers(cx, _Sr(498), layered("lh2.gcode", 498))
            expect(cx.res == [True, True, False, False], "layer check: 498 passes 2 objects by object, fails by layer (G-code and reply): %s" % cx.res)
            # missing layer data FAILS instead of being skipped
            cx = _Ctx()
            check_layers(cx, _Sr(None), gc("nolayers.gcode", "; layer_height = 0.2\nG1 X1\n"))
            expect(cx.res.count(False) == 1 and any("no layer markers" in m for m in cx.msgs), "G-code without layer markers fails the layer check: %s" % cx.msgs)
            cx = _Ctx()
            check_layers(cx, _Sr(100), gc("nolh.gcode", ";LAYER_CHANGE\n"))
            expect(cx.res == [False], "missing header layer_height fails the layer check")
            cx = _Ctx()
            check_layers(cx, _Sr(None), layered("noreply.gcode", 100, "0.2"))
            expect(cx.res == [True] and any("no plate layer count" in m for m in cx.msgs), "missing reply layers is noted, the G-code count still checked: %s" % cx.msgs)
            # preset temperature: the G-code is compared with the PRESET, never with its own header
            gt = gc("temp.gcode", "; nozzle_temperature = 220\nSTART_PRINT EXTRUDER_TEMP=220 BED_TEMP=60\nM104 S220\n")
            cx = _Ctx()
            check_nozzle_temp(cx, gt, {"temp": 260.0}, "ABS")
            expect(cx.res == [False], "ABS preset 260 with 220 in the G-code and header fails: %s" % cx.msgs)
            cx = _Ctx()
            check_nozzle_temp(cx, gt, {"temp": 220.0}, "PLA")
            expect(cx.res == [True], "PLA preset 220 matching the G-code passes")
            cx = _Ctx()
            check_nozzle_temp(cx, gt, {"temp": None}, "PLA")
            expect(cx.res == [False] and any("could not be determined" in m for m in cx.msgs), "an unknown preset temperature fails, not skips: %s" % cx.msgs)
            # per-tool temperatures: T0 = first filament preset, T1 = second (header array by tool; M109 by ACTIVE tool)
            gp = gc("tools.gcode", "; nozzle_temperature = 260,220\nSTART_PRINT EXTRUDER_TEMP=260 BED_TEMP=80\nM104 S280\nT0\nM104 S260\nM109 S260\n"
                                   ";LAYER_CHANGE\nM104 S220\nT1\nM104 S240\nM109 S220\nM104 S220\n;LAYER_CHANGE\nM104 S999\n")
            expect(gp.wait_temps(0) == [260.0] and gp.wait_temps(1) == [220.0], "M109 temps are keyed by the active tool, the M104 preheat before T1 is not T0's: %s/%s" % (gp.wait_temps(0), gp.wait_temps(1)))
            cx = _Ctx()
            check_tool_temps(cx, gp, [260.0, 220.0], "ABS+PLA")
            expect(all(cx.res), "T0 ABS 260 and T1 PLA 220 match the presets: %s" % cx.msgs)
            cx = _Ctx()
            check_tool_temps(cx, gp, [220.0, 260.0], "swapped")
            expect(not any(cx.res), "swapped preset order fails for both tools: %s" % cx.res)
            # real K2 shape: no M109; T0 judged before the first layer marker, T1 at its toolchange layer
            expect(gp.tool_set_temps == {0: [260.0], 1: [240.0, 220.0]},
                   "per-tool M104 values: preheat before the select and values after the next layer marker are excluded: %s" % gp.tool_set_temps)
            gk = gc("k2.gcode", "; nozzle_temperature = 260,220\nM104 S0 \nSTART_PRINT EXTRUDER_TEMP=260 BED_TEMP=80\nM104 S280\nT0\n"
                                "M104 S260\n;LAYER_CHANGE\nG1 X1\nM104 S280\nT1\nM104 S240\nM104 S220\n;LAYER_CHANGE\n")
            cx = _Ctx()
            check_tool_temps(cx, gk, [260.0, 220.0], "ABS+PLA")
            expect(all(cx.res) and len(cx.res) >= 4, "K2-shaped G-code (no M109) passes with real per-tool checks: %s" % cx.msgs)
            cx = _Ctx()
            check_tool_temps(cx, gk, [260.0, 260.0], "wrong-T1")
            expect(not all(cx.res), "a T1 that really heats to 220 fails a 260 preset: %s" % cx.res)
            # a no-T M104 right before the next T<n> select / toolchange marker, with no layer marker between, is the
            # NEXT tool's preheat and must not become the current tool's value
            gq = gc("pre.gcode", "; nozzle_temperature = 260,220\nSTART_PRINT EXTRUDER_TEMP=260 BED_TEMP=80\nT0\nM104 S260\nM104 S280\n"
                                 "M8200 L I1\nT1\nM104 S220\n;LAYER_CHANGE\n")
            expect(gq.tool_set_temps == {1: [220.0]},
                   "preheat directly before a select / M8200 L is not attributed to the current tool: %s" % gq.tool_set_temps)
            gq2 = gc("pre2.gcode", "START_PRINT EXTRUDER_TEMP=260 BED_TEMP=80\nT0\nM104 S260\nM104 S280\nT1\nM104 S220\n")
            expect(gq2.tool_set_temps == {1: [220.0]}, "same-layer preheat before T1 is dropped, end of file confirms T1: %s" % gq2.tool_set_temps)
            gn = gc("none.gcode", "; nozzle_temperature = 260,220\nT0\n;LAYER_CHANGE\nT1\n;LAYER_CHANGE\n")
            cx = _Ctx()
            check_tool_temps(cx, gn, [260.0, 220.0], "none")
            expect(cx.res.count(False) == 2 and any("no per-tool nozzle temperature" in m for m in cx.msgs),
                   "no G-code temperature for a tool is a clear FAIL, not silent: %s" % cx.msgs)
            # shielded cleanup: a SIGINT/SIGTERM during the block is ignored, handlers come back afterwards
            old = (signal.getsignal(signal.SIGINT), signal.getsignal(signal.SIGTERM))
            hit = []
            with shield_signals():
                for sg in (signal.SIGINT, signal.SIGTERM):
                    expect(signal.getsignal(sg) == signal.SIG_IGN, "%s is ignored inside the shield" % sg.name)
                if os.name != "nt":
                    try:
                        os.kill(os.getpid(), signal.SIGINT)
                        os.kill(os.getpid(), signal.SIGTERM)
                        time.sleep(0.05)
                    except BaseException as e:
                        hit.append(e)
            expect(not hit, "a second SIGINT/SIGTERM does not interrupt shielded cleanup: %s" % hit)
            expect((signal.getsignal(signal.SIGINT), signal.getsignal(signal.SIGTERM)) == old, "signal handlers are restored")
            # a Client whose server never answers initialize stops its own child and re-raises
            import stat
            stub = os.path.join(tmpd, "silent-server")
            with open(stub, "w") as fh:
                fh.write("#!/bin/sh\nexec sleep 300\n")
            os.chmod(stub, os.stat(stub).st_mode | stat.S_IXUSR)
            if os.name != "nt":
                made = []
                real_popen = subprocess.Popen
                def spy(*a_, **k_):
                    pr_ = real_popen(*a_, **k_)
                    made.append(pr_)
                    return pr_
                subprocess.Popen = spy
                try:
                    try:
                        orig_req = Client.req
                        Client.req = lambda self_, m_, p_, t_: orig_req(self_, m_, p_, 1)
                        Client(stub)
                        expect(False, "Client(init timeout) should raise")
                    except ScenarioTimeout:
                        expect(made and made[0].poll() is not None, "a timed-out initialize leaves no child process behind")
                    finally:
                        Client.req = orig_req
                finally:
                    subprocess.Popen = real_popen
                    for pr_ in made:
                        if pr_.poll() is None:
                            pr_.kill()
            fk = Reply(False, "---\nproject: acc-cfs-five-1\nname: cfs five\nfilaments:\n- slot: T1A\n---\nProject created with 5 spools on CFS.")
            expect(reply_warnings(fk) == [] and warn_text(fk) == "tool did not warn",
                   "project name containing cfs with no warnings reports did not warn: %s" % warn_text(fk))
            fw = Reply(False, "---\nproject: acc-x\nwarnings:\n- too many spools\n---\nok")
            fb = Reply(False, "---\nproject: acc-x\n---\nok\nWarning: five spools exceed four slots\nNote: check slots")
            expect(reply_warnings(fw) == ["too many spools"] and len(reply_warnings(fb)) == 2,
                   "real warnings detected: %s / %s" % (reply_warnings(fw), reply_warnings(fb)))
            g3 = gc("noprint.gcode", "M140 S60\nM190 S60\n")
            expect(g3.bed_first() == 60 and not g3.start_print, "files without START_PRINT keep the M140/M190 fallback")
        finally:
            shutil.rmtree(tmpd, ignore_errors=True)
    finally:
        shutil.rmtree(run.tmproot, ignore_errors=True)
    print("selftest %s" % ("FAILED: " + "; ".join(bad) if bad else "passed"))
    return 1 if bad else 0


def main():
    args = parse_args()
    apply_catalogs(args)
    if args.selftest:
        return selftest()
    chosen = selected(args)
    if args.list:
        for s in chosen:
            print("%-48s %s" % (s["id"], "(observe) " if s["observe"] else "") + (s["fn"].__doc__ or "").strip())
        print("\n%d scenarios" % len(chosen))
        return 0
    if not chosen:
        print("No scenario matches --only %r (try --list)." % args.only)
        return 2
    if not (os.path.isfile(args.bin) and os.access(args.bin, os.X_OK)):
        print("Product binary not found or not executable: %s (set CSS_BIN or --bin)." % args.bin)
        return 2

    def on_term(signum, frame):
        raise KeyboardInterrupt()
    signal.signal(signal.SIGTERM, on_term)

    report_path = args.report or os.path.join(tempfile.gettempdir(), "acceptance-report.json")
    run = Run(args)
    results = []
    code = 0
    try:
        run.client = Client(args.bin)
        tl = run.client.req("tools/list", {}, 60).get("result", {}).get("tools", [])
        run.tools = {t["name"]: sorted((t.get("inputSchema") or {}).get("properties", {}).keys()) for t in tl}
        print("Tools used and their argument names:")
        missing = []
        for tool, wanted in NEEDED.items():
            if tool not in run.tools:
                print("  %-18s MISSING" % tool)
                if tool not in OPTIONAL_TOOLS:
                    missing.append(tool)
                continue
            print("  %-18s %s" % (tool, ", ".join(run.tools[tool])))
            for a in wanted:
                if a not in run.tools[tool]:
                    print("    note: expected argument '%s' is not offered" % a)
                    if tool not in OPTIONAL_TOOLS and a in ("project", "name", "path", "confirm", "type", "key", "values", "actions"):
                        missing.append("%s.%s" % (tool, a))
        if missing:
            print("\nFAIL FAST: the installed binary lacks required tools or arguments: %s" % ", ".join(missing))
            return 2
        run.disc = Disc(run.client)
        st = run.client.call("get_slicer_status", {}, 60)
        if st.is_error:
            print("FAIL FAST: get_slicer_status failed ([%s] %s); the Creality Print dialect is unknown, so the "
                  "v72 by-layer crash guard cannot work." % (st.code, st.short(300)))
            return 2
        f = st.front
        run.dialect = str(f.get("dialect") or "")
        if not run.dialect and f.get("installed") is not False and f.get("supported") is not False:
            print("FAIL FAST: get_slicer_status reported no dialect; the v72 by-layer crash guard cannot work.")
            return 2
        print("\nSlicer: installed=%s supported=%s version=%s dialect=%s gui_running=%s" % (
            f.get("installed"), f.get("supported"), f.get("version"), run.dialect or "?", f.get("gui_running")))
        print("Creality Print dialect: %s%s" % (run.dialect or "unknown", (
            " (7.2: scenarios with 2+ filaments printed by layer are SKIPPED, docs/tools.md warning v72_by_layer_crash)"
            if run.dialect == "v72" else "")))
        if f.get("gui_running"):
            print("  (a Creality Print window is open; that is fine, it is never touched)")
        if f.get("installed") is False or f.get("supported") is False:
            print("FAIL FAST: Creality Print is not installed or not supported: %s" % f.get("reason"))
            return 2
        pl = run.client.call("list_projects", {}, 60)
        pre = re.findall(r"\b(acc-[\w.-]+)", pl.text)
        print("Existing projects before the run: %s (left alone)%s" % (
            pl.front.get("count", "?"), "; WARNING stale acc- projects from an earlier run: %s" % ", ".join(sorted(set(pre))[:8]) if pre else ""))
        print("\nRunning %d scenario(s)...\n" % len(chosen))
        for s in chosen:
            print("[%s] %s ..." % (s["id"], (s["fn"].__doc__ or "").strip().split("\n")[0]), flush=True)
            res = run_scenario(run, s)
            results.append(res)
            print("    -> %s (%.1fs) %s" % (res["status"], res["seconds"], res["notes"][:160]), flush=True)
    except KeyboardInterrupt:
        print("\nInterrupted: cleaning up.")
        code = 130
    except (ServerDied, ScenarioTimeout) as e:
        print("Server problem: %s" % e)
        code = 2
    finally:
        try:
            final_cleanup(run)
        except BaseException as e:
            print("cleanup problem: %r" % (e,))
        if run.client:
            run.client.close()
        shutil.rmtree(run.tmproot, ignore_errors=True)
    if results:
        print_table(results)
        try:
            with open(report_path, "w", encoding="utf-8") as fh:
                json.dump({"bin": args.bin, "finished": time.strftime("%Y-%m-%d %H:%M:%S"), "results": results}, fh, indent=2)
            print("Report written to %s" % report_path)
        except OSError as e:
            print("could not write the report: %s" % e)
    code, reason = exit_decision(results, code)
    print("Exit %d: %s" % (code, reason))
    return code


if __name__ == "__main__":
    sys.exit(main())
