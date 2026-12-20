#!/usr/bin/env python3
"""Read-only printer acceptance test for the creality-slicer-mcp / creality-k2-mcp pair.

This script touches the real printer, but ONLY through read-only tools of the
printer MCP server, and it can never print, pause, resume, cancel, upload,
delete, move, heat, light, or change anything on the printer. It is safe to run
while the printer is in the middle of a real print.

It drives two MCP servers over stdio (newline-delimited JSON-RPC 2.0, the
server is spawned as `<bin> mcp`):

  * the printer server  (env K2_BIN,  default ~/.creality-k2-mcp/bin/creality-k2-mcp)
  * the slicer server   (env CSS_BIN, default ~/.creality-slicer-mcp/bin/creality-slicer-mcp)

Python 3 standard library only. Usage:

    python3 tests/acceptance/printer_readonly.py --selftest   (no server, no network, no printer)
    python3 tests/acceptance/printer_readonly.py [--printer my-printer-id]
            [--report report.json] [--expect-json expect.json]
            [--unit T1] [--printer-profile "Creality K2 Plus 0.4 nozzle"]

Exit status is 0 only if no check FAILed (OBSERVE never fails the run).

HARD SAFETY RULES (enforced in code, not just by convention)

 1. ALLOWLIST. The wrapper class PrinterClient refuses, by raising
    SafetyError BEFORE anything is written to the server's stdin, any tool
    name that is not in PRINTER_ALLOWLIST:
        list_printers, get_printer_status, get_filaments,
        list_filament_catalog, get_current_job, list_gcode_files,
        get_gcode_file, list_job_history, list_console_messages,
        inspect_local_gcode, inspect_local_3mf
    No camera, recording, upload, start_print or control tool of any kind can
    be reached. In addition, after the printer server's tools/list the script
    scans every registered tool name; any tool outside the allowlist AND outside
    the KNOWN_SAFE_EXTRA set (the camera and discovery tools: start_recording,
    stop_recording, delete_recording, open_camera_view, get_camera_snapshot,
    list_recordings, discover_printers) whose name looks like control (contains
    start, pause, resume, cancel, stop_print, upload, delete_gcode, set_, home,
    move, heat, led, light, fan, estop, firmware) is reported as a FAIL
    "unexpected control tool registered". No tool outside the allowlist is ever
    called, known-safe or not. The allowlist is enforced in the lowest-level
    request method of PrinterClient, so req(), _call() and call() all go through it.
 2. The script asserts list_printers shows allow_control: false for the
    target printer, and aborts (exit 2, before any other printer call) if it
    does not.
 3. It tolerates a printer that is mid-print (activity_state printing,
    gating_class busy). Busy is never an error. Call volume is low: only
    list_printers, get_printer_status (twice: before and after), get_filaments,
    list_filament_catalog and inspect_local_gcode are called, once each (the
    other allowlisted tools are never used), there are no polling loops, and the wrapper sleeps at least 1 second
    between any two printer calls.
 4. It never writes to ~/.creality-k2-mcp (the only printer-side access is
    spawning the installed binary; all scratch files go to a tempdir).
 5. Slicer-side projects are created with names prefixed "acc-printer-" and are
    ALWAYS deleted in a finally block with delete_project(project=id,
    confirm=id). Only the projects this run created are deleted.
 6. Output never prints API keys or tokens: all server text is passed through
    redact() before it is printed or stored in the report. The report may
    contain the printer name and host (it is a local file only).

CHECKS (each is PASS, FAIL or OBSERVE with notes; a table is printed at the end)

 1. connectivity      list_printers shows the printer with reachable true.
 2. state             get_printer_status parsed; OBSERVE activity_state,
                      bucket, gating_class, nozzle and bed temperatures.
 3. cfs_spools        get_filaments parsed (units[].slots[] and side_spool).
                      Structural problems FAIL; mismatches against the expected
                      layout are OBSERVE. Default expectation: T1A defined ABS
                      03001 (Hyper ABS), T1B undefined, T1C and T1D defined PLA
                      00001 (Generic PLA), side spool PLA 00001. Override with
                      --expect-json (see below).
 4. handoff           From the DEFINED slots of unit T1 build a spools list
                      exactly as get_filaments reports them, create a slicer
                      project (printer "Creality K2 Plus 0.4 nozzle"), add a
                      20 mm ASCII STL cube per filament (add_model with
                      filament=i, 1-based), set print_sequence to by object on
                      plate 1 (ABS + PLA by layer is refused by the slicer),
                      slice with arrange true, and assert: tools list one
                      per spool in order, slot_map maps each 0-based filament
                      index to the spool's slot, the spool preset match is
                      "exact" for catalog ids with an exact K2 Plus preset
                      (03001 Hyper ABS) and is noted ("generic" etc.)
                      otherwise. Then repeats with the spools in REVERSED order
                      and asserts the slot_map follows.
 5. temp_window       For each tool of the slice, the nozzle temperature the
                      G-code sets (header nozzle_temperature, and M104/M109 S
                      values) must lie within the physical spool's
                      nozzle_min_c..nozzle_max_c from get_filaments.
 6. inspect_gcode     The printer server's inspect_local_gcode parses the
                      sliced plate G-code (a local file only, the printer is
                      not contacted for that parse); the verdict/warnings are
                      OBSERVEd.
 7. catalog           list_filament_catalog (brand Creality, material ABS)
                      must contain catalog id 03001 (OBSERVE if not).
 8. readonly_evidence get_printer_status is re-read once at the end;
                      job.filename and activity_state before/after are
                      compared (OBSERVE; a change is noted, not failed, since a
                      real print legitimately progresses or ends).

--expect-json FILE: a JSON object such as
    {"unit": "T1",
     "slots": {"T1A": {"defined": true, "material": "ABS", "catalog_id": "03001"},
               "T1B": {"defined": false}},
     "side_spool": {"material": "PLA", "catalog_id": "00001"}}
replaces the default expectation.

--printer defaults to None: if exactly one printer is registered in
list_printers it is used, otherwise the script aborts and lists the ids.

Arguments are discovered from each server's tools/list at startup (input
schema property names) and printed, and the script fails fast, with a clear
message, if a needed tool is missing.

GUESSES (adjust here if a server differs): printer id argument is whichever of
printer/printer_id/id the tool schema offers; the slicer reply is YAML-ish
front matter between '---' lines followed by a body; the slicer returns the
project id in front matter key "project"; the G-code header carries
"nozzle_temperature = a,b,..." per tool; the status key names are searched
recursively (activity_state, bucket, gating_class, job.filename, nozzle and
bed temperature keys containing "nozzle"/"bed" plus "temp").
"""

import argparse
import json
import os
import queue
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

PRINTER_ALLOWLIST = frozenset([
    "list_printers", "get_printer_status", "get_filaments",
    "list_filament_catalog", "get_current_job", "list_gcode_files",
    "get_gcode_file", "list_job_history", "list_console_messages",
    "inspect_local_gcode", "inspect_local_3mf",
])

# Tools of the printer server that are known to be harmless to REGISTER (camera
# and discovery). They are still never called: only PRINTER_ALLOWLIST is callable.
KNOWN_SAFE_EXTRA = frozenset([
    "start_recording", "stop_recording", "delete_recording", "open_camera_view",
    "get_camera_snapshot", "list_recordings", "discover_printers",
])

# Name fragments that mark a tool as control-like. Short words are matched as
# whole underscore-separated tokens, long ones as substrings.
CONTROL_SUBSTRINGS = ["start", "pause", "resume", "cancel", "stop_print",
                      "upload", "delete_gcode", "estop", "firmware", "set_"]
CONTROL_TOKENS = ["home", "move", "heat", "led", "light", "fan"]

PROJECT_PREFIX = "acc-printer-"
MIN_PRINTER_GAP_S = 1.2
PRINTER_TIMEOUT_S = 60        # every printer-server call
SLICER_TIMEOUT_S = 60         # ordinary slicer calls
SLICE_DEADLINE_S = 1500       # total time allowed for one slice (polled)
# M104/M109 values below this are standby/preheat/cooldown temperatures (for
# example 140-170 C), not a print temperature, so they are not window-checked.
MIN_PRINT_TEMP_C = 190
SLICE_TERMINAL_STATES = ("finished", "failed", "cancelled", "canceled", "error")
DOC_SPOOL_KEYS = ("slot", "catalog_id", "material", "colour", "status", "name")

