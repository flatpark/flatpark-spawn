#!/bin/sh
# The e2e checks of 0.3's levels (DESIGN.md, 级别) for one installed test
# app; run.sh sets it up and runs it after matrix.sh. Usage:
#   WORK=dir CFG=file BASECFG=yaml STATE=dir RUNDIR=dir levels.sh APP-ID
# Prints ok/FAIL/skip per check, and per group a count. Every flatpak run
# is bounded by a timeout; every wait for another process too.
#
# Host commands (run.sh made them, in ~/.local/bin; the test apps cannot
# see that directory): fps-test-hostonly (under no list), fps-test-fwd
# (under forward), fps-test-local (under forward and local: local wins),
# fps-test-shimmed (a shim). cat is under forward and the sandbox has it
# too; head is in both and under no list.
set -u

APP=$1
T=$WORK/levels-$APP
mkdir -p "$T"
P=/app/libexec/spawn-test/exec-probe
SPAWN=/app/lib/flatpark-spawn/bin/flatpark-spawn
HOSTBIN=$HOME/.local/bin
CACHE=$RUNDIR/app/$APP/flatpark-spawn
STATUS=$STATE/status/$APP.json
WRONG=org.flatpark.SpawnE2E.Wrong
pass=0 failed=0 skipped=0
group_name= gpass=0 gfailed=0 gskipped=0

ok() { pass=$((pass + 1)) gpass=$((gpass + 1)); echo "ok   - $1"; }
bad() {
    failed=$((failed + 1)) gfailed=$((gfailed + 1))
    echo "FAIL - $1"
    shift
    for l in "$@"; do printf '       %s\n' "$l"; done
}
skip() { skipped=$((skipped + 1)) gskipped=$((gskipped + 1)); echo "skip - $1: $2"; }
end_group() {
    [ -n "$group_name" ] || return 0
    echo "-- $APP / $group_name: $gpass ok, $gfailed failed, $gskipped skipped"
}
group() {
    end_group
    group_name=$1 gpass=0 gfailed=0 gskipped=0
    echo
    echo "--- $group_name"
}

# No flatpark-spawn step may hang the e2e: 60 s per app run, then killed
# (with the app's instances, which would otherwise stay).
runf() {
    timeout -k 5s 60s flatpak run --env=LC_ALL=C "$@" </dev/null
    rc=$?
    case $rc in
    124 | 137)
        echo "TIMEOUT after 60s" >&2
        flatpak kill "$APP" >/dev/null 2>&1
        ;;
    esac
    return "$rc"
}
run() { runf "$APP" "$@"; }

setcfg() { printf '%s\n' "$@" >"$CFG"; }

# expect NAME WANT CMD...: stdout exactly WANT, exit 0.
expect() {
    name=$1 want=$2
    shift 2
    got=$(run "$@" 2>"$T/err")
    rc=$?
    if [ "$rc" = 0 ] && [ "$got" = "$want" ]; then
        ok "$name"
    else
        bad "$name" "want: $want" "got:  $got (exit $rc)" "stderr: $(head -c 300 "$T/err")"
    fi
}
# expect_enoent NAME CMD...: exec-probe could not start it: exit 111,
# ENOENT, nothing ran.
expect_enoent() {
    name=$1
    shift
    run "$@" >"$T/out" 2>"$T/err"
    rc=$?
    if [ "$rc" = 111 ] && grep -q 'No such file or directory' "$T/err" && [ ! -s "$T/out" ]; then
        ok "$name"
    else
        bad "$name" "want exit 111 and ENOENT, got $rc" "stdout: $(head -c 200 "$T/out")" "stderr: $(head -c 300 "$T/err")"
    fi
}
# expect_fail NAME RC PATTERN CMD...: exit RC, PATTERN on stderr, no stdout.
expect_fail() {
    name=$1 want=$2 pat=$3
    shift 3
    run "$@" >"$T/out" 2>"$T/err"
    rc=$?
    if [ "$rc" = "$want" ] && grep -q -- "$pat" "$T/err" && [ ! -s "$T/out" ]; then
        ok "$name"
    else
        bad "$name" "want exit $want and '$pat' on stderr, got $rc" "stdout: $(head -c 200 "$T/out")" "stderr: $(head -c 300 "$T/err")"
    fi
}

