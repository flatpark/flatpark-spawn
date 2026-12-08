#!/bin/sh
# Builds the test app's files (run by flatpak-builder in the Sdk). Nothing
# here knows about flatpark-spawn: the e2e switches it on from the outside
# (flatpark-spawn enable, the override), as for any app.
set -eu
d=/app/libexec/spawn-test
mkdir -p "$d" /app/share/spawn-test
cc -O2 -Wall -Wextra -o "$d/exec-probe" exec-probe.c
cc -O2 -o "$d/noop" noop.c
cc -O2 -o /app/bin/fps-own-tool own-tool.c
install -m755 spawn-test /app/bin/spawn-test
install -m644 node-spawn.js /app/share/spawn-test/node-spawn.js
install -m644 node-strip.js /app/share/spawn-test/node-strip.js
echo sandbox-marker > /app/share/spawn-test/marker.txt
