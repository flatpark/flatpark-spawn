#!/bin/sh
# The e2e checks of the switch (README, Switching it on and Levels) for one test
# app flatpark-spawn is on for: the user's override entries kept, the
# automatic shims (a statically linked caller at full and at fallback),
# level full's host files and /tmp (added, and removed again below full),
# a cold start, a missing payload, bash's fallback in the outermost bash,
# fish's, an upgrade to a newer payload (only up), and disable restoring
# the override. run.sh runs it last: it upgrades the app and switches it
# off. Usage: switch.sh APP-ID, with run.sh's environment.
set -u

APP=$1
T=$WORK/switch-$APP
mkdir -p "$T"
P=/app/libexec/spawn-test/exec-probe
CACHE=$SROOT/apps/$APP
OVR=$FPU/overrides/$APP
GO=$WORK/sig/go-switch-$APP
pass=0 failed=0 skipped=0

ok() { pass=$((pass + 1)); echo "ok   - $1"; }
bad() {
    failed=$((failed + 1))
    echo "FAIL - $1"
    shift
    for l in "$@"; do printf '       %s\n' "$l"; done
}
skip() { skipped=$((skipped + 1)); echo "skip - $1: $2"; }

runf() {
    timeout -k 5s 60s flatpak run --env=LC_ALL=C "$@" </dev/null
    rc=$?
    case $rc in 124 | 137) echo "TIMEOUT after 60s" >&2; flatpak kill "$APP" >/dev/null 2>&1 ;; esac
    return "$rc"
}
# The static caller's directory is given explicitly: below full the app
# does not see the home directory.
run() { runf --filesystem="$WORK/static:ro" "$APP" "$@"; }
expect() { # NAME WANT CMD...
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
# config.yaml, then what set and Parkland do after a change.
setcfg() {
    printf '%s\n' "$@" >"$CFG"
    "$CTL" sync "$APP" >"$T/sync" 2>&1 || echo "       (flatpark-spawn sync failed: $(cat "$T/sync"))"
}
in_app_wait="i=0; while [ ! -e '$GO' ] && [ \$i -lt 300 ]; do sleep 0.1; i=\$((i+1)); done"
wait_for() { # FILE PATTERN, at most 30 s
    i=0
    while ! grep -q -- "$2" "$1" 2>/dev/null; do
        i=$((i + 1))
        [ "$i" -le 300 ] || return 1
        sleep 0.1
    done
}

sandbox_head=$(flatpak run --command=head "$APP" -n 99 /etc/os-release 2>/dev/null)
host_head=$(head -n 99 /etc/os-release)

# ---- the user's own entries ----
if grep -q '^FPS_E2E_USER=kept$' "$OVR" && grep -q 'xdg-music:ro;' "$OVR" && grep -q '^FLATPARK_SPAWN_ENABLE=1$' "$OVR"; then
    ok "override: the user's own entries are kept beside the switch's"
else
    bad "override: the user's entries" "$(tr '\n' '|' <"$OVR")"
fi
expect "the user's own --env reaches the app" kept /bin/sh -c 'echo "$FPS_E2E_USER"'

# ---- level full: automatic shims, home and /tmp ----
# A name nobody has: the agent answers it (a cached one may start directly,
# without the agent), and makes the automatic shims meanwhile.
ask_agent() { run $P spawnp "fps-test-nope-$$-$1" >/dev/null 2>&1; }
setcfg "default: full"
ask_agent 1
AUTO=$CACHE/auto-$V1
if [ -L "$AUTO" ] && [ -L "$AUTO/fps-test-hostonly" ] && [ "$(readlink "$AUTO/fps-test-hostonly")" = "$SPAWN" ] &&
    [ ! -e "$AUTO/flatpark-spawn" ] && [ ! -e "$AUTO/xdg-open" ]; then
    ok "automatic shims: $(ls "$AUTO" | wc -l) links in auto-$V1 (a symlink to its set), reserved names left out"
else
    bad "automatic shims made" "$(ls -la "$CACHE" 2>&1 | head -20)"
fi
got=$(run /bin/sh -c 'echo "$PATH"' 2>/dev/null)
case $got in
"$CACHE/shims-$V1":*:"$AUTO") ok "full: the automatic shims are last in PATH, the app's shims first" ;;
*) bad "full: automatic shims last in PATH" "PATH=$got" ;;
esac
expect "full: a statically linked caller (Go) runs a host-only command through its automatic shim" host-only-ok \
    "$STATIC" fps-test-hostonly