# wait_for FILE PATTERN: until FILE has a line matching PATTERN, at most 30 s.
wait_for() {
    i=0
    while ! grep -q -- "$2" "$1" 2>/dev/null; do
        i=$((i + 1))
        [ "$i" -le 300 ] || return 1
        sleep 0.1
    done
}
# In the app: wait for $GO (at most 30 s) before going on.
GO=$WORK/config/go
in_app_wait="i=0; while [ ! -e '$GO' ] && [ \$i -lt 300 ]; do sleep 0.1; i=\$((i+1)); done"

host_os=$(cat /etc/os-release)
host_head=$(head -n 99 /etc/os-release)
sandbox_os=$(flatpak run --command=cat "$APP" /etc/os-release 2>/dev/null)
sandbox_head=$(flatpak run --command=head "$APP" -n 99 /etc/os-release 2>/dev/null)
if [ "$host_os" = "$sandbox_os" ] || [ -z "$sandbox_head" ]; then
    # cannot tell which side ran cat
    echo "skip - levels: the host's /etc/os-release is the sandbox's"
    exit 0
fi

# One letter per level, off explicit listed fallback full: S or H.
at() { # LETTERS -> the letter of $LEVEL
    case $LEVEL in
    off) i=1 ;; explicit) i=2 ;; listed) i=3 ;; fallback) i=4 ;; full) i=5 ;;
    esac
    printf '%s' "$1" | cut -c"$i"
}
side() { [ "$1" = H ] && echo host || echo sandbox; }

