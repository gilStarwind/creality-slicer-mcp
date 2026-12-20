#!/usr/bin/env bash
# Build creality-slicer-mcp from this checkout and install it locally.
# For people building from source (macOS, Apple silicon).
set -euo pipefail

BIN_NAME="creality-slicer-mcp"
DRY_RUN=0

usage() {
  cat <<USAGE
Usage: scripts/install-local.sh [--dry-run] [--help]

Builds ${BIN_NAME} from the current checkout, smoke-tests it, and installs it
to \${CSS_INSTALL_DIR:-\$HOME/.creality-slicer-mcp/bin}/${BIN_NAME}.

  --dry-run   Build and test in a temp dir, print what would be installed,
              install nothing.
  --help      Show this help.

The build carries no version override, so it reports "dev" and the built-in
updater never replaces it. The previous binary is kept as ${BIN_NAME}.prev
(one backup, overwritten each run). No other file in the install dir is
touched and no running process is stopped.
USAGE
}

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "error: unknown argument: $arg" >&2; usage >&2; exit 2 ;;
  esac
done

die() { echo "error: $*" >&2; exit 1; }

# (1) Repo root and branch checks.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"
git rev-parse --git-dir >/dev/null 2>&1 || die "not a git checkout: $REPO_ROOT"
BRANCH="$(git symbolic-ref --short -q HEAD || true)"
[ -n "$BRANCH" ] || die "HEAD is detached; check out a branch first"
SHORT="$(git rev-parse --short HEAD)"
FULL="$(git rev-parse HEAD)"
echo "Building from branch ${BRANCH} at ${SHORT}"
if [ -n "$(git status --porcelain)" ]; then
  echo "warning: the working tree has uncommitted changes; the binary will be marked vcs.modified=true" >&2
fi

# (2) Find go.
GO=""
if command -v go >/dev/null 2>&1; then
  GO="$(command -v go)"
else
  for c in /opt/homebrew/bin/go /usr/local/go/bin/go; do
    if [ -x "$c" ]; then GO="$c"; break; fi
  done
fi
[ -n "$GO" ] || die "go not found on PATH, /opt/homebrew/bin/go or /usr/local/go/bin/go; install Go first"

# Install location: validate now so bad input fails before any build work.
if [ -n "${CSS_INSTALL_DIR:-}" ]; then
  DEST_DIR="$CSS_INSTALL_DIR"
else
  [ -n "${HOME:-}" ] || die "HOME is empty and CSS_INSTALL_DIR is not set; cannot choose an install dir"
  DEST_DIR="$HOME/.creality-slicer-mcp/bin"
