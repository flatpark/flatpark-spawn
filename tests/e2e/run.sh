#!/bin/sh
# make e2e: build the payload (Makefile) and a second one of a higher
# version, two test apps without anything of flatpark-spawn in them
# (freedesktop 26.08, GNOME 51); install the apps into a Flatpak user
# directory of the run's own; switch flatpark-spawn on for them with
# `flatpark-spawn enable` from the unpacked tarball, exactly as a user
# would; run the matrix, the levels, the timings and the 0.4 checks
# (switch.sh) in both; remove everything it added, also when it fails.
#
# E2E_KEEP=1 leaves everything for debugging; `run.sh --clean` removes it.
#
# Kept apart from the machine's real state:
#   - the test apps are built under their own ids (org.flatpark.FpsE2E.*)
#     and installed into FLATPAK_USER_DIR=.build/e2e-run/flatpak-user, so
#     their overrides are written to .build/e2e-run/flatpak-user/overrides,
#     never ~/.local/share/flatpak/overrides. The runtimes come from the
#     real installations, which FLATPAK_CONFIG_DIR lists (read only: the
#     real user installation as an extra installation, installations.d);
#   - ROOT is .build/e2e-run/root (FLATPARK_SPAWN_ROOT, which enable also
#     writes into each app's override, so the host agent uses it too):
#     the real ROOT (~/.local/share/flatpak/flatpark-spawn) and the 0.3
#     files (~/.config/flatpark-spawn, ~/.local/state/flatpark-spawn) are
#     never touched. All of these are compared before and after.
# Touches the host only in these places, all removed on exit:
#   files        ~/.local/bin/fps-test-*, ~/.var/app/<test ids>,
#                ~/.cache/fps-test-mise.* and the links mise makes to it in
#                ~/.local/state/mise/tracked-configs,
#                $XDG_RUNTIME_DIR/app/<test ids>, .build/e2e-run,
#                /tmp/fps-e2e-tmpfs-*, $XDG_RUNTIME_DIR/flatpark-spawn if it did
#                not exist (if it did, only the entries of the temporary
#                mise project)
#   --user ref   org.electronjs.Electron2.BaseApp//26.08 in the real user
#                installation, only if it was missing (needed to build)
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd)
WORK=$ROOT/.build/e2e-run
ARCH=$(uname -m)
REMOTE=flatpark-spawn-e2e-run
PREFIX=org.flatpark.FpsE2E
APPS="$PREFIX.Fd $PREFIX.Gnome"
BASEAPP=app/org.electronjs.Electron2.BaseApp/$ARCH/26.08
RUNDIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
HOSTCACHE=$RUNDIR/flatpark-spawn
HOSTBIN=$HOME/.local/bin
TARBALL=${TARBALL:-$(ls -t "$ROOT"/.build/dist/flatpark-spawn-*-"$ARCH".tar.gz 2>/dev/null | head -n1)}
REAL_FLATPAK=/usr/bin/flatpak
[ -x "$REAL_FLATPAK" ] || REAL_FLATPAK=$(command -v flatpak)

# The run's own Flatpak user directory and configuration, and ROOT.
FPU=$WORK/flatpak-user
FPCFG=$WORK/flatpak-config
SROOT=$WORK/root

# The real state, compared at the end.
REAL_USER_DIR=${FLATPAK_USER_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/flatpak}
real_state() {
    for d in "$REAL_USER_DIR/overrides" "$REAL_USER_DIR/flatpark-spawn" "$HOME/.config/flatpark-spawn" \
        "${XDG_STATE_HOME:-$HOME/.local/state}/flatpark-spawn"; do
        if [ -e "$d" ]; then
            find "$d" -type f -exec sha256sum {} + 2>/dev/null | sort
            find "$d" | sort
        else
            echo "absent $d"
        fi
    done
    "$REAL_FLATPAK" --user list --all --columns=ref 2>/dev/null | grep -E "^${PREFIX}[./]" || true
    "$REAL_FLATPAK" --user remotes --columns=name 2>/dev/null | grep -x "$REMOTE" || true
}
REAL_BEFORE=$(real_state)

HTTP_PID=
# Nothing is removed on exit until the preconditions have passed: a run that
# stops because something it would create already exists (and so is not
# its own) must not delete that thing on the way out.
STARTED=0
INSTALLED_BASEAPP=0
CREATED_HOSTCACHE=0
[ -e "$HOSTCACHE" ] || CREATED_HOSTCACHE=1

log() { printf '\n== %s\n' "$*"; }
die() { echo "e2e: $*" >&2; exit 1; }

# The test side's flatpak: the run's own user directory, the real
# installations as extra (read-only) ones.
fp() { FLATPAK_USER_DIR=$FPU FLATPAK_CONFIG_DIR=$FPCFG "$REAL_FLATPAK" "$@"; }