# ---- one group per level ----
for LEVEL in off explicit listed fallback full; do
    group "level $LEVEL"
    setcfg "default: full" "apps:" "  $APP:" "    level: $LEVEL" \
        "    forward: [cat, fps-test-fwd, fps-test-local]" "    local: [fps-test-local]" "    shims: [fps-test-shimmed]"
    if [ "$LEVEL" = off ]; then
        out=$(run sh -c 'env' 2>"$T/err" | grep -v '^FLATPARK_SPAWN_\(CONFIG\|STATE\)=')
        if ! printf '%s\n' "$out" | grep -qE '^(FLATPARK_SPAWN_|LD_PRELOAD=|ZYPAK_LD_PRELOAD=|BASH_FUNC_)' && [ ! -s "$T/err" ] &&
            ! printf '%s\n' "$out" | grep -q '^PATH=.*flatpark-spawn'; then
            ok "off: enable.sh sets nothing (no FLATPARK_SPAWN_*, LD_PRELOAD, ZYPAK_LD_PRELOAD, BASH_FUNC_*, shims in PATH); no output"
        else
            bad "off: enable.sh sets nothing" "$(printf '%s\n' "$out" | grep -E '^(FLATPARK|LD_|ZYPAK|BASH_FUNC|PATH)')" "stderr: $(cat "$T/err")"
        fi
        if [ ! -e "$CACHE/shims" ]; then ok "off: no shim directory"; else bad "off: no shim directory" "$(ls "$CACHE/shims")"; fi
        expect_fail "off: flatpark-spawn CMD is refused (the app still has the permission)" 127 "level off" \
            $SPAWN fps-test-hostonly
    else
        expect "$LEVEL: enable.sh set the preload" "1 /app/lib/flatpark-spawn/lib/libflatpark-spawn.so" \
            sh -c 'echo "$FLATPARK_SPAWN_ENABLE $LD_PRELOAD"'
        expect "$LEVEL: flatpark-spawn CMD runs on the host" host-only-ok $SPAWN fps-test-hostonly
    fi

    # The same name on both sides.
    if [ "$(at SSSSH)" = H ]; then want=$host_head; else want=$sandbox_head; fi
    expect "$LEVEL: head (both sides, under no list) -> $(side "$(at SSSSH)")" "$want" $P execvp head -n 99 /etc/os-release
    if [ "$(at SSHHH)" = H ]; then want=$host_os; else want=$sandbox_os; fi
    expect "$LEVEL: cat (both sides, under forward) -> $(side "$(at SSHHH)")" "$want" $P execvp cat /etc/os-release
    expect "$LEVEL: cat /app/... (under forward, a sandbox path) -> sandbox" sandbox-marker \
        $P execvp cat /app/share/spawn-test/marker.txt

    # What the sandbox lacks.
    if [ "$(at SSSHH)" = H ]; then
        expect "$LEVEL: fps-test-hostonly (only the host, under no list) -> host" host-only-ok $P execvp fps-test-hostonly
    else
        expect_enoent "$LEVEL: fps-test-hostonly (only the host, under no list) -> sandbox, ENOENT" $P execvp fps-test-hostonly
    fi
    if [ "$(at SSHHH)" = H ]; then
        expect "$LEVEL: fps-test-fwd (only the host, under forward) -> host" fwd-ok $P execvp fps-test-fwd
    else
        expect_enoent "$LEVEL: fps-test-fwd (only the host, under forward) -> sandbox, ENOENT" $P execvp fps-test-fwd
    fi
    expect_enoent "$LEVEL: fps-test-local (under forward and local) -> sandbox, ENOENT" $P execvp fps-test-local
    expect_enoent "$LEVEL: fps-test-fwd with FLATPARK_SPAWN_LOCAL=fps-test-fwd -> sandbox, ENOENT" \
        env FLATPARK_SPAWN_LOCAL=fps-test-fwd $P execvp fps-test-fwd

    # An absolute path the sandbox does not have.
    if [ "$(at SSSHH)" = H ]; then
        expect "$LEVEL: ~/.local/bin/fps-test-hostonly, missing here -> host" host-only-ok $P execve "$HOSTBIN/fps-test-hostonly"
    else
        expect_enoent "$LEVEL: ~/.local/bin/fps-test-hostonly, missing here -> sandbox, ENOENT" $P execve "$HOSTBIN/fps-test-hostonly"
    fi
    if [ "$(at SSHHH)" = H ]; then
        expect "$LEVEL: ~/.local/bin/fps-test-fwd (basename under forward), missing here -> host" fwd-ok $P execve "$HOSTBIN/fps-test-fwd"
    else
        expect_enoent "$LEVEL: ~/.local/bin/fps-test-fwd (basename under forward), missing here -> sandbox, ENOENT" $P execve "$HOSTBIN/fps-test-fwd"
    fi

    # bash's command_not_found_handle.
    for c in "fps-test-hostonly host-only-ok SSSHH" "fps-test-fwd fwd-ok SSHHH"; do
        set -- $c
        if [ "$(at "$3")" = H ]; then
            expect "$LEVEL: bash fallback, $1 -> host" "$2" /bin/sh -c "$1"
        else
            expect_fail "$LEVEL: bash fallback, $1 -> not forwarded, 127" 127 "$1: command not found" /bin/sh -c "$1"
        fi
    done

    # The shim, where the preload library is (by name) and where it is not.
    if [ "$LEVEL" = off ]; then
        expect_fail "off: no shim: sh without LD_PRELOAD does not find fps-test-shimmed" 127 "command not found" \
            env -u LD_PRELOAD /bin/sh -c fps-test-shimmed
        expect_enoent "off: execvp fps-test-shimmed -> ENOENT" $P execvp fps-test-shimmed
    else
        expect "$LEVEL: shim: sh without LD_PRELOAD runs fps-test-shimmed on the host" shimmed-ok \
            env -u LD_PRELOAD /bin/sh -c fps-test-shimmed
        expect "$LEVEL: shim: execvp fps-test-shimmed runs on the host" shimmed-ok $P execvp fps-test-shimmed
    fi
done