# The sandbox's own commands stay its own for what does not go through
# the preload library (VS Code's launcher: `exec env PATH=... x`).
expect "full: the static caller's same-name command is the sandbox's" "$sandbox_head" "$STATIC" head -n 99 /etc/os-release
expect "full: a dynamic caller's same-name command is still the host's" "$host_head" /bin/sh -c 'head -n 99 /etc/os-release'
mark=$WORK/fsmark-$APP
echo host-file-ok >"$mark"
echo host-tmp-ok >"/tmp/fps-e2e-tmpfs-$APP"
if grep -q ';home;/tmp;$' "$OVR" && grep -q '^FLATPARK_SPAWN_FS=home,/tmp$' "$OVR"; then
    ok "full: the override has --filesystem=home and --filesystem=/tmp, marked FLATPARK_SPAWN_FS"
else
    bad "full: home and /tmp in the override" "$(tr '\n' '|' <"$OVR")"
fi
expect "full: a file in home outside what the app was given is visible (--filesystem=home)" host-file-ok /bin/cat "$mark"
expect "full: the host's /tmp is the app's" host-tmp-ok /bin/cat "/tmp/fps-e2e-tmpfs-$APP"

# ---- fallback: automatic shims last; home and /tmp removed ----
setcfg "default: fallback"
ask_agent 2
got=$(run /bin/sh -c 'echo "$PATH"' 2>/dev/null)
case $got in
*:"$AUTO") ok "fallback: the automatic shims are last in PATH" ;;
*) bad "fallback: automatic shims last in PATH" "PATH=$got" ;;
esac
expect "fallback: the static caller finds the sandbox's own head first" /usr/bin/head "$STATIC" -which head
expect "fallback: and runs it in the sandbox" "$sandbox_head" "$STATIC" head -n 99 /etc/os-release
expect "fallback: a host-only command through the automatic shim at the end of PATH" host-only-ok "$STATIC" fps-test-hostonly
if ! grep -q 'home;\|/tmp;\|FLATPARK_SPAWN_FS' "$OVR" && grep -q '^FPS_E2E_USER=kept$' "$OVR"; then
    ok "below full: home, /tmp and FLATPARK_SPAWN_FS are gone from the override, the user's entries stay"
else
    bad "below full: override" "$(tr '\n' '|' <"$OVR")"
fi
run /bin/cat "$mark" >"$T/out" 2>"$T/err"
rc=$?
run /bin/cat "/tmp/fps-e2e-tmpfs-$APP" >"$T/out2" 2>/dev/null
rc2=$?
if [ "$rc" != 0 ] && [ "$rc2" != 0 ]; then
    ok "below full: the host file and the host's /tmp are not visible any more"
else
    bad "below full: still visible" "cat $mark: exit $rc $(cat "$T/out")" "cat /tmp: exit $rc2 $(cat "$T/out2")"
fi
rm -f "$mark" "/tmp/fps-e2e-tmpfs-$APP"

# ---- a policy of another format ----
# Written by another version's agent (a running instance of an older or
# newer payload): read as no policy, refreshed at any level, and this
# version's agent writes it again.
printf 'format 9\ngen 1\nlevel off\n' >"$CACHE/policy"
touch -d '-40 seconds' "$CACHE/policy"
expect "a policy of an unknown format: refreshed first, then the exec is routed by this version's" host-only-ok $P execvp fps-test-hostonly
if grep -qx 'format 1' "$CACHE/policy" && ! grep -q 'level off' "$CACHE/policy"; then
    ok "a policy of an unknown format: the agent wrote this version's again"
else
    bad "policy of an unknown format" "$(tr '\n' '|' <"$CACHE/policy")"
fi

# ---- the agent writes the policy file on the host ----
# The policy the sandbox reads is the file the agent writes at the same
# path on the host; nothing in the reply.
printf 'format 1\ngen stale\nlevel full\n' >"$CACHE/policy"
run $P spawnp "fps-test-nope-$$-policy" >/dev/null 2>&1
if grep -qx 'format 1' "$CACHE/policy" && ! grep -qx 'gen stale' "$CACHE/policy" && grep -qx 'level fallback' "$CACHE/policy"; then
    ok "the agent replaced the policy file at its host path (level fallback, the real generation)"