# Catalog ids that have an exact K2 Plus preset in the slicer.
EXACT_PRESET_IDS = {"03001"}


def norm_catalog_id(v):
    """Catalog ids are 5-char zero-padded strings ("03001"); None stays None."""
    if v is None:
        return None
    s = str(v).strip()
    return s.zfill(5) if s.isdigit() else s

DEFAULT_EXPECT = {
    "unit": "T1",
    "slots": {
        "T1A": {"defined": True, "material": "ABS", "catalog_id": "03001"},
        "T1B": {"defined": False},
        "T1C": {"defined": True, "material": "PLA", "catalog_id": "00001"},
        "T1D": {"defined": True, "material": "PLA", "catalog_id": "00001"},
    },
    "side_spool": {"material": "PLA", "catalog_id": "00001"},
}


class SafetyError(Exception):
    pass


class Abort(Exception):
    pass


class McpTimeout(RuntimeError):
    pass


# ---------------------------------------------------------------- utilities

_SECRET_RE = re.compile(
    r'(?i)("?(?:api[_-]?key|token|secret|password|authorization|bearer)"?\s*[:=]\s*)("[^"]*"|\'[^\']*\'|[^\s,}]+)')


_SECRET_KEY_RE = re.compile(r"(?i)api[_-]?key|token|secret|password|authorization|bearer")


def redact(text):
    """Redact secret-like key/value pairs in a string (for log lines)."""
    if not isinstance(text, str):
        return text
    return _SECRET_RE.sub(lambda m: m.group(1) + "<redacted>", text)


def redact_obj(obj):
    """Redact a parsed structure: values under secret-like keys are replaced and
    string values are passed through redact(). The result is always JSON-safe."""
    if isinstance(obj, dict):
        out = {}
        for k, v in obj.items():
            if _SECRET_KEY_RE.search(str(k)):
                out[str(k)] = "<redacted>"
            else:
                out[str(k)] = redact_obj(v)
        return out
    if isinstance(obj, (list, tuple, set)):
        return [redact_obj(v) for v in obj]
    if isinstance(obj, str):
        return redact(obj)
    if obj is None or isinstance(obj, (bool, int, float)):
        return obj
    return redact(str(obj))


def exe_default(path):
    """Default binary path, with .exe appended on Windows."""
    return path + ".exe" if os.name == "nt" else path


def log(msg):
    print(redact(str(msg)), flush=True)


def expand(p):
    return os.path.expanduser(p)


# ----------------------------------------------------- YAML-ish front matter

def _scalar(s):
    s = s.strip()
    if s == "" or s in ("~", "null", "Null", "NULL"):
        return None
    if s in ("true", "True"):
        return True
    if s in ("false", "False"):
        return False
    if (s[0] == s[-1]) and s[0] in "\"'" and len(s) >= 2:
        return s[1:-1]
    if s[0] == "[" and s[-1] == "]":
        inner = s[1:-1].strip()
        return [] if not inner else [_scalar(x) for x in inner.split(",")]
    if s == "{}":
        return {}
    if re.fullmatch(r"-?0\d+", s):
        return s  # leading zero (catalog id 03001): keep as a string
    if re.fullmatch(r"-?\d+", s):
        try:
            return int(s)
        except ValueError:
            return s
    if re.fullmatch(r"-?\d+\.\d+", s):
        return float(s)
    return s


def split_reply(text):
    """Return (front_matter_text, body_text)."""
    lines = text.splitlines()
    if lines and lines[0].strip() == "---":
        for i in range(1, len(lines)):
            if lines[i].strip() == "---":
                return "\n".join(lines[1:i]), "\n".join(lines[i + 1:])
    return "", text


def parse_yaml(text):
    raw = []
    for ln in text.splitlines():
        if not ln.strip() or ln.lstrip().startswith("#"):
            continue
        raw.append([len(ln) - len(ln.lstrip(" ")), ln.strip()])
    pos = [0]

    def key_val(content):
        m = re.match(r'^("[^"]*"|\'[^\']*\'|[^:\s][^:]*?)\s*:(?:\s+(.*))?$', content)
        if not m:
            return None
        return _scalar(m.group(1)) if m.group(1)[0] in "\"'" else m.group(1), m.group(2)

    def parse_block(indent):
        if pos[0] >= len(raw):
            return None
        if raw[pos[0]][1].startswith("- ") or raw[pos[0]][1] == "-":
            return parse_list(raw[pos[0]][0])
        return parse_map(raw[pos[0]][0])

    def parse_map(indent):
        out = {}
        while pos[0] < len(raw):
            ind, content = raw[pos[0]]
            if ind < indent or (ind == indent and content.startswith("-")):
                break
            if ind > indent:
                pos[0] += 1
                continue
            kv = key_val(content)
            if kv is None:
                pos[0] += 1
                continue
            k, v = kv
            pos[0] += 1
            if v is None or v == "":
                if pos[0] < len(raw) and (raw[pos[0]][0] > indent or
                                          (raw[pos[0]][0] == indent and raw[pos[0]][1].startswith("-"))):
                    out[k] = parse_block(raw[pos[0]][0])
                else:
                    out[k] = None
            else:
                out[k] = _scalar(v)
        return out

    def parse_list(indent):
        out = []
        while pos[0] < len(raw):
            ind, content = raw[pos[0]]
            if ind != indent or not (content.startswith("- ") or content == "-"):
                break
            rest = content[1:].strip()
            if rest == "":
                pos[0] += 1
                out.append(parse_block(raw[pos[0]][0]) if pos[0] < len(raw) and raw[pos[0]][0] > indent else None)
            elif key_val(rest) is not None and not (rest[0] in "\"'" and rest[-1] in "\"'"):
                raw[pos[0]] = [indent + 2, rest]
                out.append(parse_map(indent + 2))
            else:
                pos[0] += 1
                out.append(_scalar(rest))
        return out

    try:
        return parse_block(0) or {}
    except Exception:
        return {}


def parse_reply(text):
    front, body = split_reply(text)
    data = parse_yaml(front) if front else {}
    if not isinstance(data, dict):
        data = {}
    return data, body


def find_key(obj, names, want=None):
    """Recursive first match of any key in names (case-insensitive)."""
    names = [n.lower() for n in names]
    if isinstance(obj, dict):
        for k, v in obj.items():
            if str(k).lower() in names and (want is None or want(v)):
                return v
        for v in obj.values():
            r = find_key(v, names, want)
            if r is not None:
                return r
    elif isinstance(obj, list):
        for v in obj:
            r = find_key(v, names, want)
            if r is not None:
                return r
    return None


def find_all_keys(obj, pred, path=""):
    out = []
    if isinstance(obj, dict):
        for k, v in obj.items():
            p = path + "." + str(k)
            if pred(str(k), v):
                out.append((p, v))
            out.extend(find_all_keys(v, pred, p))
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            out.extend(find_all_keys(v, pred, "%s[%d]" % (path, i)))
    return out


# ---------------------------------------------------------------- MCP client