# ---- the default level ----
group "default level"
rm -f "$CFG"
expect "no config.yaml: fallback, head (both sides) -> sandbox" "$sandbox_head" $P execvp head -n 99 /etc/os-release
expect "no config.yaml: fallback, fps-test-hostonly (only the host) -> host" host-only-ok $P execvp fps-test-hostonly
setcfg "default: listed" "apps:" "  org.example.Other: {level: full}"
expect_enoent "default: listed, no apps.<id> for this app: fps-test-hostonly -> sandbox, ENOENT" $P execvp fps-test-hostonly
expect "default: listed, no apps.<id>: flatpark-spawn CMD runs on the host" host-only-ok $SPAWN fps-test-hostonly
setcfg "default: explicit" "shims: [fps-test-shimmed]"
expect "default: explicit, global shims: the shim runs on the host" shimmed-ok env -u LD_PRELOAD /bin/sh -c fps-test-shimmed

# ---- changes while the app runs ----
group "changes while the app runs"
# Loosening: explicit -> full. The next request to the agent (here the
# explicit `flatpark-spawn true`) brings the new policy; from then on.
setcfg "default: explicit"
rm -f "$GO"
runf --filesystem="$WORK/config:ro" "$APP" sh -c "$P execvp fps-test-hostonly; echo rc=\$?
    $in_app_wait
    $SPAWN true; $P execvp fps-test-hostonly; echo rc=\$?" >"$T/live" 2>"$T/err" &
live=$!
wait_for "$T/live" '^rc=' || echo "       (the app did not get going within 30 s)"
setcfg "default: full"
touch "$GO"
wait "$live"
if [ "$(tr '\n' ' ' <"$T/live")" = "rc=111 host-only-ok rc=0 " ]; then
    ok "loosened (explicit -> full) in a running app: at the next request to the agent, without a restart"
else
    bad "loosened in a running app" "got: $(tr '\n' ' ' <"$T/live")" "stderr: $(head -c 300 "$T/err")"
fi
# Tightening: full -> listed (forward fps-test-fwd). A forwarded name has a
# positive cache entry (direct starts for 30 s); after the next request to
# the agent it is no longer forwarded, the one under forward still is.
setcfg "default: full"
rm -f "$GO"
runf --filesystem="$WORK/config:ro" "$APP" sh -c "$P execvp fps-test-hostonly; echo rc=\$?
    $in_app_wait
    $SPAWN true; $P execvp fps-test-hostonly; echo rc=\$?; $P execvp fps-test-fwd" >"$T/live" 2>"$T/err" &
live=$!
wait_for "$T/live" '^rc=' || echo "       (the app did not get going within 30 s)"
setcfg "default: listed" "apps:" "  $APP:" "    forward: [fps-test-fwd]"
touch "$GO"
wait "$live"
if [ "$(tr '\n' ' ' <"$T/live")" = "host-only-ok rc=0 rc=111 fwd-ok " ]; then
    ok "tightened (full -> listed) in a running app: at the next request to the agent the cached name stays in the sandbox"
else
    bad "tightened in a running app" "got: $(tr '\n' ' ' <"$T/live")" "stderr: $(head -c 300 "$T/err")"
fi
rm -f "$GO"
# Loosening from listed with nothing under forward (REVIEW-0.3): the old
# policy never asks the host, so no request brings the new one. The app's
# first command once its policy file is 30 s old asks for it again (here:
# the `sleep` of the waiting loop), in real time.
setcfg "default: full" "apps:" "  $APP:" "    level: listed"
long_wait="i=0; while [ ! -e '$GO' ] && [ \$i -lt 500 ]; do sleep 0.1; i=\$((i+1)); done"
runf --filesystem="$WORK/config:ro" "$APP" sh -c "$P execvp fps-test-hostonly; echo rc=\$?
    $long_wait
    $P execvp fps-test-hostonly; echo rc=\$?" >"$T/live" 2>"$T/err" &
live=$!
wait_for "$T/live" '^rc=' || echo "       (the app did not get going within 30 s)"
setcfg "default: full" "apps:" "  $APP:" "    level: fallback"
changed=$(date +%s)
i=0
while ! grep -qx 'level fallback' "$CACHE/policy" 2>/dev/null && [ "$i" -lt 450 ]; do
    sleep 0.1
    i=$((i + 1))