else
    bad "agent writes the policy" "$(tr '\n' '|' <"$CACHE/policy")"
fi

# ---- a cold start ----
# A new session (the runtime directory emptied) and an app that never ran
# since it was switched on: the policy the host wrote (generation 0) is
# all there is, no lookup cache, no launcher. The first exec forwards.
flatpak kill "$APP" >/dev/null 2>&1
rm -rf "${RUNDIR:?}/app/$APP" "$CACHE/d" "$CACHE/policy"
"$CTL" sync "$APP" >/dev/null 2>&1
if grep -qx 'gen 0' "$CACHE/policy" 2>/dev/null && grep -qx 'format 1' "$CACHE/policy"; then
    expect "cold start: the first exec forwards (policy from the host, generation 0)" host-only-ok $P execvp fps-test-hostonly
    gen=$(grep '^gen ' "$CACHE/policy")
    if [ "$gen" != "gen 0" ]; then ok "cold start: the agent's answer replaced generation 0 ($gen)"; else bad "cold start: policy" "still gen 0"; fi
else
    bad "cold start" "sync wrote no policy of generation 0: $(cat "$CACHE/policy" 2>&1)"
fi

# ---- bash's fallback in the outermost bash ----
# flatpak starts bash itself: it has the function from the override
# (BASH_FUNC_...%%), not from any constructor. At listed, without
# automatic shims in PATH, a name under forward reaches the host only
# that way.
printf '#!/bin/sh\necho cnf-ok\n' >"$HOME/.local/bin/fps-test-cnf"
chmod 755 "$HOME/.local/bin/fps-test-cnf"
setcfg "default: full" "apps:" "  $APP:" "    level: listed" "    forward: [fps-test-cnf]"
got=$(runf --command=bash "$APP" -c fps-test-cnf 2>"$T/err")
if [ "$got" = cnf-ok ]; then
    ok "flatpak run --command=bash: command_not_found_handle in the outermost bash runs the host's command"
else
    bad "outermost bash's fallback" "got: $got" "stderr: $(head -c 300 "$T/err")"
fi
got=$(runf --command=bash "$APP" -c 'declare -f command_not_found_handle' 2>&1)
case $got in
*"$SPAWN --x-shell"*) ok "the outermost bash's handler names the payload's command" ;;
*) bad "outermost bash's handler" "$got" ;;
esac

# ---- fish ----
if flatpak run --command=/bin/sh "$APP" -c 'command -v fish' >/dev/null 2>&1; then
    printf '#!/bin/sh\necho fish-ok\n' >"$HOME/.local/bin/fps-test-fish"
    chmod 755 "$HOME/.local/bin/fps-test-fish"
    setcfg "default: full" "apps:" "  $APP:" "    level: listed" "    forward: [fps-test-fish]"
    got=$(runf --command=fish "$APP" -c fps-test-fish 2>"$T/err")
    if [ "$got" = fish-ok ]; then ok "fish: fish_command_not_found from the payload runs the host's command"; else bad "fish" "got: $got" "$(head -c 300 "$T/err")"; fi
else
    skip "fish" "the runtime has no fish (it comes with an extension, not in freedesktop or GNOME); the hook is in the payload (share/fish/vendor_functions.d), not tested here"
fi
setcfg "default: full"

# ---- the payload missing ----
# The override names a payload that is gone (removed by hand, a GC from
# another manager): the app runs as without flatpark-spawn, with one
# ld.so line per process; status says so.
mv "$SROOT/$V1" "$SROOT/.$V1.away"
flatpak run --command=/bin/sh "$APP" -c '/bin/true; /bin/true; echo ran' >"$T/out" 2>"$T/err"
rc=$?
lines=$(grep -c "ld.so: object '.*libflatpark-spawn.so' from LD_PRELOAD cannot be preloaded" "$T/err")
other=$(grep -vc "ld.so: object" "$T/err")
if [ "$rc" = 0 ] && [ "$(cat "$T/out")" = ran ] && [ "$lines" = 3 ] && [ "$other" = 0 ]; then
    ok "payload missing: the app runs, one ld.so line per process (3 for sh and two /bin/true), nothing else"