cleanup() {
    rc=$?
    set +e
    trap - EXIT HUP INT TERM
    if [ "$STARTED" != 1 ]; then
        echo "e2e: stopped before starting, nothing changed"
        exit "$rc"
    fi
    if [ "${E2E_KEEP-}" = 1 ] && [ "${CLEANING-}" != 1 ]; then
        echo "e2e: E2E_KEEP=1, left as it is; remove with: tests/e2e/run.sh --clean"
        echo "     the apps: FLATPAK_USER_DIR=$FPU FLATPAK_CONFIG_DIR=$FPCFG flatpak run $PREFIX.Fd"
        exit "$rc"
    fi
    log "cleanup"
    for a in $APPS; do fp kill "$a" >/dev/null 2>&1; done
    if [ "$INSTALLED_BASEAPP" = 1 ]; then
        "$REAL_FLATPAK" --user uninstall -y --noninteractive "$BASEAPP" >/dev/null 2>&1
    fi
    pkill -x fps-test-sleep 2>/dev/null
    rm -f "$HOSTBIN"/fps-test-*
    rm -rf /tmp/fps-e2e-tmpfs-*
    # Host login-PATH cache entries for the temporary mise projects (the
    # cache itself may be shared with apps really using flatpark-spawn).
    for f in "$HOSTCACHE"/login-path.d/*; do
        case "$(head -n1 "$f" 2>/dev/null)" in "$HOME"/.cache/fps-test-mise.*) rm -f "$f" ;; esac
    done
    # matrix.sh's temporary mise project, if it was interrupted
    for d in "$HOME"/.cache/fps-test-mise.*; do
        [ -d "$d" ] || continue
        for l in "$HOME"/.local/state/mise/tracked-configs/*; do
            case "$(readlink "$l" 2>/dev/null)" in "$d"/*) rm -f "$l" ;; esac
        done
        rm -rf "$d"
    done
    for a in $APPS; do
        rm -rf "$HOME/.var/app/$a" "$RUNDIR/app/$a"
    done
    [ "$CREATED_HOSTCACHE" = 1 ] && rm -rf "$HOSTCACHE"
    rm -rf "$WORK"
    after=$(real_state)
    if [ "$after" != "$REAL_BEFORE" ]; then
        echo "e2e: the machine's real state changed (overrides, ROOT, 0.3 files, refs or remotes):" >&2
        printf '%s\n' "$REAL_BEFORE" >"${TMPDIR:-/tmp}/fps-e2e-real-before.$$"
        printf '%s\n' "$after" | diff "${TMPDIR:-/tmp}/fps-e2e-real-before.$$" - >&2
        rm -f "${TMPDIR:-/tmp}/fps-e2e-real-before.$$"
        rc=1
    fi
    [ "$rc" = 0 ] && echo "e2e: clean" || echo "e2e: exit $rc"
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

# --clean: remove what an E2E_KEEP=1 run left. Whether BaseApp was
# installed by the e2e is not remembered across runs; it is left alone.
if [ "${1-}" = --clean ]; then
    CLEANING=1
    STARTED=1
    CREATED_HOSTCACHE=0 # shared with real users of flatpark-spawn: only our entries go
    REAL_BEFORE=$(real_state)
    exit 0
fi

builder() {
    "$REAL_FLATPAK" run --env=FLATPAK_USER_DIR="$HOME/.local/share/flatpak" \
        --command=flatpak-builder org.flatpak.Builder \
        --state-dir="$WORK/state" --disable-rofiles-fuse --force-clean \
        --repo="$WORK/repo" "$@"
}

# ---- preconditions ----
[ -n "$TARBALL" ] && [ -r "$TARBALL" ] || die "no payload; run make e2e"
command -v go >/dev/null || die "go is needed (the second payload, the static caller)"
"$REAL_FLATPAK" info --user org.flatpak.Builder >/dev/null 2>&1 ||
    "$REAL_FLATPAK" info org.flatpak.Builder >/dev/null 2>&1 || die "org.flatpak.Builder is not installed"
for r in org.freedesktop.Platform//26.08 org.freedesktop.Sdk//26.08 org.gnome.Platform//51 org.gnome.Sdk//51; do
    "$REAL_FLATPAK" info "$r" >/dev/null 2>&1 || die "$r is not installed"
done
ls "$HOSTBIN"/fps-test-* >/dev/null 2>&1 && die "$HOSTBIN/fps-test-* exist and are not ours; remove them first"
ls -d "$HOME"/.cache/fps-test-mise.* >/dev/null 2>&1 && die "$HOME/.cache/fps-test-mise.* exist and are not ours; remove them first"
ls -d /tmp/fps-e2e-tmpfs-* >/dev/null 2>&1 && die "/tmp/fps-e2e-tmpfs-* exist and are not ours; remove them first"

STARTED=1
rm -rf "$WORK"
mkdir -p "$WORK" "$FPU" "$FPCFG/installations.d" "$SROOT"
# The real installations, for the runtimes: the user one as an extra
# installation (FLATPAK_CONFIG_DIR replaces /etc/flatpak; the system
# installation stays the default one).
cat >"$FPCFG/installations.d/e2e-real-user.conf" <<EOF
[Installation "e2e-real-user"]
Path=$REAL_USER_DIR
DisplayName=the real user installation (the e2e only reads it)
StorageType=harddisk
EOF

# ---- the payloads ----
# v1: the tarball, unpacked as a user would. v2: the same sources built
# as version 999.0.0, for the upgrade.
log "payload $(basename "$TARBALL")"
mkdir -p "$WORK/payload-v1"
tar -xzf "$TARBALL" -C "$WORK/payload-v1"
V1=$(cat "$WORK/payload-v1/VERSION")
V2=999.0.0
make -s -C "$ROOT" BUILD="$WORK/build-v2" VERSION="$V2" payload >"$WORK/build-v2.log" 2>&1 ||
    { tail -20 "$WORK/build-v2.log"; die "building payload $V2 failed"; }
mkdir -p "$WORK/payload-v2"
tar -xzf "$WORK"/build-v2/dist/flatpark-spawn-"$V2"-"$ARCH".tar.gz -C "$WORK/payload-v2"
echo "v1 $V1, v2 $(cat "$WORK/payload-v2/VERSION")"
# A statically linked caller (Go), for the automatic shims.
mkdir -p "$WORK/static"
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/static/staticexec" ./tests/e2e/staticexec) ||
    die "building the static caller failed"

if ! "$REAL_FLATPAK" info --user "$BASEAPP" >/dev/null 2>&1 && ! "$REAL_FLATPAK" info --system "$BASEAPP" >/dev/null 2>&1; then
    log "installing $BASEAPP (removed again at the end)"
    "$REAL_FLATPAK" --user install -y --noninteractive flathub "$BASEAPP" >/dev/null
    INSTALLED_BASEAPP=1
fi

# ---- the test apps ----
mkdir -p "$WORK/apps"
for v in Fd Gnome; do
    sed -E -e 's/org\.flatpark\.FpsTest\./org.flatpark.FpsE2E./' \
        -e "s|path: \.\./fixtures|path: $ROOT/tests/e2e/fixtures|" \
        "$ROOT/tests/e2e/apps/org.flatpark.FpsTest.$v.yml" >"$WORK/apps/$PREFIX.$v.yml"
done
for a in $APPS; do
    log "building $a"
    builder "$WORK/build-$a" "$WORK/apps/$a.yml" >"$WORK/build-$a.log" 2>&1 ||
        { tail -20 "$WORK/build-$a.log"; die "building $a failed"; }
done
"$REAL_FLATPAK" build-update-repo "$WORK/repo" >/dev/null

log "installing the apps into $FPU"
fp --user remote-add --no-gpg-verify "$REMOTE" "$WORK/repo"
# shellcheck disable=SC2046
fp --user install -y --noninteractive --no-related "$REMOTE" $(for a in $APPS; do echo "app/$a/$ARCH/master"; done) \
    >"$WORK/install.log" 2>&1 || { cat "$WORK/install.log"; die "install failed"; }
for a in $APPS; do
    if grep -q 'flatpark-spawn\|FLATPARK_SPAWN\|LD_PRELOAD\|org.freedesktop.Flatpak' "$FPU/app/$a/current/active/metadata"; then
        die "$a's metadata mentions flatpark-spawn or the talk-name"
    fi
done
echo "ok   - the apps' metadata has nothing of flatpark-spawn, no talk-name"

# ---- host commands used by the checks ----
mkdir -p "$HOSTBIN"
printf '#!/bin/sh\necho host-only-ok\n' >"$HOSTBIN/fps-test-hostonly"
printf '#!/bin/sh\necho ran\nexit 127\n' >"$HOSTBIN/fps-test-exit127"
# Not exec: the sleep child dies only if the signal reaches the process group.
printf '#!/bin/sh\nsleep 30\necho survived\n' >"$HOSTBIN/fps-test-sleep"
printf '#!/bin/sh\nprintf "%%s|%%s|%%s\\n" "$PWD" "${FPS_E2E_VAR-unset}" "${TERM-unset}"\n' >"$HOSTBIN/fps-test-env"
# What a host command sees of its terminal: a controlling terminal (field 7
# of /proc/self/stat, tty_nr), whether /dev/tty opens, the window size, and
# its stdin (a terminal, or the data piped in).
cat >"$HOSTBIN/fps-test-ttycheck" <<'SH'
#!/bin/sh
nr=$(sed 's/^.*) //' /proc/$$/stat | cut -d' ' -f5)
[ "$nr" != 0 ] && ctty=yes || ctty=no
if (exec </dev/tty) 2>/dev/null; then dev=ok; else dev=fail; fi
size=$( (stty size </dev/tty) 2>/dev/null)
if [ -t 0 ]; then in=tty; else in=$(cat); fi
echo "ctty=$ctty devtty=$dev size=$size stdin=$in"
exit 7
SH
printf '#!/bin/sh\nexec sleep 20\n' >"$HOSTBIN/fps-test-wait"
# For levels.sh: a name under forward, one under forward and local, one
# made a shim.
printf '#!/bin/sh\necho fwd-ok\n' >"$HOSTBIN/fps-test-fwd"
printf '#!/bin/sh\necho local-listed-ran-on-the-host\n' >"$HOSTBIN/fps-test-local"
printf '#!/bin/sh\necho shimmed-ok\n' >"$HOSTBIN/fps-test-shimmed"
chmod 755 "$HOSTBIN"/fps-test-*
"${SHELL:-/bin/sh}" -lic 'command -v fps-test-hostonly' </dev/null >/dev/null 2>&1 ||
    die "$HOSTBIN is not in the login shell's PATH; the matrix needs it there"

# The configuration the agent reads: ROOT/config.yaml, ROOT being the
# run's own. The matrix and the timings run at level full, the level a
# user picks for "as if installed on the host" (0.3's default is
# fallback); levels.sh sets every level itself. A host directory only
# include_path names.
mkdir -p "$WORK/include-bin" "$WORK/sig"
CFG=$SROOT/config.yaml
BASECFG='default: full'
printf '%s\n' "$BASECFG" >"$CFG"
printf '#!/bin/sh\necho "incl-ok PATH=$PATH"\n' >"$WORK/include-bin/fps-test-incl"
chmod 755 "$WORK/include-bin/fps-test-incl"

# The command line on the host: the unpacked tarball's flatpark-spawn,
# with the run's Flatpak directory and ROOT.
ctl() { # PAYLOAD-DIR ARGS...
    p=$1
    shift
    FLATPAK_USER_DIR=$FPU FLATPAK_CONFIG_DIR=$FPCFG FLATPARK_SPAWN_ROOT=$SROOT \
        FLATPARK_SPAWN_FLATPAK=$REAL_FLATPAK "$p/bin/flatpark-spawn" "$@"
}
CTL1="$WORK/payload-v1"

# The user's own override entries, which must survive enable and disable.
for a in $APPS; do
    fp override --user --env=FPS_E2E_USER=kept --filesystem=xdg-music:ro "$a"
    cp "$FPU/overrides/$a" "$WORK/override-before-$a"
done

log "flatpark-spawn enable (from the unpacked tarball, $V1)"
for a in $APPS; do
    ctl "$CTL1" enable "$a" >"$WORK/enable-$a.log" 2>&1 || { cat "$WORK/enable-$a.log"; die "enable $a failed"; }
    sed 's/^/  /' "$WORK/enable-$a.log"
done
SPAWN=$SROOT/$V1/bin/flatpark-spawn

# Everything the scripts need, in their environment. FLATPAK_USER_DIR and
# FLATPAK_CONFIG_DIR: their plain `flatpak run` is the test side's.
export WORK CFG BASECFG SROOT RUNDIR SPAWN V1 V2 REAL_FLATPAK FPU FPCFG
export INC=$WORK/include-bin STATIC=$WORK/static/staticexec
export CTL="$CTL1/bin/flatpark-spawn" CTL2="$WORK/payload-v2/bin/flatpark-spawn"
export FLATPAK_USER_DIR=$FPU FLATPAK_CONFIG_DIR=$FPCFG FLATPARK_SPAWN_FLATPAK=$REAL_FLATPAK FLATPARK_SPAWN_ROOT=$SROOT

failed=0
summary=
group() { # name script app
    out=$WORK/$1-$3.out
    log "$1: $3"
    if sh "$ROOT/tests/e2e/$2" "$3" | tee "$out"; then :; else failed=1; fi
    line=$(grep '^-- .*: [0-9]* ok, [0-9]* failed, [0-9]* skipped$' "$out" | tail -n1)
    summary="$summary
$line"
    case $line in *", 0 failed,"*) ;; *) failed=1 ;; esac
}
for a in $APPS; do group matrix matrix.sh "$a"; done
for a in $APPS; do group levels levels.sh "$a"; done
for a in $APPS; do
    log "timings: $a (medians)"
    sh "$ROOT/tests/e2e/perf.sh" "$a" || failed=1
done
# Last: it upgrades to v2 and switches the apps off.
for a in $APPS; do group switch switch.sh "$a"; done

log "summary"
printf '%s\n' "$summary" | sed '/^$/d'
[ "$failed" = 0 ] || die "some checks failed"
log "all checks passed"