done
took=$(($(date +%s) - changed))
touch "$GO"
wait "$live"
if [ "$(tr '\n' ' ' <"$T/live")" = "rc=111 host-only-ok rc=0 " ] && [ "$took" -le 35 ]; then
    ok "loosened (listed, nothing under forward -> fallback) in a running app that never asks the host: the policy refreshed itself after ${took}s (<= 35)"
else
    bad "loosened from listed without a request" "got: $(tr '\n' ' ' <"$T/live"), the policy after ${took}s: $(tr '\n' '|' <"$CACHE/policy")" \
        "stderr: $(head -c 300 "$T/err")"
fi
rm -f "$GO"
# The same for a name added to forward; the 30 s are made up by dating the
# policy file back.
setcfg "default: full" "apps:" "  $APP:" "    level: listed"
runf --filesystem="$WORK/config:ro" "$APP" sh -c "$P execvp fps-test-hostonly; echo rc=\$?
    $in_app_wait
    $P execvp fps-test-hostonly; echo rc=\$?" >"$T/live" 2>"$T/err" &
live=$!
wait_for "$T/live" '^rc=' || echo "       (the app did not get going within 30 s)"
setcfg "default: full" "apps:" "  $APP:" "    level: listed" "    forward: [fps-test-hostonly]"
touch -d '-40 seconds' "$CACHE/policy"
touch "$GO"
wait "$live"
if [ "$(tr '\n' ' ' <"$T/live")" = "rc=111 host-only-ok rc=0 " ]; then
    ok "loosened (forward += a name) in a running app at listed: applies once its policy is 30 s old"
else
    bad "loosened forward without a request" "got: $(tr '\n' ' ' <"$T/live")" "stderr: $(head -c 300 "$T/err")"