else
    bad "payload missing" "exit $rc, stdout $(cat "$T/out"), $lines ld.so lines, $other others" "$(head -c 400 "$T/err")"
fi
"$CTL" status >"$T/status" 2>&1
rc=$?
if [ "$rc" = 1 ] && grep -q "✗ $APP: its override points at $SROOT/$V1, which is not there" "$T/status"; then
    ok "payload missing: flatpark-spawn status reports it (exit 1)"
else
    bad "status with the payload missing" "exit $rc" "$(head -c 400 "$T/status")"
fi
mv "$SROOT/.$V1.away" "$SROOT/$V1"

# ---- an upgrade (v1 -> v2) ----
# An instance started with v1 keeps v1; enable from the newer payload
# points the override at v2; the next start uses v2. An older payload's
# enable does not go back.
rm -f "$GO"
runf "$APP" /bin/sh -c "echo started; $in_app_wait; $P execvp fps-test-hostonly; echo \"\$LD_PRELOAD\"" >"$T/live" 2>"$T/err" &
live=$!
wait_for "$T/live" '^started' || echo "       (the app did not get going within 30 s)"
"$CTL2" enable "$APP" >"$T/up" 2>&1
up=$?
touch "$GO"
wait "$live"
rm -f "$GO"
if [ "$up" = 0 ] && grep -q "/$V2/lib/libflatpark-spawn.so" "$OVR" && ! grep -q "/$V1/" "$OVR"; then
    ok "upgrade: enable from payload $V2 points the override at it"
else
    bad "upgrade: override" "exit $up: $(head -c 300 "$T/up")" "$(tr '\n' '|' <"$OVR")"
fi
if [ "$(tr '\n' ' ' <"$T/live")" = "started host-only-ok $SROOT/$V1/lib/libflatpark-spawn.so " ]; then
    ok "upgrade: the instance started before keeps payload $V1 and still forwards"
else
    bad "upgrade: running instance" "got: $(tr '\n' ' ' <"$T/live")" "stderr: $(head -c 300 "$T/err")"
fi
expect "upgrade: a new start uses payload $V2" "$SROOT/$V2/lib/libflatpark-spawn.so" /bin/sh -c 'echo "$LD_PRELOAD"'
expect "upgrade: and forwards with it" host-only-ok $P execvp fps-test-hostonly
ask_agent 3
if [ -L "$CACHE/auto-$V2" ] && [ "$(readlink "$CACHE/auto-$V2/fps-test-hostonly")" = "$SROOT/$V2/bin/flatpark-spawn" ]; then
    ok "upgrade: automatic shims of $V2 point at $V2's command"
else
    bad "upgrade: automatic shims" "$(ls -la "$CACHE" | head)"
fi
"$CTL" enable "$APP" >"$T/down" 2>&1
down=$?
if [ "$down" = 0 ] && grep -q "already uses payload $V2, newer than this one ($V1): kept" "$T/down" && grep -q "/$V2/lib/" "$OVR"; then
    ok "only up: enable from the older payload keeps $V2"
else
    bad "only up" "exit $down: $(head -c 300 "$T/down")" "$(tr '\n' '|' <"$OVR")"
fi
"$CTL2" status >"$T/status" 2>&1
rc=$?
if grep -q "^  $APP  *full  *payload $V2$" "$T/status"; then
    ok "status lists the app at payload $V2"
else
    bad "status after the upgrade" "exit $rc" "$(head -c 400 "$T/status")"
fi

# ---- disable ----
"$CTL2" disable "$APP" >"$T/off" 2>&1
rc=$?
if [ "$rc" = 0 ] && cmp -s "$OVR" "$WORK/override-before-$APP" && [ ! -e "$CACHE" ]; then
    ok "disable: the override is byte for byte as before enable, the app's directory below ROOT gone"
else
    bad "disable" "exit $rc: $(cat "$T/off")" "before: $(tr '\n' '|' <"$WORK/override-before-$APP")" "after:  $(tr '\n' '|' <"$OVR" 2>&1)"
fi
expect "disable: a new start has nothing of flatpark-spawn" "none none" /bin/sh -c 'echo "${LD_PRELOAD-none} ${FLATPARK_SPAWN_ENABLE-none}"'

echo "-- $APP switch: $pass ok, $failed failed, $skipped skipped"
[ "$failed" = 0 ]