class McpClient:
    def __init__(self, exe, label, timeout=60):
        self.label = label
        self.exe = exe
        self.n = 0
        self.tools = {}
        self.timeout = timeout
        self.alive = True
        self._q = queue.Queue()
        kw = {}
        if os.name == "nt":
            kw["creationflags"] = getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)
        else:
            kw["start_new_session"] = True  # own process group: terminal Ctrl-C does not reach the child
        self.p = subprocess.Popen([exe, "mcp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL, text=True, bufsize=1,
                                  encoding="utf-8", errors="replace", **kw)
        self._reader = threading.Thread(target=self._read_loop, daemon=True)
        self._reader.start()
        try:
            self.req("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                    "clientInfo": {"name": "acc-printer-readonly", "version": "1"}})
            self._send({"jsonrpc": "2.0", "method": "notifications/initialized"})
        except BaseException:
            self._kill()
            raise

    def _read_loop(self):
        try:
            for line in self.p.stdout:
                self._q.put(line)
        except Exception:
            pass
        finally:
            self._q.put(None)

    def _send(self, obj):
        self.p.stdin.write(json.dumps(obj) + "\n")
        self.p.stdin.flush()

    def _kill(self):
        """Kill only this client's own child process (and, while the child is still
        running, its own process group, so slicer children are not orphaned)."""
        self.alive = False
        try:
            if self.p.poll() is None:
                if os.name == "nt":
                    subprocess.run(["taskkill", "/F", "/T", "/PID", str(self.p.pid)],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)
                else:
                    os.killpg(self.p.pid, signal.SIGKILL)  # pgid == our child's pid (start_new_session)
        except Exception:
            pass
        try:
            self.p.kill()
        except Exception:
            pass
        try:
            self.p.wait(timeout=10)
        except Exception:
            pass

    def req(self, method, params, timeout=None):
        if not self.alive:
            raise RuntimeError("%s server is not running" % self.label)
        if timeout is None:
            timeout = self.timeout
        self.n += 1
        mid = self.n
        self._send({"jsonrpc": "2.0", "method": method, "id": mid, "params": params})
        deadline = time.time() + timeout
        while True:
            remaining = deadline - time.time()
            if remaining <= 0:
                self._kill()
                raise McpTimeout("%s: timeout (%ds) waiting for %s; child process killed" % (self.label, timeout, method))
            try:
                line = self._q.get(timeout=remaining)
            except queue.Empty:
                continue
            if line is None:
                self.alive = False
                raise RuntimeError("%s server closed the connection" % self.label)
            try:
                r = json.loads(line)
            except ValueError:
                continue
            if isinstance(r, dict) and r.get("id") == mid:
                if "error" in r:
                    raise RuntimeError("%s %s error: %s" % (self.label, method, redact(json.dumps(r["error"]))))
                return r.get("result", {})

    def list_tools(self):
        res = self.req("tools/list", {})
        self.tools = {t["name"]: t for t in (res.get("tools") or []) if isinstance(t, dict) and "name" in t}
        return self.tools

    def props(self, tool):
        t = self.tools.get(tool) or {}
        return list(((t.get("inputSchema") or {}).get("properties") or {}).keys())

    def pick(self, tool, *candidates):
        """First candidate that is an input property of tool, else None."""
        have = self.props(tool)
        for c in candidates:
            if c in have:
                return c
        return None

    def _call(self, name, args, timeout=None):
        res = self.req("tools/call", {"name": name, "arguments": args}, timeout=timeout)
        txt = "\n".join(c.get("text", "") for c in (res.get("content") or [])
                        if isinstance(c, dict) and c.get("type") == "text")
        return bool(res.get("isError")), txt

    def close(self):
        try:
            self.p.stdin.close()
        except Exception:
            pass
        try:
            self.p.wait(timeout=10)
            self.alive = False
        except Exception:
            self._kill()


class PrinterClient(McpClient):
    """Printer server wrapper. The allowlist is enforced in req(), the lowest
    level, so no path (call, _call, req) can reach a non-allowlisted tool, and
    it is checked BEFORE anything is written to the server's stdin."""

    def __init__(self, exe):
        self._last = 0.0
        self.calls = []
        super().__init__(exe, "printer", timeout=PRINTER_TIMEOUT_S)

    def req(self, method, params, timeout=None):
        if method != "tools/call":
            return super().req(method, params, timeout)
        name = (params or {}).get("name")
        if name not in PRINTER_ALLOWLIST:
            raise SafetyError("refusing to call printer tool %r: not in the read-only allowlist" % (name,))
        wait = MIN_PRINTER_GAP_S - (time.time() - self._last)
        if wait > 0:
            time.sleep(wait)
        self.calls.append(name)
        try:
            return super().req(method, params, timeout)
        finally:
            self._last = time.time()

    def call(self, name, args=None):
        return self._call(name, args or {})


class SlicerClient(McpClient):
    def __init__(self, exe):
        super().__init__(exe, "slicer", timeout=SLICER_TIMEOUT_S)

    def call(self, name, args=None, timeout=None):
        return self._call(name, args or {}, timeout=timeout)


# ------------------------------------------------------------------- results

class Results:
    def __init__(self):
        self.rows = []

    def add(self, check, status, note):
        note = redact(note)
        self.rows.append({"check": check, "status": status, "note": note})
        log("  [%s] %s: %s" % (status, check, note))

    def has_fail(self):
        return any(r["status"] == "FAIL" for r in self.rows)


# --------------------------------------------------------------------- tests

def control_like(name):
    if name in PRINTER_ALLOWLIST or name in KNOWN_SAFE_EXTRA:
        return False
    low = name.lower()
    toks = low.split("_")
    return any(s in low for s in CONTROL_SUBSTRINGS) or any(t in toks for t in CONTROL_TOKENS)


def write_cube(path, size=20.0):
    s = float(size)
    v = [(0, 0, 0), (s, 0, 0), (s, s, 0), (0, s, 0), (0, 0, s), (s, 0, s), (s, s, s), (0, s, s)]
    faces = [(0, 2, 1), (0, 3, 2), (4, 5, 6), (4, 6, 7), (0, 1, 5), (0, 5, 4),
             (1, 2, 6), (1, 6, 5), (2, 3, 7), (2, 7, 6), (3, 0, 4), (3, 4, 7)]
    out = ["solid cube"]
    for a, b, c in faces:
        out.append("  facet normal 0 0 0\n    outer loop")
        for i in (a, b, c):
            out.append("      vertex %g %g %g" % v[i])
        out.append("    endloop\n  endfacet")
    out.append("endsolid cube")
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(out) + "\n")


def printer_args(pc, tool, printer_id, **extra):
    args = dict(extra)
    k = pc.pick(tool, "printer", "printer_id", "id")
    if k:
        args[k] = printer_id
    return args


def parse_slots(fil_data):
    """Return (units, side_spool) from a parsed get_filaments reply."""
    units = fil_data.get("units")
    if units is None:
        units = find_key(fil_data, ["units"])
    side = find_key(fil_data, ["side_spool"])
    return units, side


def is_defined(slot):
    mat = slot.get("material")
    if not mat:
        return False
    if "status" not in slot or slot.get("status") is None:
        return True  # material present and no status key: defined
    return str(slot.get("status")).strip().lower() not in ("undefined", "empty", "none", "unknown", "")


def slot_diffs(s, ex):
    """Differences between a reported slot and its expectation; keys missing from the
    expectation are skipped (never a KeyError)."""
    d = is_defined(s)
    diffs = []
    if "defined" in ex and bool(ex["defined"]) != d:
        diffs.append("defined=%s (expected %s)" % (d, ex["defined"]))
    if d:
        for k in ("material", "catalog_id"):
            if k not in ex:
                continue
            got_v, want_v = s.get(k), ex[k]
            if k == "catalog_id":
                got_v, want_v = norm_catalog_id(got_v), norm_catalog_id(want_v)
            if str(got_v) != str(want_v):
                diffs.append("%s=%s (expected %s)" % (k, s.get(k), ex[k]))
    return diffs


def slot_prefix(slot):
    """Letter-digit prefix of a slot id ("T1A" -> "T1")."""
    m = re.match(r"^([A-Za-z]+\d+)", str(slot))
    return m.group(1) if m else ""


def unit_slots(spools_all, unit_id):
    """Defined slots of a unit. The reply's unit id is matched literally; if no
    slot carries that unit id, fall back to the letter-digit prefix of the slot id."""
    sl = list(spools_all.values())
    sel = [s for s in sl if s.get("_unit") == unit_id]
    if not sel:
        sel = [s for s in sl if slot_prefix(s.get("slot")) == unit_id]
    return [s for s in sel if is_defined(s)]


def num(v):
    try:
        return float(v)
    except (TypeError, ValueError):
        return None


def tool_temps_from_gcode(path):
    """(header per-tool list or None, initial-layer per-tool list or None, set of nozzle S values the print really
    uses). An M104/M109 value that is followed by a T<n> select or an M8200 L toolchange marker before the next
    layer marker is the NEXT tool's preheat (the machine start G-code, before the first select, always is) and is
    left out; START_PRINT EXTRUDER_TEMP is the first tool's temperature and is included."""
    header = None
    init_layer = None
    sets = set()
    pend = []   # values waiting for a layer marker (or the end of the file) to confirm them
    with open(path, "r", encoding="utf-8", errors="replace") as f:
        for ln in f:
            m = re.match(r";\s*nozzle_temperature\s*=\s*(.+)", ln)
            if m and header is None:
                header = [num(x) for x in m.group(1).split(",")]
            m = re.match(r";\s*nozzle_temperature_initial_layer\s*=\s*(.+)", ln)
            if m and init_layer is None:
                init_layer = [num(x) for x in m.group(1).split(",")]
            if re.match(r";\s*(LAYER_CHANGE|CHANGE_LAYER|LAYER:|layer num/total_layer_count)", ln, re.I):
                sets.update(pend)
                pend = []
                continue
            if re.match(r"\s*T\d+\b", ln) or re.match(r"\s*M8200\b.*\bL\b", ln):
                pend = []
                continue
            m = re.match(r"\s*START_PRINT\b.*?\bEXTRUDER_TEMP=(\d+(?:\.\d+)?)", ln)
            if m:
                sets.add(float(m.group(1)))
                continue
            m = re.match(r"\s*M10[49]\b.*?\bS(\d+(?:\.\d+)?)", ln)
            if m:
                pend.append(float(m.group(1)))
    sets.update(pend)
    return header, init_layer, sets


def spool_keys(sc):
    """Keys the slicer's create_project accepts per spool: from tools/list when it
    declares them, else the keys documented in docs/tools.md."""
    try:
        items = (((sc.tools.get("create_project") or {}).get("inputSchema") or {}).get("properties") or {}).get("spools", {}).get("items") or {}
        keys = set((items.get("properties") or {}).keys())
    except AttributeError:
        keys = set()
    return keys or set(DOC_SPOOL_KEYS)


def track_job(open_jobs, job):
    """Record a slice job id as a string (the server may send a number); returns the string id or None."""
    if job is None or job == "":
        return None
    job = str(job)
    if job not in open_jobs:
        open_jobs.append(job)
    return job


def untrack_job(open_jobs, job):
    """Remove a job id recorded by track_job, whatever type the caller holds."""
    if job is not None and str(job) in open_jobs:
        open_jobs.remove(str(job))


def temp_window_verdict(defined, hdr, init, sets):
    """Compare gcode temperatures with the defined spools' nozzle windows. Returns (status, note)."""
    probs, notes = [], []
    checked = set()   # tool indexes with at least one value compared to their own spool window
    windows = [(num(s.get("nozzle_min_c")), num(s.get("nozzle_max_c"))) for s in defined]
    for i, s in enumerate(defined):
        lo, hi = windows[i]
        if lo is None or hi is None:
            notes.append("%s: spool has no nozzle_min_c/nozzle_max_c" % s["slot"])
            continue
        for label, arr in (("nozzle_temperature", hdr), ("initial_layer", init)):
            if arr and i < len(arr) and arr[i] is not None:
                checked.add(i)
                if not (lo <= arr[i] <= hi):
                    probs.append("%s tool %d (%s %s) %g outside %g-%g" % (label, i, s["slot"], s.get("material"), arr[i], lo, hi))
                else:
                    notes.append("tool %d %s %s=%g in %g-%g" % (i, s.get("material"), label, arr[i], lo, hi))
            elif arr is None:
                notes.append("no %s header" % label)
    print_sets = [v for v in sorted(sets) if v >= MIN_PRINT_TEMP_C]
    have_window = [w for w in windows if w[0] is not None and w[1] is not None]
    if len(defined) == 1 and have_window:
        # one tool: every print-level M104/M109 value belongs to it
        lo, hi = windows[0]
        for v in print_sets:
            checked.add(0)
            if not (lo <= v <= hi):
                probs.append("M104/M109 S%g outside %g-%g of the only spool %s" % (v, lo, hi, defined[0]["slot"]))
    elif have_window:
        # M104/M109 cannot be attributed to a tool: each value must at least fit some spool's window
        for v in print_sets:
            if not any(lo <= v <= hi for lo, hi in have_window):
                probs.append("M104/M109 S%g is in no spool's window" % v)
    elif print_sets:
        # no spool defines a window, so print-level M104/M109 values cannot be judged
        notes.append("M104/M109 value check skipped: no defined spool has nozzle_min_c and nozzle_max_c")
    notes.append("M104/M109 S values: %s" % sorted(sets))
    unchecked = [defined[i]["slot"] for i in range(len(defined)) if i not in checked]
    if probs:
        return "FAIL", "; ".join(probs)
    if unchecked:
        return "OBSERVE", ("no per-tool temperature evidence for %s (no header value or "
                           "attributable M104/M109 value found, or no spool window); %s" % (", ".join(unchecked), "; ".join(notes)))
    return "PASS", "; ".join(notes)


class _IgnoreInterrupts:
    """Ignore SIGINT/SIGTERM while cleanup runs, so a second Ctrl-C cannot skip the deletes."""
    def __enter__(self):
        self.old = {}
        for sig in (signal.SIGINT, signal.SIGTERM):
            try:
                self.old[sig] = signal.signal(sig, signal.SIG_IGN)
            except (ValueError, OSError):
                pass
        return self

    def __exit__(self, *a):
        for sig, h in self.old.items():
            try:
                signal.signal(sig, signal.SIG_DFL if h is None else h)
            except (ValueError, OSError):
                pass
        return False


def cleanup_slicer(sc, css, created, open_jobs):
    """Delete the projects this run created and cancel its unfinished slice jobs. If the
    slicer client is dead (for example after a timeout killed it) a fresh slicer client is
    spawned just for this. Only recorded ids are touched."""
    if not created and not open_jobs:
        return
    with _IgnoreInterrupts():
        client, spawned = sc, None
        if client is None or not client.alive or client.p.poll() is not None:
            try:
                spawned = client = SlicerClient(css)
                log("  cleanup: slicer client was dead; respawned one to clean up")
            except BaseException as ex:
                log("  cleanup: could not respawn the slicer client (%s); projects %s were NOT deleted"
                    % (redact(repr(ex)), ", ".join(created)))
                return
        try:
            for job in list(open_jobs):
                try:
                    ce, ct = client.call("get_slice_status", {"job_id": job, "cancel": True}, timeout=30)
                    # A respawned client has no memory of the dead client's jobs, so not_found is
                    # expected here and is informational, not an error. The deletes below still run.
                    if ce and "not_found" in str(ct).lower():
                        log("  cleanup: slice job %s not found (info: unknown to this client, nothing to cancel)" % job)
                    else:
                        log("  cleanup: cancel slice job %s %s" % (job, "FAILED " + redact(ct[:120]) if ce else "requested"))
                except Exception as ex:
                    log("  cleanup: cancel slice job %s raised %s" % (job, redact(str(ex))))
            for pid in created:
                try:
                    e, t = client.call("delete_project", {"project": pid, "confirm": pid})
                    log("  cleanup: delete_project %s %s" % (pid, "FAILED " + redact(t[:120]) if e else "ok"))
                except Exception as ex:
                    log("  cleanup: delete_project %s raised %s" % (pid, redact(str(ex))))
        finally:
            if spawned is not None:
                spawned.close()


def run(args, res, report):
    """Run the checks, adding rows to res (created by main, so rows survive any
    exception) and notes to report."""
    expect = DEFAULT_EXPECT
    if args.expect_json:
        with open(args.expect_json, encoding="utf-8") as f:
            expect = json.load(f)
    unit_id = args.unit or expect.get("unit", "T1")
    report.update({"started": time.strftime("%Y-%m-%dT%H:%M:%S"), "printer": args.printer, "notes": {}})
    k2 = expand(os.environ.get("K2_BIN", exe_default("~/.creality-k2-mcp/bin/creality-k2-mcp")))
    css = expand(os.environ.get("CSS_BIN", exe_default("~/.creality-slicer-mcp/bin/creality-slicer-mcp")))
    for label, exe in (("K2_BIN", k2), ("CSS_BIN", css)):
        if not (os.path.isfile(exe) and os.access(exe, os.X_OK)):
            raise Abort("%s binary not found or not executable: %s" % (label, exe))

    pc = None
    sc = None
    created = []
    open_jobs = []   # slice job ids not yet known to be finished or cancelled
    tmp = tempfile.mkdtemp(prefix="acc-printer-")
    try:
        pc = PrinterClient(k2)
        sc = SlicerClient(css)
        ptools = pc.list_tools()
        stools = sc.list_tools()
        log("printer server tools and arguments:")
        for n in sorted(ptools):
            log("  %-26s %s%s" % (n, ",".join(pc.props(n)), "" if n in PRINTER_ALLOWLIST else "   (NOT callable by this script)"))
        log("slicer tools used and arguments:")
        for n in ("create_project", "add_model", "manage_plates", "describe_setting", "slice_project", "get_slice_status", "delete_project"):
            log("  %-26s %s" % (n, ",".join(sc.props(n)) if n in stools else "MISSING"))

        # fail fast on missing needed tools
        need_p = ["list_printers", "get_printer_status", "get_filaments", "list_filament_catalog", "inspect_local_gcode"]
        need_s = ["create_project", "add_model", "manage_plates", "slice_project", "delete_project"]
        miss = ["printer:" + n for n in need_p if n not in ptools] + ["slicer:" + n for n in need_s if n not in stools]
        if miss:
            raise Abort("needed tools missing: " + ", ".join(miss))

        # safety rule 1b: control-like tools registered (known camera/discovery tools are fine;
        # none outside the allowlist is ever called)
        bad = sorted(n for n in ptools if control_like(n))
        if bad:
            res.add("safety_tools", "FAIL", "unexpected control tool registered: " + ", ".join(bad) + " (not called)")
        else:
            res.add("safety_tools", "PASS", "no control-like tool outside the allowlist (%d tools registered, %d allowlisted used)"
                    % (len(ptools), len(PRINTER_ALLOWLIST & set(ptools))))

        # ---- 1 connectivity + safety rule 2 (allow_control false)
        err, txt = pc.call("list_printers")
        data, body = parse_reply(txt)
        if err:
            raise Abort("list_printers failed: " + redact(txt[:300]))
        plist = data.get("printers") or find_key(data, ["printers"]) or []
        me = None
        if args.printer is None:
            cands = [p for p in (plist if isinstance(plist, list) else []) if isinstance(p, dict)]
            if len(cands) == 1:
                args.printer = str(cands[0].get("id") or cands[0].get("name") or cands[0].get("printer_id") or "")
                log("  --printer not given: using the only registered printer %r" % args.printer)
                report["printer"] = args.printer
            else:
                ids = [str(p.get("id") or p.get("name") or p.get("printer_id") or "?") for p in cands]
                raise Abort("--printer is required unless exactly one printer is registered; registered ids: %s"
                            % (", ".join(ids) if ids else "(none)"))
        for p in plist if isinstance(plist, list) else []:
            if isinstance(p, dict) and args.printer in (p.get("id"), p.get("name"), p.get("printer_id")):
                me = p
        if me is None:
            raise Abort("printer %r not found in list_printers" % args.printer)
        ac = me.get("allow_control")
        if ac is not False:
            raise Abort("SAFETY: list_printers shows allow_control=%r for %s (must be false); aborting before any other printer call"
                        % (ac, args.printer))
        printer_id = me.get("id") or args.printer
        reach = me.get("reachable")
        report["notes"]["printer_entry"] = {k: v for k, v in me.items() if not re.search(r"key|token|secret|pass", str(k), re.I)}
        res.add("connectivity", "PASS" if reach is True else "FAIL",
                "reachable=%r allow_control=false host=%s" % (reach, me.get("host") or me.get("address") or me.get("ip") or "?"))

        # ---- 2 state
        def status_snapshot():
            e, t = pc.call("get_printer_status", printer_args(pc, "get_printer_status", printer_id))
            d, _b = parse_reply(t)
            snap = {
                "error": e,
                "activity_state": find_key(d, ["activity_state"]),
                "bucket": find_key(d, ["bucket"]),
                "gating_class": find_key(d, ["gating_class"]),
                "job_filename": find_key(d.get("job") if isinstance(d.get("job"), dict) else d, ["filename", "file", "file_name"]),
                "temps": {p: v for p, v in find_all_keys(d, lambda k, v: "temp" in k.lower() and not isinstance(v, (dict, list)))
                          if re.search(r"nozzle|bed|extruder|hotend", p, re.I)},
            }
            return snap, t

        before, t = status_snapshot()
        if before["error"]:
            res.add("state", "FAIL", "get_printer_status returned an error: " + redact(t[:200]))
        elif before["activity_state"] is None:
            res.add("state", "FAIL", "could not find activity_state in get_printer_status reply")
        else:
            res.add("state", "OBSERVE", "activity_state=%s bucket=%s gating_class=%s job=%s temps=%s" % (
                before["activity_state"], before["bucket"], before["gating_class"], before["job_filename"], before["temps"]))
            if str(before["activity_state"]).lower() == "printing":
                res.add("state_busy", "OBSERVE", "printer is printing; all remaining checks continue read-only")
        report["notes"]["status_before"] = before

        # ---- 3 cfs spools
        e, t = pc.call("get_filaments", printer_args(pc, "get_filaments", printer_id))
        fdata, _b = parse_reply(t)
        units, side = parse_slots(fdata)
        spools_all = {}  # slot -> dict
        struct = []
        if e or not isinstance(units, list) or not units:
            struct.append("no units[] in get_filaments reply" if not e else "error: " + t[:200])
        else:
            for u in units:
                slots = u.get("slots") if isinstance(u, dict) else None
                if not isinstance(slots, list):
                    struct.append("unit without slots[]")
                    continue
                uid = str(u.get("id") or u.get("unit") or u.get("name") or "")
                for s in slots:
                    if not isinstance(s, dict) or not s.get("slot"):
                        struct.append("slot entry without slot id")
                        continue
                    s = dict(s)
                    s["_unit"] = uid or str(s["slot"])[:2]
                    spools_all[str(s["slot"])] = s
        if struct:
            res.add("cfs_spools", "FAIL", "; ".join(struct))
        else:
            res.add("cfs_spools", "PASS", "%d slots parsed across %d unit(s); side_spool %s"
                    % (len(spools_all), len(units), "present" if side else "absent"))
            desc = []
            for sid, s in sorted(spools_all.items()):
                desc.append("%s:%s" % (sid, ("%s/%s/%s-%sC" % (s.get("material"), s.get("catalog_id"), s.get("nozzle_min_c"), s.get("nozzle_max_c"))
                                            if is_defined(s) else "undefined")))
            res.add("cfs_layout", "OBSERVE", " ".join(desc))
            for sid, ex in (expect.get("slots") or {}).items():
                s = spools_all.get(sid)
                if s is None:
                    res.add("cfs_expect_" + sid, "OBSERVE", "slot not reported")
                    continue
                diffs = slot_diffs(s, ex)
                res.add("cfs_expect_" + sid, "OBSERVE", "matches expectation" if not diffs else "MISMATCH " + "; ".join(diffs))
            es = expect.get("side_spool")
            if es:
                if not isinstance(side, dict):
                    res.add("cfs_expect_side", "OBSERVE", "side_spool absent or not a map: %r" % (side,))
                else:
                    def _sv(k, v):
                        return norm_catalog_id(v) if k == "catalog_id" else v
                    diffs = ["%s=%s (expected %s)" % (k, side.get(k), v) for k, v in es.items()
                             if str(_sv(k, side.get(k))) != str(_sv(k, v))]
                    res.add("cfs_expect_side", "OBSERVE", "matches expectation" if not diffs else "MISMATCH " + "; ".join(diffs))
        report["notes"]["slots"] = {k: {kk: vv for kk, vv in v.items() if kk != "_unit"} for k, v in spools_all.items()}

        # ---- 4/5/6 slicer handoff, temps, local gcode parse
        defined = sorted(unit_slots(spools_all, unit_id), key=lambda s: str(s["slot"]))
        gcode_for_inspect = None
        if len(defined) < 1:
            res.add("handoff", "FAIL", "no defined slots in unit %s to build a project from" % unit_id)
        else:
            allowed = spool_keys(sc)

            def spool_in(s):
                d = {"slot": str(s["slot"]), "material": s.get("material")}
                for k_out, k_in in (("catalog_id", "catalog_id"), ("colour", "color"), ("status", "status"), ("name", "name")):
                    v = s.get(k_in)
                    if v is None and k_in == "color":
                        v = s.get("colour")
                    if v is not None and v != "":
                        d[k_out] = norm_catalog_id(v) if k_out == "catalog_id" else v
                # only keys the slicer's input schema (or docs/tools.md) knows
                return {k: v for k, v in d.items() if k in allowed}

            cube = os.path.join(tmp, "cube20.stl")
            write_cube(cube, 20.0)

            def cancel_job(job):
                """Cancel this run's own slice job (slicer side only)."""
                if not job or not sc.alive:
                    return  # a dead client: the final cleanup respawns one and cancels open_jobs
                try:
                    ce, ct = sc.call("get_slice_status", {"job_id": job, "cancel": True}, timeout=30)
                    log("  cleanup: cancel slice job %s %s" % (job, "FAILED " + redact(ct[:120]) if ce else "requested"))
                    if not ce:
                        untrack_job(open_jobs, job)
                    time.sleep(2)
                except Exception as ex:
                    log("  cleanup: cancel slice job %s raised %s" % (job, ex))

            def by_object_value():
                """Plain key 'by object' of print_sequence (describe_setting, slicer side only; only the key
                before any ':' or ' (' of an enum line is used, never its display text)."""
                val = "by object"
                try:
                    ed, et = sc.call("describe_setting", {"key": "print_sequence"})
                    if not ed:
                        dd, _ = parse_reply(et)
                        en = find_key(dd, ["enum", "values", "options"])
                        cands = list(en.keys()) if isinstance(en, dict) else (en if isinstance(en, list) else [])
                        for c in cands:
                            c = c.get("value") if isinstance(c, dict) else c
                            k = enum_key(c)
                            if k and "object" in k.lower():
                                val = k
                                break
                except Exception as ex:
                    log("  describe_setting print_sequence raised %s; using %r" % (ex, val))
                return val

            def slice_and_wait(pid):
                """Slice and poll (get_slice_status only) until a handoff exists, a terminal state or an
                error appears, or the deadline passes. Returns (front, text, error_or_None). A missing
                state is never treated as done. On any exception or timeout the run's own job is cancelled."""
                sa = {"project": pid}
                ar = sc.pick("slice_project", "arrange")
                if ar:
                    sa[ar] = True  # by object needs ~64 mm spacing; no explicit positions are given
                else:
                    log("  NOTE: slice_project has no 'arrange' parameter in its schema; by-object spacing cannot be requested")
                bg = sc.pick("slice_project", "background")
                if bg:
                    sa[bg] = True
                else:
                    w = sc.pick("slice_project", "wait")
                    if w:
                        sa[w] = 60
                job = None
                no_arrange_note = "" if ar else (" (slice_project's schema has no 'arrange' parameter, so the by-object check "
                                                 "could not request spacing; the failure may be an overlap, not a handoff bug)")
                try:
                    e3, t3 = sc.call("slice_project", sa, timeout=120)
                    deadline = time.time() + SLICE_DEADLINE_S
                    sw = sc.pick("get_slice_status", "wait")
                    while True:
                        d3, _ = parse_reply(t3)
                        job = track_job(open_jobs, d3.get("job_id")) or job
                        if e3:
                            return d3, t3, "slice failed: " + redact(t3[:300]) + no_arrange_note
                        ho = d3.get("handoff")
                        if isinstance(ho, list) and ho:
                            untrack_job(open_jobs, job)
                            return d3, t3, None
                        state = str(d3.get("state") or "").lower()
                        if state in SLICE_TERMINAL_STATES:
                            untrack_job(open_jobs, job)
                            return d3, t3, "slice ended in state %r without a handoff" % state + no_arrange_note
                        if not job or "get_slice_status" not in stools:
                            return d3, t3, "no handoff and no job_id to poll (state=%r)" % (state or None)
                        if time.time() > deadline:
                            cancel_job(job)
                            return d3, t3, "slice did not finish within %ds (state=%r); job cancelled" % (SLICE_DEADLINE_S, state or None)
                        pa = {"job_id": job}
                        if sw:
                            pa[sw] = 30
                        else:
                            time.sleep(5)
                        e3, t3 = sc.call("get_slice_status", pa, timeout=120)
                except BaseException:
                    cancel_job(job)
                    raise

            def build_and_slice(order, tag):
                spools = [spool_in(s) for s in order]
                name = PROJECT_PREFIX + tag + "-" + str(int(time.time()))
                e1, t1 = sc.call("create_project", {"name": name, "printer": args.printer_profile, "spools": spools})
                d1, _ = parse_reply(t1)
                # the id comes ONLY from the front matter key "project", and is only ever
                # stored for deletion when it carries this script's prefix
                pid = d1.get("project")
                pid = str(pid) if pid is not None else None
                if pid and pid.startswith(PROJECT_PREFIX):
                    created.append(pid)
                else:
                    if pid:
                        log("  WARNING: project id %r lacks the %r prefix: not stored, NOT deleted by this run" % (pid, PROJECT_PREFIX))
                    pid = None
                if e1 or not pid:
                    return None, "create_project failed or gave no %s project id: %s" % (PROJECT_PREFIX, redact(t1[:300]))
                fils = d1.get("filaments") if isinstance(d1.get("filaments"), list) else []
                for i, s in enumerate(order):
                    e2, t2 = sc.call("add_model", {"project": pid, "path": cube, "filament": i + 1})
                    if e2:
                        return None, "add_model(filament=%d) failed: %s" % (i + 1, redact(t2[:300]))
                # ABS + PLA by layer is refused by the slicer (FILAMENTS_DIFFERENT_TEMP), so print by object
                e4, t4 = sc.call("manage_plates", {"project": pid, "action": "set", "plate": 1,
                                                   "values": {"print_sequence": by_object_value()}})
                if e4:
                    return None, "manage_plates print_sequence by object failed: %s" % redact(t4[:300])
                d3, t3, err = slice_and_wait(pid)
                if err:
                    return None, err
                return {"pid": pid, "create": d1, "filaments": fils, "slice": d3, "slice_text": t3}, None

            def check_handoff(tag, order, out):
                tools = None
                sm = None
                ho = out["slice"].get("handoff")
                if isinstance(ho, list) and ho and isinstance(ho[0], dict):
                    tools = ho[0].get("tools")
                    sm = ho[0].get("slot_map")
                if not isinstance(tools, list):
                    res.add("handoff_" + tag, "FAIL", "no handoff[0].tools in slice reply")
                    return None
                probs = []
                if any(not isinstance(x, dict) for x in tools):
                    probs.append("handoff tools contain non-map entries")
                    tools = [x if isinstance(x, dict) else {} for x in tools]
                if len(tools) != len(order):
                    probs.append("tools=%d spools=%d" % (len(tools), len(order)))
                for i, s in enumerate(order[:len(tools)]):
                    t_ = tools[i]
                    if str(t_.get("spool_slot") or "") not in ("", str(s["slot"])):
                        probs.append("tool %d spool_slot=%s expected %s" % (i, t_.get("spool_slot"), s["slot"]))
                    ty = str(t_.get("type") or "").upper()
                    if ty and str(s.get("material")).upper() not in ty and ty not in str(s.get("material")).upper():
                        probs.append("tool %d type=%s expected %s" % (i, ty, s.get("material")))
                if not isinstance(sm, list):
                    probs.append("slot_map absent")
                else:
                    got = [(m.get("filament"), str(m.get("slot"))) for m in sm if isinstance(m, dict)]
                    want = [(i, str(s["slot"])) for i, s in enumerate(order)]
                    if got != want:
                        probs.append("slot_map %s expected %s" % (got, want))
                res.add("handoff_" + tag, "FAIL" if probs else "PASS",
                        "; ".join(probs) if probs else "tools in spool order, slot_map %s" % [(i, str(s["slot"])) for i, s in enumerate(order)])
                # preset match per spool
                if tag == "forward":
                    for i, s in enumerate(order):
                        fm = out["filaments"][i] if i < len(out["filaments"]) and isinstance(out["filaments"][i], dict) else {}
                        match = str(fm.get("match") or "").lower()
                        cid = norm_catalog_id(s.get("catalog_id")) or ""
                        if not match:
                            res.add("preset_match_" + str(s["slot"]), "OBSERVE", "no match field in create_project reply")
                        elif cid in EXACT_PRESET_IDS:
                            res.add("preset_match_" + str(s["slot"]), "PASS" if match == "exact" else "FAIL",
                                    "catalog %s match=%s preset=%s (exact expected)" % (cid, match, fm.get("preset")))
                        else:
                            res.add("preset_match_" + str(s["slot"]), "OBSERVE", "catalog %s match=%s preset=%s" % (cid, match, fm.get("preset")))
                return tools

            res.add("by_layer_refused", "OBSERVE",
                    "Creality Print refuses ABS + PLA printed by layer (slicer_error FILAMENTS_DIFFERENT_TEMP, "
                    "exit -62: nozzle temperatures too far apart); handoff checks print by object with arrange true")
            out1, err1 = build_and_slice(defined, "forward")
            if err1:
                res.add("handoff", "FAIL", err1)
            else:
                tools1 = check_handoff("forward", defined, out1)
                ho = out1["slice"].get("handoff") or [{}]
                gp = ho[0].get("gcode_path") if isinstance(ho[0], dict) else None
                gcode_for_inspect = gp if gp and os.path.isfile(gp) else None
                # 5 temperature window
                if gp and os.path.isfile(gp):
                    hdr, init, sets = tool_temps_from_gcode(gp)
                    tw_status, tw_note = temp_window_verdict(defined, hdr, init, sets)
                    res.add("temp_window", tw_status, tw_note)
                else:
                    res.add("temp_window", "OBSERVE", "gcode_path missing or not a local file: %r" % gp)

            # reversed variant
            if len(defined) > 1:
                out2, err2 = build_and_slice(list(reversed(defined)), "reversed")
                if err2:
                    res.add("handoff_reversed", "FAIL", err2)
                else:
                    check_handoff("reversed", list(reversed(defined)), out2)
            else:
                res.add("handoff_reversed", "OBSERVE", "only one defined spool; reversed variant skipped")

        # ---- 6 inspect_local_gcode
        if gcode_for_inspect:
            ia = printer_args(pc, "inspect_local_gcode", printer_id)
            pk = pc.pick("inspect_local_gcode", "path", "file", "gcode_path", "filename")
            if pk:
                ia[pk] = gcode_for_inspect
                e6, t6 = pc.call("inspect_local_gcode", ia)
                d6, b6 = parse_reply(t6)
                verdict = find_key(d6, ["verdict", "printable", "valid", "ok", "status", "result"])
                warns = find_key(d6, ["warnings", "issues", "problems"])
                if e6:
                    res.add("inspect_gcode", "OBSERVE", "tool error: " + redact(t6[:300]))
                else:
                    res.add("inspect_gcode", "OBSERVE", "verdict=%r warnings=%r" % (verdict, warns))
                    if not d6:
                        res.add("inspect_gcode_text", "OBSERVE", redact(b6[:400]).replace("\n", " | "))
            else:
                res.add("inspect_gcode", "OBSERVE", "no path-like argument in schema: %s" % pc.props("inspect_local_gcode"))
        else:
            res.add("inspect_gcode", "OBSERVE", "skipped: no sliced G-code file available")

        # ---- 7 catalog
        ca = printer_args(pc, "list_filament_catalog", printer_id)
        bk = pc.pick("list_filament_catalog", "brand")
        mk = pc.pick("list_filament_catalog", "material", "type")
        if bk:
            ca[bk] = "Creality"
        if mk:
            ca[mk] = "ABS"
        e7, t7 = pc.call("list_filament_catalog", ca)
        if e7:
            res.add("catalog", "OBSERVE", "tool error: " + redact(t7[:300]))
        else:
            found = re.search(r"(?<![0-9])03001(?![0-9])", t7) is not None  # id kept as a 5-char string
            res.add("catalog", "PASS" if found else "OBSERVE",
                    "catalog id 03001 %s (filters brand=%s material=%s)" % ("present" if found else "NOT found", bk, mk))

        # ---- 8 read-only evidence
        after, _t = status_snapshot()
        same_job = before["job_filename"] == after["job_filename"]
        same_state = before["activity_state"] == after["activity_state"]
        res.add("readonly_evidence", "OBSERVE",
                "job.filename %s -> %s (%s); activity_state %s -> %s (%s); printer tools called: %s" % (
                    before["job_filename"], after["job_filename"], "unchanged" if same_job else "CHANGED",
                    before["activity_state"], after["activity_state"], "unchanged" if same_state else "CHANGED",
                    ", ".join(pc.calls)))
        report["notes"]["status_after"] = after
    finally:
        # rule 5: always delete the projects this run created (and cancel open jobs)
        cleanup_slicer(sc, css, created, open_jobs)
        for c in (pc, sc):
            if c is not None:
                c.close()
        try:
            for f in os.listdir(tmp):
                os.remove(os.path.join(tmp, f))
            os.rmdir(tmp)
        except OSError:
            pass
        report["checks"] = res.rows


def execute(args, runner, res, report):
    """Run runner(args, res, report), turning any failure into a FAIL row, then
    ALWAYS print the table and write the JSON report. Returns the exit code."""
    code = 0
    try:
        runner(args, res, report)
    except SafetyError as ex:
        log("SAFETY STOP: %s" % ex)
        res.add("safety", "FAIL", str(ex))
        code = 2
    except Abort as ex:
        log("ABORT: %s" % redact(str(ex)))
        res.add("abort", "FAIL", str(ex))
        code = 2
    except KeyboardInterrupt:
        log("INTERRUPTED")
        res.add("error", "FAIL", "interrupted")
        code = 1
    except Exception as ex:
        log("ERROR: %s" % redact(repr(ex)))
        res.add("error", "FAIL", repr(ex))
        code = 1
    report["checks"] = res.rows

    log("")
    log("%-22s %-8s %s" % ("CHECK", "RESULT", "NOTE"))
    for r in res.rows:
        log("%-22s %-8s %s" % (r["check"], r["status"], r["note"]))
    nf = sum(1 for r in res.rows if r["status"] == "FAIL")
    log("")
    log("%d PASS, %d FAIL, %d OBSERVE" % (sum(1 for r in res.rows if r["status"] == "PASS"), nf,
                                         sum(1 for r in res.rows if r["status"] == "OBSERVE")))
    if args.report:
        try:
            with open(args.report, "w", encoding="utf-8") as f:
                json.dump(redact_obj(report), f, indent=2)
            log("report written to %s" % args.report)
        except Exception as ex:
            log("could not write report: %s" % ex)
    return code or (1 if nf else 0)


def enum_key(text):
    """Key of an enum line: the part before any ':' or ' (', stripped ('by object: By object' -> 'by object')."""
    if not isinstance(text, str):
        return None
    return text.split(":", 1)[0].split(" (", 1)[0].strip()


def selftest():
    """No server, no network, no printer."""
    fails = []

    def check(label, ok):
        log("  selftest %-52s %s" % (label, "ok" if ok else "FAILED"))
        if not ok:
            fails.append(label)

    # allowlist at the lowest level: raises before anything could be sent (no process exists)
    pc = PrinterClient.__new__(PrinterClient)
    pc._last = 0.0
    pc.calls = []
    pc.label = "printer"
    for label, fn in (("call", lambda: pc.call("start_print", {})),
                      ("_call", lambda: pc._call("start_print", {})),
                      ("req", lambda: pc.req("tools/call", {"name": "start_print", "arguments": {}}))):
        try:
            fn()
            check("allowlist blocks start_print via %s" % label, False)
        except SafetyError:
            check("allowlist blocks start_print via %s" % label, True)
    check("allowlist recorded no call", pc.calls == [])

    for n in ("start_recording", "stop_recording", "delete_recording", "open_camera_view",
              "get_camera_snapshot", "list_recordings", "discover_printers", "get_printer_status"):
        check("control_like(%s) is False" % n, not control_like(n))
    for n in ("start_print", "pause_print", "resume_print", "cancel_print", "upload_gcode_file",
              "delete_gcode_file", "exclude_object", "set_led", "move_axis"):
        # exclude_object has no control word in its name: it is only blocked by the allowlist
        if n == "exclude_object":
            check("exclude_object not allowlisted", n not in PRINTER_ALLOWLIST)
        else:
            check("control_like(%s) is True" % n, control_like(n))

    d, _ = parse_reply("---\nproject: acc-printer-x\ncatalog_id: 03001\nn: 5\nf: 1.5\n---\nbody")
    check("leading-zero id stays a string", d.get("catalog_id") == "03001")
    check("plain ints and floats still parse", d.get("n") == 5 and d.get("f") == 1.5)
    check("norm_catalog_id(3001) == '03001'", norm_catalog_id(3001) == "03001")
    check("norm_catalog_id('3001') == '03001'", norm_catalog_id("3001") == "03001")
    check("norm_catalog_id('03001') == '03001'", norm_catalog_id("03001") == "03001")
    check("norm_catalog_id(None) is None", norm_catalog_id(None) is None)

    # redaction keeps JSON valid and the report file readable
    red = redact_obj({"token": "abc", "n": {"api_key": "k", "ok": "x", "items": [{"password": "p"}, "Bearer: zz"]}})
    check("redact_obj hides secret keys", red["token"] == "<redacted>" and red["n"]["api_key"] == "<redacted>"
          and red["n"]["items"][0]["password"] == "<redacted>" and red["n"]["ok"] == "x")
    tmpr = tempfile.mkdtemp(prefix="acc-printer-selftest-")
    rpp = os.path.join(tmpr, "r.json")
    try:
        def secret_runner(args, res, report):
            report["notes"] = {"token": "abc", "inner": {"secret": "s", "msg": 'x "token": "abc" y'}}
            res.add("c", "PASS", 'note with "token": "abc"')
        res2, rep2 = Results(), {}
        execute(argparse.Namespace(report=rpp), secret_runner, res2, rep2)
        try:
            with open(rpp, encoding="utf-8") as f:
                back = json.load(f)
            check("report with secret-like key is valid JSON", back["notes"]["token"] == "<redacted>"
                  and "abc" not in json.dumps(back) and bool(back["checks"]))
        except Exception:
            check("report with secret-like key is valid JSON", False)
    finally:
        try:
            os.remove(rpp)
        except OSError:
            pass
        try:
            os.rmdir(tmpr)
        except OSError:
            pass

    check("is_defined: material, no status key", is_defined({"slot": "T1A", "material": "PLA"}))
    check("is_defined: material, status undefined", not is_defined({"material": "PLA", "status": "undefined"}))
    check("is_defined: no material", not is_defined({"slot": "T1B", "status": "defined"}))
    sp = {"T1A": {"slot": "T1A", "material": "ABS", "_unit": "unit-1"},
          "T1B": {"slot": "T1B", "_unit": "unit-1"},
          "T2A": {"slot": "T2A", "material": "PLA", "_unit": "unit-2"}}
    check("unit fallback to slot prefix", [s["slot"] for s in unit_slots(sp, "T1")] == ["T1A"])
    sp["T1A"]["_unit"] = "T1"
    check("unit literal match still works", [s["slot"] for s in unit_slots(sp, "T1")] == ["T1A"])

    # expect-json slots lacking material/catalog_id must not raise
    try:
        d1 = slot_diffs({"slot": "T1A", "material": "ABS"}, {"defined": True})
        d2 = slot_diffs({"slot": "T1A", "material": "ABS", "catalog_id": 3001}, {"material": "ABS", "catalog_id": "03001"})
        d3 = slot_diffs({"slot": "T1A", "material": "PLA"}, {"material": "ABS"})
        ok = d1 == [] and d2 == [] and len(d3) == 1
    except KeyError:
        ok = False
    check("expect slot without material/catalog_id does not raise", ok)
    check("redact keeps plain text", redact("hello") == "hello")

    oj = []
    j = track_job(oj, 42)
    check("track_job stores numeric id as str", oj == ["42"] and j == "42")
    track_job(oj, "42")
    check("track_job does not duplicate", oj == ["42"])
    untrack_job(oj, 42)
    check("untrack_job removes numeric id", oj == [])
    track_job(oj, 7)
    untrack_job(oj, "7")
    check("untrack_job removes str id", oj == [])
    check("track_job ignores empty id", track_job(oj, None) is None and oj == [])
    nowin = [{"slot": "T1A", "material": "PLA"}, {"slot": "T1B", "material": "ABS"}]
    st, _ = temp_window_verdict(nowin, None, None, {220.0, 250.0})
    check("temp_window: no spool windows is not FAIL", st == "OBSERVE")
    win = [{"slot": "T1A", "material": "PLA", "nozzle_min_c": 190, "nozzle_max_c": 230},
           {"slot": "T1B", "material": "ABS", "nozzle_min_c": 240, "nozzle_max_c": 270}]
    st, _ = temp_window_verdict(win, [210, 255], None, {210.0, 255.0})
    check("temp_window: values inside windows PASS", st == "PASS")
    st, _ = temp_window_verdict(win, [210, 255], None, {300.0})
    check("temp_window: value in no window FAIL", st == "FAIL")
    # an M104 before a tool's T<n> select is the NEXT tool's preheat: never judged as printed, no spurious FAIL
    tmpg = tempfile.mkdtemp(prefix="acc-printer-selftest-")
    gpath = os.path.join(tmpg, "t.gcode")
    try:
        with open(gpath, "w") as fh:
            fh.write("; nozzle_temperature = 210,255\nM104 S0\nSTART_PRINT EXTRUDER_TEMP=210 BED_TEMP=50\nM104 S300\nT0\n"
                     "M104 S210\n;LAYER_CHANGE\nM104 S300\nT1\nM104 S255\n;LAYER_CHANGE\n")
        gh, gi, gs = tool_temps_from_gcode(gpath)
        check("tool_temps: preheats before a select are excluded", gs == {210.0, 255.0})
        st, _ = temp_window_verdict(win, gh, gi, gs)
        check("temp_window: preheat before a select is not a FAIL", st == "PASS")
        st, _ = temp_window_verdict(win, gh, gi, gs | {300.0})
        check("temp_window: out-of-window value after a select is still FAIL", st == "FAIL")
    finally:
        try:
            os.remove(gpath)
            os.rmdir(tmpg)
        except OSError:
            pass

    for line in ("by object: By object", "by object (By object)", "by object"):
        check("enum_key(%r) == 'by object'" % line, enum_key(line) == "by object")

    # Results always written, even when the runner raises after adding a row
    tmpd = tempfile.mkdtemp(prefix="acc-printer-selftest-")
    rp = os.path.join(tmpd, "report.json")
    try:
        def fake_runner(args, res, report):
            res.add("early_row", "PASS", "added before the failure")
            raise RuntimeError("fake failure")

        ns = argparse.Namespace(report=rp)
        res, report = Results(), {}
        code = execute(ns, fake_runner, res, report)
        check("fake exception gives exit code 1", code == 1)
        try:
            with open(rp, encoding="utf-8") as f:
                rows = json.load(f).get("checks", [])
        except Exception:
            rows = []
        names = [r.get("check") for r in rows]
        check("report written with earlier row and error row", "early_row" in names and "error" in names)
    finally:
        try:
            os.remove(rp)
        except OSError:
            pass
        try:
            os.rmdir(tmpd)
        except OSError:
            pass
    log("selftest: %s" % ("FAILED (%d)" % len(fails) if fails else "all passed"))
    return 1 if fails else 0


def main():
    ap = argparse.ArgumentParser(description="Read-only printer acceptance test (never prints).")
    ap.add_argument("--printer", default=None,
                    help="printer id (default: the only registered printer, else abort listing the ids)")
    ap.add_argument("--printer-profile", default="Creality K2 Plus 0.4 nozzle")
    ap.add_argument("--unit", default=None, help="CFS unit to build the project from (default from expectation, T1)")
    ap.add_argument("--report", default=None, help="write a JSON report here")
    ap.add_argument("--expect-json", default=None)
    ap.add_argument("--selftest", action="store_true", help="run offline self checks (no server, network or printer) and exit")
    args = ap.parse_args()
    if args.selftest:
        return selftest()
    # SIGTERM behaves like Ctrl-C so the cleanup (delete projects, kill own children) runs.
    # The window between installing this and execute()'s try block is a few bytecodes and no
    # project, process or job exists yet, so an interrupt there leaves nothing to clean up.
    def _term(signum, frame):
        raise KeyboardInterrupt()
    try:
        signal.signal(signal.SIGTERM, _term)
    except (ValueError, OSError):
        pass
    return execute(args, run, Results(), {"checks": []})


if __name__ == "__main__":
    sys.exit(main())