fi
rm -f "$GO"
# The direct start's generation check: the policy changed (here: an
# exclude_path) and the new one has reached the sandbox, but an entry made
# under the old one is still there (put back from a copy, as a process may
# have it) and fresh (30 s). The preload library forwards it; the command
# must not start it directly but ask the agent, which says no.
setcfg "default: full"
saved=$RUNDIR/app/$APP/fps-e2e-saved-d
rm -rf "$saved"
run $P execvp fps-test-hostonly >/dev/null 2>&1
if ls "$CACHE"/d/*/host/fps-test-hostonly >/dev/null 2>&1; then
    cp -a "$CACHE/d" "$saved"
    setcfg "default: full" "exclude_path: [~/.local/bin]"
    run sh -c "/bin/rm -rf '$CACHE/d' && /bin/cp -a '$saved' '$CACHE/d' && exec $P execvp fps-test-hostonly" >"$T/out" 2>"$T/err"
    rc=$?
    if [ "$rc" = 127 ] && grep -q 'fps-test-hostonly: command not found' "$T/err" && [ ! -s "$T/out" ]; then
        ok "direct start: an entry of the old policy generation is not started directly; the agent says no (127)"
    else
        bad "direct start generation check" "want exit 127, 'command not found', got $rc" \
            "stdout: $(head -c 200 "$T/out")" "stderr: $(head -c 300 "$T/err")"
    fi
else
    bad "direct start generation check" "no cache entry for fps-test-hostonly in $CACHE/d"
fi
rm -rf "$saved"

# ---- a broken config.yaml ----
group "broken config.yaml"
# Without apps: or default: the defaults, level fallback.
setcfg "shims: [a, b" "exclude_path: [~/.local/bin]"
got=$(run $P execvp fps-test-hostonly 2>"$T/err")
got2=$(run $P execvp head -n 99 /etc/os-release 2>/dev/null)
if [ "$got" = host-only-ok ] && [ "$got2" = "$sandbox_head" ] && grep -q "ignoring the configuration" "$T/err"; then
    ok "broken, without apps:/default:: level fallback (host-only name forwarded, head in the sandbox), a warning"
else
    bad "broken, without apps:/default:" "got: $got / head: $(printf '%s' "$got2" | head -n1)" "stderr: $(head -c 300 "$T/err")"
fi
# With them: level explicit, whatever the file meant.
setcfg "default: full" "apps:" "  $APP: {level: full" "  bad"
expect_enoent "broken (YAML syntax) with apps:: level explicit, fps-test-hostonly not forwarded" $P execvp fps-test-hostonly
expect "broken with apps:: explicit calls still run" host-only-ok $SPAWN fps-test-hostonly
setcfg "apps:" "  $APP:" "    level: fulll"
expect_enoent "broken (unknown level) with apps:: level explicit" $P execvp fps-test-hostonly
run "$SPAWN" check >"$T/out" 2>&1
if grep -q 'config.yaml:3: apps.'"$APP"'.level: unknown level "fulll" (did you mean full?)' "$T/out" &&
    grep -q 'level explicit meanwhile' "$T/out"; then
    ok "check names the line and says the apps run at level explicit meanwhile"
else
    bad "check with a broken file naming apps:" "$(head -c 500 "$T/out")"
fi

# ---- the status file ----
group "status file"
rm -f "$STATUS"
nope=fps-test-nope-$$
setcfg "default: full" "shims: [fps-test-shimmed, fps-test-noshim-$$]" "apps:" "  $APP:" "    level: listed" \
    "    forward: [fps-test-fwd, $nope, $HOSTBIN/fps-test-hostonly]"
run $SPAWN fps-test-hostonly >/dev/null 2>&1
st=$(python3 - "$STATUS" "$HOSTBIN" "$nope" <<'PY' 2>&1
import json, re, sys
f, bin, nope = sys.argv[1:]
s = json.load(open(f))
problems = []
def want(cond, what):
    if not cond: problems.append(what)
want(s.get("level") == "listed", "level %r" % s.get("level"))
want(s.get("config_error") == "", "config_error %r" % s.get("config_error"))
want(bool(s.get("version")), "version")
want(re.match(r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$", s.get("updated", "")), "updated %r" % s.get("updated"))
want(s.get("forward") == [{"name": "fps-test-fwd", "path": bin + "/fps-test-fwd"}, {"name": nope, "missing": True},
                          {"name": bin + "/fps-test-hostonly", "path": bin + "/fps-test-hostonly"}], "forward %r" % s.get("forward"))
want(s.get("shims", [None])[0] == {"name": "fps-test-shimmed", "path": bin + "/fps-test-shimmed"}
     and s["shims"][1].get("missing") is True, "shims %r" % s.get("shims"))
print("; ".join(problems) or "ok")
PY
)
if [ "$st" = ok ]; then
    ok "status file at app start: level, forward and shims looked up on the host (found and missing)"
else
    bad "status file at app start" "$st" "$(head -c 600 "$STATUS" 2>&1)"
fi
if [ -e "$STATUS" ] && ! grep -q '"fps-test-hostonly"\|"name": "head"' "$STATUS"; then
    ok "status file: no record of the commands that ran"
else
    bad "status file: commands that ran" "$(head -c 600 "$STATUS" 2>&1)"
fi
real=${XDG_STATE_HOME:-$HOME/.local/state}/flatpark-spawn/status/$APP.json
if [ ! -e "$real" ]; then ok "status file: written to FLATPARK_SPAWN_STATE, not $real"; else bad "status file" "$real exists"; fi
# A change of the file reaches the status with the next request of a
# running app (here: a broken file).
rm -f "$GO"
runf --filesystem="$WORK/config:ro" "$APP" sh -c "echo started; $in_app_wait; $SPAWN true" >"$T/live" 2>"$T/err" &
live=$!
wait_for "$T/live" '^started' || echo "       (the app did not get going within 30 s)"
before=$(grep -c '"level": "listed"' "$STATUS" 2>/dev/null)
setcfg "apps:" "  $APP: {level: nope}"
touch "$GO"
wait "$live"
rm -f "$GO"
if [ "$before" = 1 ] && grep -q '"level": "explicit"' "$STATUS" && grep -q 'unknown level' "$STATUS"; then
    ok "status file: a broken file is recorded (config_error, level explicit) at the next request of a running app"
else
    bad "status file after a broken change" "listed before: $before" "$(head -c 600 "$STATUS" 2>&1)"
fi

# ---- the app id ----
group "app id"
# The configuration names another app (level off); the sandbox side says
# it is that app (FLATPAK_ID); .flatpak-info says it is not, and wins.
setcfg "default: off" "apps:" "  $APP: {level: full}" "  $WRONG: {level: off}"
fresh=fps-test-appid-$$
printf '#!/bin/sh\necho appid-ok\n' >"$HOSTBIN/$fresh"
chmod 755 "$HOSTBIN/$fresh"
rm -f "$STATE/status/$WRONG.json"
expect "FLATPAK_ID of an app at level off, a lookup: .flatpak-info's id (level full) is used" appid-ok \
    env FLATPAK_ID=$WRONG $P execvp "$fresh"
expect "FLATPAK_ID of an app at level off, flatpark-spawn CMD: .flatpak-info's id is used" host-only-ok \
    env FLATPAK_ID=$WRONG $SPAWN fps-test-hostonly
if [ ! -e "$STATE/status/$WRONG.json" ] && [ -e "$STATUS" ]; then
    ok "the status file is the real app's, none for the id the sandbox claimed"
else
    bad "status file of the claimed id" "$(ls "$STATE/status")"
fi

# ---- set / check APP-ID inside the app: done on the host ----
group "set and check from the app"
# As documented: flatpak run --command=flatpark-spawn APP set|check ...,
# for another app's id. The host side writes the app's config.yaml (CFG,
# forwarded as FLATPARK_SPAWN_CONFIG) and calls the flatpak named by
# FLATPARK_SPAWN_FLATPAK: the real one, in a Flatpak user directory of the
# run's own, so no real override is touched.
TARGET=org.flatpark.SpawnE2E.Target
FPU=$WORK/flatpak-user-$APP
ISO=$WORK/flatpak-iso-$APP
rm -rf "$FPU" "$FPU-system" "$FPU-config"
real_flatpak=/usr/bin/flatpak
[ -x "$real_flatpak" ] || real_flatpak=$(command -v flatpak)
{
    echo '#!/bin/sh'
    echo "export FLATPAK_USER_DIR='$FPU' FLATPAK_SYSTEM_DIR='$FPU-system' FLATPAK_CONFIG_DIR='$FPU-config'"
    echo "exec '$real_flatpak' \"\$@\""
} >"$ISO"
chmod 755 "$ISO"
OVR=$FPU/overrides/$TARGET
cli() { runf --env=FLATPARK_SPAWN_FLATPAK="$ISO" "$@"; }
setcfg "# a comment set keeps" "$BASECFG"

cli --command=flatpark-spawn "$APP" set $TARGET level=listed forward+=node >"$T/out" 2>"$T/err"
rc=$?
if [ "$rc" = 0 ] && [ "$(head -n 1 "$CFG")" = "# a comment set keeps" ] && grep -qx "$BASECFG" "$CFG" &&
    grep -qx "  $TARGET:" "$CFG" && grep -qx "    level: listed" "$CFG" &&
    grep -qx "    forward: \[node\]" "$CFG" && grep -qx 'org.freedesktop.Flatpak=talk' "$OVR" 2>/dev/null; then
    ok "set in the app, for another app: config.yaml written on the host (comment kept), talk-name granted in the override"
else
    bad "set in the app" "exit $rc" "config: $(tr '\n' '|' <"$CFG")" "override: $(tr '\n' '|' <"$OVR" 2>&1)" \
        "stdout: $(head -c 300 "$T/out")" "stderr: $(head -c 300 "$T/err")"
fi

out=$(cli --command=flatpark-spawn "$APP" check $TARGET 2>"$T/err")
rc=$?
if [ "$rc" = 0 ] && echo "$out" | grep -q "^  level      listed (from apps.$TARGET.level)\$" &&
    echo "$out" | grep -q "^  forward    node\$" && echo "$out" | grep -q "^config: .*/config/config.yaml (found)\$"; then
    ok "check APP-ID in the app: the host's view of that app"