fi
case "$DEST_DIR" in
  /*) ;;
  *) die "install dir must be an absolute path, got: '${DEST_DIR}'" ;;
esac
while [ "${#DEST_DIR}" -gt 1 ] && [ "${DEST_DIR%/}" != "$DEST_DIR" ]; do DEST_DIR="${DEST_DIR%/}"; done
[ "$DEST_DIR" != "/" ] || die "refusing to install into /"
DEST="$DEST_DIR/$BIN_NAME"
PREV="$DEST.prev"

# (8) Temp dir with cleanup.
TMP="$(mktemp -d "${TMPDIR:-/tmp}/css-install.XXXXXX")"
STAGE=""
PSTAGE=""
cleanup() {
  rm -rf "$TMP"
  [ -z "${STAGE:-}" ] || rm -f "$STAGE"
  [ -z "${PSTAGE:-}" ] || rm -f "$PSTAGE"
}
trap cleanup EXIT

# (3) Build. No -ldflags: the binary must report version "dev".
NEW="$TMP/$BIN_NAME"
echo "Building with $GO ..."
CGO_ENABLED=0 "$GO" build -trimpath -o "$NEW" . || die "build failed"
if [ "$(uname -s)" = "Darwin" ]; then
  if [ "$(uname -m)" != "arm64" ]; then
    echo "warning: this machine is $(uname -m), not Apple silicon (arm64); only Apple silicon is supported, continuing anyway" >&2
  fi
  codesign -s - --force "$NEW" || die "ad-hoc codesign failed"
fi

# (4) Smoke test before touching the install.
echo "Smoke-testing the new binary ..."
"$NEW" version >"$TMP/smoke.out" 2>&1 &
SMOKE_PID=$!
( sleep 20; kill "$SMOKE_PID" 2>/dev/null ) 2>/dev/null &
WATCHDOG=$!
SMOKE_RC=0
wait "$SMOKE_PID" 2>/dev/null || SMOKE_RC=$?
pkill -P "$WATCHDOG" 2>/dev/null || true
kill "$WATCHDOG" 2>/dev/null || true
{ wait "$WATCHDOG"; } 2>/dev/null || true
SMOKE_OUT="$(cat "$TMP/smoke.out")"
if [ "$SMOKE_RC" -ne 0 ]; then
  die "smoke test failed (exit $SMOKE_RC, output: ${SMOKE_OUT}); existing install left untouched"
fi
if [ "$SMOKE_OUT" != "dev" ]; then
  die "smoke test: expected version 'dev', got '${SMOKE_OUT}'; existing install left untouched"
fi
echo "  version: ${SMOKE_OUT}"

# Embedded revision.
BUILD_INFO="$("$GO" version -m "$NEW" 2>/dev/null || true)"
EMB_REV="$(printf '%s\n' "$BUILD_INFO" | awk '$1=="build" && $2 ~ /^vcs.revision=/ {sub(/^vcs.revision=/,"",$2); print $2}')"
EMB_MOD="$(printf '%s\n' "$BUILD_INFO" | awk '$1=="build" && $2 ~ /^vcs.modified=/ {sub(/^vcs.modified=/,"",$2); print $2}')"

# (5) Install.
if [ "$DRY_RUN" -eq 1 ]; then
  echo "Dry run: nothing will be installed."
  echo "  would install: $DEST"
  if [ -f "$DEST" ]; then
    echo "  would back up the current binary to: $PREV"
  else
    echo "  no existing binary at $DEST, no backup needed"
  fi
else
  mkdir -p "$DEST_DIR"
  STAGE="$DEST_DIR/.$BIN_NAME.new.$$"
  cp "$NEW" "$STAGE"
  chmod 755 "$STAGE"
  if [ -f "$DEST" ]; then
    PSTAGE="$DEST_DIR/.$BIN_NAME.prev.$$"
    cp -p "$DEST" "$PSTAGE"
    mv -f "$PSTAGE" "$PREV"
  fi
  mv -f "$STAGE" "$DEST"
  echo "Installed: $DEST"
  [ -f "$PREV" ] && echo "Previous binary kept as: $PREV"
fi

# (6) Revision report.
echo
echo "Embedded revision: ${EMB_REV:-unknown} (vcs.modified=${EMB_MOD:-unknown})"
echo "git HEAD:          $FULL"
if [ -n "$EMB_REV" ] && [ "$EMB_REV" = "$FULL" ]; then
  if [ "${EMB_MOD:-}" = "true" ]; then
    echo "Match: revision equals HEAD, but the build included uncommitted changes."
  else
    echo "Match: the binary was built from exactly HEAD."
  fi
else
  echo "MISMATCH: the embedded revision is not HEAD."
fi

if [ "$DRY_RUN" -eq 0 ]; then
  echo
  echo "Running MCP servers keep the old code until your AI client (Claude Desktop or"
  echo "Claude Code) is fully quit and restarted."
  if [ -f "$PREV" ]; then
    printf 'Rollback: mv -f %q %q\n' "$PREV" "$DEST"
  fi
fi

# (7) Read-only list of running processes using the installed path.
echo
echo "Running processes using $DEST (these still run the code they started with):"
FOUND=0
while IFS= read -r line; do
  [ -n "$line" ] || continue
  echo "  $line"
  FOUND=1
done < <(ps -axo pid=,lstart=,command= | CSS_DEST="$DEST" awk -v self="$$" '
  BEGIN { p = ENVIRON["CSS_DEST"]; n = length(p) }
  {
    s = $0
    for (i = 0; i < 6; i++) sub(/^ *[^ ]+/, "", s)
    sub(/^ +/, "", s)
    if ($1 == self) next
    if (s == p || substr(s, 1, n + 1) == p " ") print
  }' || true)
[ "$FOUND" -eq 1 ] || echo "  none"