else
    bad "check APP-ID in the app" "exit $rc" "$out" "stderr: $(head -c 300 "$T/err")"
fi

sum=$(cksum <"$CFG")
cli --command=flatpark-spawn "$APP" set $TARGET level=bogus >"$T/out" 2>"$T/err"
rc=$?
if [ "$rc" = 2 ] && grep -q 'unknown level' "$T/err" && [ "$(cksum <"$CFG")" = "$sum" ]; then
    ok "set in the app: the host side's exit status (2) and stderr come through"
else
    bad "exit status through" "exit $rc" "stderr: $(head -c 300 "$T/err")"
fi

cli --command=flatpark-spawn "$APP" set $TARGET level=off >"$T/out" 2>"$T/err"
rc=$?
if [ "$rc" = 0 ] && grep -qx 'org.freedesktop.Flatpak=none' "$OVR" 2>/dev/null && grep -qx "    level: off" "$CFG"; then
    ok "set level=off in the app: talk-name removed in the override"
else
    bad "set level=off in the app" "exit $rc" "override: $(tr '\n' '|' <"$OVR" 2>&1)" "stderr: $(head -c 300 "$T/err")"
fi

# Without the talk-name the app cannot reach the host: exit 2, and what to
# run instead; nothing written.
sum=$(cksum <"$CFG")
osum=$(cksum <"$OVR" 2>&1)
cli --no-talk-name=org.freedesktop.Flatpak --command=flatpark-spawn "$APP" set $TARGET level=full >"$T/out" 2>"$T/err"
rc=$?
if [ "$rc" = 2 ] && [ ! -s "$T/out" ] &&
    grep -qF "  flatpak override --user --talk-name=org.freedesktop.Flatpak $APP" "$T/err" &&
    grep -qF "  flatpak run --talk-name=org.freedesktop.Flatpak --command=flatpark-spawn $APP set $TARGET level=full" "$T/err" &&
    awk '/^  flatpak run /{r=NR} /^  flatpak override /{o=NR} END{exit !(r && o && r < o)}' "$T/err" &&
    grep -qF "(that also switches flatpark-spawn on for $APP from then on" "$T/err" &&
    [ "$(cksum <"$CFG")" = "$sum" ] && [ "$(cksum <"$OVR" 2>&1)" = "$osum" ]; then
    ok "set without the talk-name: exit 2, first flatpak run --talk-name for one run, then the override and what it also does; nothing written"
else
    bad "set without the talk-name" "exit $rc" "stdout: $(head -c 300 "$T/out")" "stderr: $(head -c 600 "$T/err")"
fi
cli --no-talk-name=org.freedesktop.Flatpak --command=flatpark-spawn "$APP" check $TARGET >"$T/out" 2>"$T/err"
rc=$?
if [ "$rc" = 2 ] && grep -qF "flatpark-spawn: check: cannot reach the host from $APP" "$T/err"; then
    ok "check APP-ID without the talk-name: exit 2 with the same advice"
else
    bad "check APP-ID without the talk-name" "exit $rc" "stderr: $(head -c 300 "$T/err")"
fi

# The other way the advice gives: the permission for this one run.
cli --no-talk-name=org.freedesktop.Flatpak --talk-name=org.freedesktop.Flatpak --command=flatpark-spawn "$APP" \
    set $TARGET level=full >"$T/out" 2>"$T/err"
rc=$?
if [ "$rc" = 0 ] && grep -qx "    level: full" "$CFG"; then
    ok "flatpak run --talk-name=... for one run, as the advice says: works"
else
    bad "one-off --talk-name" "exit $rc" "stderr: $(head -c 300 "$T/err")"
fi

# check without an id keeps its in-app behaviour.
out=$(run "$SPAWN" check 2>"$T/err")
if echo "$out" | grep -q "^this app .*($APP, from " && echo "$out" | grep -q "^in this app ("; then
    ok "check without an id in the app: unchanged (this app's level and shims)"
else
    bad "check without an id" "$out" "stderr: $(head -c 300 "$T/err")"
fi
rm -rf "$FPU" "$FPU-system" "$FPU-config" "$ISO"

end_group
setcfg "$BASECFG"
echo "-- $APP levels: $pass ok, $failed failed, $skipped skipped"
[ "$failed" = 0 ]
