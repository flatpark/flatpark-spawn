# flatpark-spawn

flatpark-spawn lets a Flatpak app use the host's command-line tools as if
they were installed in its sandbox: system commands, `~/.local/bin`, and what
mise, nvm or cargo put in the user's login-shell PATH (`node`, `go`, `gh`,
...). The app itself is not changed. When it runs `git status`, the host's
git runs, with the user's configuration, credential helpers and PATH; its
exit code, output and signals reach the app as if it were a local child.

It works for any installed app, whatever its origin (FlatPark, Flathub, a
local build): nothing is written into the app's package. You switch it on
per app, in [Parkland](https://github.com/flatpark/parkland) or with
`flatpark-spawn enable APP-ID` on the host, and restart the app. Switching
it on puts the payload (the command and a preload library) below
`~/.local/share/flatpak/flatpark-spawn` and writes a few entries into the
app's user-level Flatpak override; switching it off takes exactly those
entries out again.

## Status

0.4, a preview. Used day to day with VS Code; the e2e suite passes on
freedesktop 26.08 and GNOME 51 (the matrix, every level, the switch:
override round trips, upgrades, a cold start, a missing payload). Not
covered yet: fish's fallback (neither test runtime has fish), live window
resizes, dynamically linked Rust callers.

- Parkland's switch and level panel use the `deploy` and `spawnconf`
  packages of this repository; `rpak spawn` will do the same from the
  command line. Until then the host side is the tarball's
  `flatpark-spawn`.
- Not done: Ctrl-Z typed on a terminal (see [Known limits](#known-limits)),
  translating `/app` paths for the host, existence checks (`access`,
  `stat`) that fall back to the host, a host broker that would make the
  levels a boundary.

## Why this exists, and what it costs

A great many apps depend on toolchains from inside their sandbox: editors
and IDEs, and above all AI agent apps, which run `git`, `node`, `python`,
`gh`, language servers and whatever the user has installed. In a Flatpak
sandbox those tools are missing or are the wrong versions, and the app is
crippled.

**Be clear about what this is: flatpark-spawn takes the Flatpak sandbox
apart completely.** A command forwarded through it runs on the host as the
user, with everything the user can reach. Narrowing the app's other
permissions (no `--filesystem=home`, no `--filesystem=host`) does not
contain it.

We made it anyway, following FlatPark's principle that users trust FlatPark
because they trust the upstream app. If a user is willing to install an app
on the host with no restrictions at all, what they want from Flatpak is not
the sandbox but a better way to install and update it. On distributions
without the AUR, and especially on immutable ones, that matters a lot.

What we promise in return:

- **Every FlatPark app is audited as completely as we can.** For
  closed-source apps from well-known vendors, where we cannot audit the
  code, we guarantee only that we do not modify the original distribution.
  An app you switch flatpark-spawn on for yourself is your call.
- **flatpark-spawn itself is open source and auditable.** It may have bugs,
  and it may have vulnerabilities, but we will never do anything
  deliberately malicious in this layer.

Mechanically: what it needs is `--talk-name=org.freedesktop.Flatpak`, which
the switch writes into the app's override when the app does not have it
already. Switching it off removes it again (if the switch added it). With
the switch on, you choose per app how much of its normal operation goes to
the host (its [level](#levels)); but only switching it off (and not
granting the talk-name otherwise) is a security boundary.

## Switching it on

In Parkland: the app's flatpark-spawn switch, then a level. On the host,
from the release tarball (or `rpak spawn enable`, which carries the same
payload):

```sh
tar -xzf flatpark-spawn-0.4.0-x86_64.tar.gz -C ~/opt/flatpark-spawn
~/opt/flatpark-spawn/bin/flatpark-spawn enable com.visualstudio.code
# restart the app
```

`enable` puts its own payload (the directory above its `bin/`) at
`~/.local/share/flatpak/flatpark-spawn/<version>/` and writes the app's
override; the app gets, with literal paths:

```
--filesystem=~/.local/share/flatpak/flatpark-spawn/<version>:ro        the payload
--filesystem=~/.local/share/flatpak/flatpark-spawn/apps/<app-id>:create its policy, cache and shims
--talk-name=org.freedesktop.Flatpak     unless the app has it; then also FLATPARK_SPAWN_TALK=1
--env=FLATPARK_SPAWN_ENABLE=1, FLATPARK_SPAWN_ROOT, FLATPARK_SPAWN_CACHE, FLATPARK_SPAWN_SHIMS
--env=LD_PRELOAD=<payload>/lib/libflatpark-spawn.so[:the app's own]    and ZYPAK_LD_PRELOAD likewise
--env=TMPDIR=/run/user/<uid>/app/<app-id>
--env=BASH_FUNC_command_not_found_handle%%=() { <payload>/bin/flatpark-spawn --x-shell ...; }
--filesystem=home --filesystem=/tmp     at level full only; then also FLATPARK_SPAWN_FS
```

Everything else in the override (yours) stays as it is. The library puts
the app's shim directories into `PATH` and the payload's `share` into
`XDG_DATA_DIRS` itself, so the app's own `PATH` is left alone. The shim
directory always has `flatpark-spawn` and `host-spawn` (at every level but
`off`), so both can be typed in the app.

```sh
flatpark-spawn disable com.visualstudio.code   # the entries out, the app's directory gone
flatpark-spawn status                          # the apps that are on, and leftovers
flatpark-spawn sync                            # bring the apps that are on up to date
```

- A newer payload replaces an older one only for the apps switched on
  with it; an app keeps the newer one when an older `enable` runs (only
  up). An app already running keeps the payload it started with until it
  restarts.
- `disable` leaves config.yaml alone: the app's level and lists are there
  again at the next `enable`. An app at level `off` (for instance with
  `default: off`) gets level `fallback` when you switch it on.
- `status` reports what is left over: an override pointing at a payload
  that is gone (every process of the app then prints one `ld.so` line on
  stderr: `disable` it, or `enable` it again), an app that is no longer
  installed, an app using an older payload than the newest deployed, a
  missing policy file. It exits 1 when there is any.
- Uninstalling Parkland or rpak leaves the payload and the overrides in
  place: the apps keep working, without updates. Switch them off first
  (Parkland: "switch all off"), or later with the tarball's `disable`.

Some programs remove `LD_PRELOAD` before they start a child, and the library
is gone from that child and everything below it. VS Code (and Cursor,
Windsurf and other forks) does this for its extension host and pty host.
There, commands an extension runs, and same-name commands in the
integrated terminal (`git`), stay in the sandbox, unless a shim takes
them: [shims](#configuration-and-shims) you list, and at `fallback` and
`full` the automatic ones (see [Levels](#levels)), which those processes
inherit through `PATH`. flatpark-spawn does not put the library back (see
[Decided against](#decided-against)).

A command the app must keep running from its own sandbox even though the
host has one of the same name goes under `local` (Parkland, or):

```sh
flatpark-spawn set com.visualstudio.code local+=python3 local+=ssh
```

## Levels

Each app runs at one level, set in Parkland after the switch, or with
`flatpark-spawn set` (for all apps, or for one; see below):

| Level | What the app's normal operation runs on the host | What malicious code in the app can do |
|---|---|---|
| `explicit` | only what is asked for explicitly: `flatpark-spawn CMD`, `host-spawn`, a terminal's host shell, and [shims](#configuration-and-shims) | run any command on the host as you |
| `listed` | the above, and the commands listed under `forward` | run any command on the host as you |
| `fallback` (the default) | what the sandbox lacks (`git`, `node`, `gh`), and what `forward` lists; the sandbox's own `sh`, `cat`, `python3` stay in the sandbox. Automatic shims last in `PATH` | run any command on the host as you |
| `full` | as if the app were installed on the host: everything the host has, the host's copy first, also for names the sandbox has too, where the library sees the exec; automatic shims last in `PATH`; your home directory and `/tmp` | run any command on the host as you |

`off` is still accepted (an app at `off` with the switch on
routes nothing, and the host side refuses every request), but it is no
level in Parkland: the switch is what turns flatpark-spawn off.

**Automatic shims** (`fallback` and `full`): the host side keeps, for each
app that is on, one link per command name in the host's search path (the
login shell's `PATH` in `$HOME`, plus `include_path`, minus `exclude_path`
and the app's `local` names), in
`~/.local/share/flatpak/flatpark-spawn/apps/<app-id>/auto-<version>`. The
library puts that directory last in `PATH` at `full` and `fallback`,
nowhere below. It is what makes statically linked programs (Go, musl
Rust), processes without the library (VS Code's extension host) and shells
that do not exec what they cannot find (zsh, dash) reach a command only
the host has: they all go by `PATH`. A name the sandbox has too stays the
sandbox's for them (list it under `shims` to send it to the host); the
app's own scripts set up the sandbox with those (`env`, `ln`, `realpath`
in VS Code's launcher). It is made at the app's first
request to the host and renewed when the search path's directories change;
until then the library (for dynamically linked callers) covers the gap.
Tools a project directory adds (mise's per-project ones) get no automatic
shim; the library still finds them per directory.

**Home and `/tmp`** (`full`): the switch adds `--filesystem=home` and
`--filesystem=/tmp` to the override, so that a path a host command
printed or wrote, a project the app opens, and the app's own view are the
same. Leaving `full` (or switching off) removes
them again, unless they were in the override or the manifest before.
Restart the app after a change to or from `full`.

The levels from `explicit` to `full` limit what the app's ordinary work
puts on the host, for instance whether a `git status` the app runs on a
project it just opened runs that project's hooks on the host or in the
sandbox. They do not stop code in the app that wants to reach the host:
with `--talk-name=org.freedesktop.Flatpak` it can call the session helper
itself. Only switching it off is a boundary.

What stays in the sandbox even at `full`, on purpose: a command whose
arguments or working directory name sandbox-only paths (`/app`, ...) when
the sandbox has it, an absolute path that exists in the sandbox
(`/usr/bin/python3`), `fexecve`/`execveat`, and anything graphical
(themes, fonts, portals): that is not flatpark-spawn's.

### Changing levels: `set` and `check APP-ID`

Parkland does this in its window. On the command line, on the host:

```sh
flatpark-spawn check com.visualstudio.code
flatpark-spawn set com.visualstudio.code level=listed forward+=node
flatpark-spawn set com.visualstudio.code shims-=nvim local+=python3
flatpark-spawn set com.visualstudio.code level=default   # follow default: again
flatpark-spawn set com.visualstudio.code --reset          # remove its entry altogether
flatpark-spawn set --default level=explicit
flatpark-spawn set --default level=unset                  # remove default: (fallback)
```

These work on the host (rpak will have the same as `rpak spawn set`).
Inside an app they only say so: they print the host command to run (the
payload's `flatpark-spawn`, which has the same path on the host) and exit
2.

- `level=LEVEL`; `level=default` removes the app's own level;
  `--reset` removes the app's whole entry (`apps.<id>`), and
  `set --default level=unset` removes `default:` itself.
  `forward+=NAME` / `forward-=NAME` (per app only), `local+=` / `local-=`,
  `shims+=` / `shims-=`; one name per argument, as many arguments as you
  like, applied together or not at all.
- For an app, `local` and `shims` add to the global lists: removing a name
  the app inherits writes `-NAME` in its own list, adding it back removes
  the `-NAME`. A list that becomes empty is removed, and so is an app entry
  with nothing left in it.
- It edits config.yaml in place: your comments, the order of the keys and
  the layout of everything else stay as they are (new keys go after their
  siblings, new lists as `[a, b]`). It does not touch a file with an error
  (fix it first; `check` shows it), and writes the file atomically.
- set changes no permission. For an app that is on, it then does what
  `sync` does: the app's policy and shims, and its override where the
  level moves to or from `full`. `set --default` does that for every app
  that is on. For an app that is off it says so.
- It prints what changed and when the app follows: a wider or a narrower
  setting within about 30 s (restart the app to apply it at once); shims,
  home and `/tmp` of `full`, and anything wider from `explicit` after a
  restart (at `explicit` the app asks the host only through shims and
  explicit calls, so a wider setting would otherwise wait for the next of
  those).

`check APP-ID` shows the app's level and where it comes from
(`apps.<id>.level` or `default:`), its lists with what is inherited from
the global ones, whether the switch is on (with which payload, whether
the talk-name is the switch's, and whether an override took it away
again), and the host side's [status file](#configuration-and-shims): what
it found on the host for each `forward` and shim name. It exits 1 when
something is marked ✗.

## What runs where

| The app runs | `off` | `explicit` | `listed` | `fallback` | `full` |
|---|---|---|---|---|---|
| a bare name the sandbox has too (`cat`, `sh`) | sandbox | sandbox | host if under `forward` | sandbox; host if under `forward` | host |
| a bare name only the host has (`git`, `node`), by exec or through bash's `command not found` | sandbox (not found) | sandbox (not found) | host if under `forward` | host | host |
| an absolute path missing in the sandbox (`/usr/bin/nvim`, `~/.local/bin/x`) | sandbox (ENOENT) | sandbox (ENOENT) | host if the path, or its basename, is under `forward` | host | host |
| a shim (`nvim` with `shims: [nvim]`), from any process, with or without the library | not made | host | host | host | host |
| a command found by `PATH` alone: a static program, a process without the library, zsh/dash | sandbox (not found) | sandbox (not found) | sandbox (not found) | host if the sandbox lacks it (automatic shim last in `PATH`) | host (automatic shim first in `PATH`) |
| `flatpark-spawn CMD`, `host-spawn` | refused | host | host | host | host |

Wherever the table says host:

- a bare name is found in the login-shell PATH of the command's working
  directory (so a project's mise/asdf pins apply) and `include_path`; when
  the host does not have it after all, the sandbox's own copy runs, and
  with neither it fails with ENOENT / 127, exactly as without
  flatpark-spawn;
- a command whose arguments or working directory are sandbox-only paths
  (`cat /app/x`, `sh -c 'cat /tmp/x'`) stays in the sandbox, if the sandbox
  has it (and what it runs then has no shims in `PATH`);
- names under `local` stay in the sandbox,
  also when `forward` lists them;
- an absolute path missing there too gives an ENOENT message and exit 127.

At every level:

- an absolute path that exists in the sandbox (`/usr/bin/python3`) runs
  there; at `full` that includes the host's own files, which the app then
  sees (`~/.local/bin/x` runs in the sandbox, from the host's disk);
- an absolute path missing in the sandbox under a location the host does
  not have (`/app/x`, `/run/host/x`, a private `/tmp/x`) stays there
  (ENOENT);
- a relative path (`./x`) runs in the sandbox.

Sandbox-only paths in arguments and the working directory: `/app`, `/usr`,
`/bin`, `/sbin`, `/lib*`, `/tmp` and `/var/tmp` (unless the app has
`--filesystem=/tmp`, as at `full`), `/run/flatpak`, `/run/host`, `/.flatpak-info`,
`/dev/fd`, `/proc/self/fd`. `/etc` is not on the list. For the program being
run, the list is shorter: `/usr`, `/bin`, `/sbin` and `/lib*` are left out,
since the host has those trees too and a file the runtime lacks there can
only be the host's. The reasoning, and how a command's host environment is
put together, are under [How it works](#how-it-works).

## Configuration and shims

Settings (levels, lists, shims, where to look for commands) are changed in
Parkland, or with [`flatpark-spawn set`](#changing-levels-set-and-check-app-id)
on the host (later also `rpak spawn set`). Both bring the apps that are
on up to date at once.

They are kept in `~/.local/share/flatpak/flatpark-spawn/config.yaml`
(below the Flatpak user directory, `$FLATPAK_USER_DIR` or
`$XDG_DATA_HOME/flatpak`), for every app flatpark-spawn is on for. Only the
host side reads it, and Flatpak hides that directory from apps, also from
those with `--filesystem=home`, so no app can change its own level.
Without the file every app runs at level `fallback` with nothing listed.

The format, for reference (Parkland and rpak write it; `set` keeps its
comments and layout):

```yaml
# The level of an app without an entry below (off, explicit, listed,
# fallback, full); fallback when not set.
default: fallback

# Where to look for the commands apps run. First the login shell's PATH
# (what your terminal has, project pins from mise/asdf included), then
# include_path. exclude_path is skipped, also when the login PATH has it.
use_login_shell_path: true
include_path:
  - /opt/tools/bin
exclude_path:
  - /snap/bin

# Shims: a link per command, first in the app's PATH, that runs it on the
# host. For programs that look for a command on disk before running it,
# and for processes without the preload library (VS Code's extension
# host), at levels below fallback (fallback and full have automatic shims
# for every host command).
shims:
  - nvim
  - rg

# Names that always stay in the sandbox, for every app.
local: []

# Per app: its level and lists. forward: names (or absolute host paths)
# that always go to the host; local and shims are added to the global
# lists, and -name removes a global entry for this app.
apps:
  com.visualstudio.code:
    level: listed
    forward: [git, gh, mise]
    shims: [rg, -nvim]
    local: [python3]
  com.example.Terminal:
    level: explicit
```

- `apps.<id>` takes only `level`, `forward`, `local` and `shims`;
  `include_path`, `exclude_path` and `use_login_shell_path` are for all
  apps. `local` wins over `forward`. `forward` is ignored at `explicit`
  (`check` warns).
- `include_path`, `exclude_path`: absolute paths or `~/...`.
- A bare command name is run only if it is found in the search path: the
  login PATH (unless `use_login_shell_path: false`), then `include_path`,
  minus `exclude_path`. The command gets that search path as its `PATH`.
- An absolute path (`/usr/bin/nvim`) needs no `include_path`. Under an
  `exclude_path` directory it is treated as missing on the host.
- A change reaches the apps that are on through `set` and Parkland, which
  bring each app's policy and shims up to date, and its override where a
  level moved to or from `full` (`flatpark-spawn sync` does the same for
  the file as it is). Running apps follow at their next request to the
  host (a lookup, a forwarded command, `flatpark-spawn CMD`). An app at `listed`, `fallback` or `full` whose policy is 30 s old
  also asks for it again before its next command, so a wider level or list
  arrives within about 30 s even where the old one would never ask the
  host (a name not under `forward`). For a narrower one, a command the app
  ran in the 30 s before may still be started on the host directly until
  then. Restarting the app applies it at once. At `explicit`, a wider
  setting waits for the next shim or explicit call (restart to be sure).
- Shims are made on the host (`sync`, `set`, Parkland), one link per name
  in `~/.local/share/flatpak/flatpark-spawn/apps/<app-id>/shims-<version>`,
  next to the two that are always there (`flatpark-spawn` and
  `host-spawn`: the command itself, never forwarded as a shim),
  whether or not the host has the command (from inside the sandbox nobody
  can tell): one the host lacks says `command not found` (127), as running
  it directly would. Restart the app after adding the first one (the
  directory goes into `PATH` when a process starts). `check` and the
  status file say which names the host has. A shim also respects
  `local` and the sandbox-only paths of [What runs
  where](#what-runs-where), like the library.
- A mistake in the file (an unknown key, a wrong type, a YAML error) makes
  flatpark-spawn ignore the whole file and print a warning. Commands then
  run as without the file (level `fallback`), except when the file has
  `apps:` or `default:`: then every app runs at `explicit` until it is
  fixed, so that a typo cannot widen what you narrowed. Find the problem
  with:

```
$ flatpark-spawn check      # in the app (or on the host)
config: ~/.local/share/flatpak/flatpark-spawn/config.yaml (found)

default                fallback
this app               listed (com.visualstudio.code, from apps.com.visualstudio.code)
use_login_shell_path   ✓ 14 directories (login shell in ~)
include_path
  ✓ /opt/tools/bin
exclude_path
  - /snap/bin

shims
  ✓ nvim → /usr/bin/nvim
  ✗ rg   not in the search path; not created

in this app (~/.local/share/flatpak/flatpark-spawn/apps/com.visualstudio.code/shims-0.4.0)
  flatpark-spawn
  host-spawn
  nvim
```

It shows the configuration as the host side reads it, and for the app it
runs in, its level and its current shims (`check APP-ID` above is about
one app's policy instead). It exits 1 when
something is marked ✗ or the file has an error. Run on the host directly,
it shows the configuration only. `flatpark-spawn -- check` runs a host
command named `check`.

For each app, the host side also records what it found for the app's shims
and `forward` names, its level and any error in the file, in
`~/.local/share/flatpak/flatpark-spawn/status/<app-id>.json`, at the app's
first request to the host and after the file changes. Parkland reads it.
It never records which commands ran.

**vscode-neovim.** The extension runs in VS Code's extension host, which
has no preload library. It looks for `nvim` on disk before running it, so
neither the library nor bash's fallback can help. With a shim for it
(at `fallback` and `full` the automatic shims have one already; below,
`flatpark-spawn set com.visualstudio.code shims+=nvim`)
it finds the shim and starts the host's nvim with its default settings.
Leave `vscode-neovim.neovimExecutablePaths.linux` unset (or set it to
`nvim`). An absolute path such as `/usr/bin/nvim` does not work there: the
extension host has no library to send it to the host.

To switch flatpark-spawn off for one app: its switch in Parkland, or
`flatpark-spawn disable APP-ID` on the host.

## The command

The payload also has the command itself, for apps and users that run host
commands explicitly. In an app that is on it is in `PATH`, as a link in
the app's shim directory (at every level but `off`):

```
flatpark-spawn [options] [command [args...]]
```

(the file is `$FLATPARK_SPAWN_ROOT/<version>/bin/flatpark-spawn`). Run by
that name it is always the app's own command, never forwarded to a
`flatpark-spawn` the host may have. On the host, use the tarball's copy (or
rpak).

Without a command it opens the user's login shell on the host. A
pseudo-terminal is allocated when stdin and stdout are both terminals and
the command runs in the terminal's foreground, never for pipes. Options: `-pty`, `-no-pty`, `-cwd DIR`, `-env VAR,...` (variables
to pass in addition to the filtered environment), `-version`.

### host-spawn compatibility

Called as `host-spawn` (in an app that is on, a link of that name is in
`PATH`, next to `flatpark-spawn`; any link whose name starts with
`host-spawn` does the same) it takes [host-spawn](https://github.com/1player/host-spawn)'s command line:
`-pty`, `-no-pty`, `-cwd`, `-env` (default `TERM`, and only the listed
variables are passed), `-version`, and no command opens `$SHELL`. A PTY is
allocated when stdout is a terminal, as upstream does. A symlink with any
other name runs that command on the host, as host-spawn's shims do. Existing
terminal configurations such as VS Code's `"path": "host-spawn"` keep working.

## Known limits

- Levels are no security boundary (see [Levels](#levels)): they narrow
  what the app's normal operation does on the host, not what code in an
  app with the talk-name can do. The switch is.
- The level is enforced by the host side and cached in the app's
  directory below ROOT. A changed level takes effect at the app's next
  request to the host, or within about 30 s (at `listed` and up the app
  asks for its policy again when it is that old); until then a command it
  ran in the last 30 s can still start on the host directly. Restart the
  app to apply it at once. Shims and home and `/tmp` of `full` follow at
  the next start.
- At `explicit` and `listed`, bash's fallback for a command the sandbox
  lacks prints `sh: NAME: command not found` (127) itself, in English.
- When the host does not answer within 5 s (a hung session bus, proxy or
  agent), a command that was waiting for it runs as if the host did not
  have it: the sandbox's copy, or not found. In a signal handler (a crash
  reporter's) the host is not asked at all: a name not yet known to be on
  the host runs in the sandbox.
- Sockets of a family the sandbox refuses (AF_VSOCK) are created on the
  host from level `listed` up.
- Statically linked callers (Go programs, musl Rust such as Codex) are not
  seen by `LD_PRELOAD`: below `fallback` they reach the host only through
  shims you list, at `fallback` and `full` through the automatic shims
  (whatever finds a command by `PATH`); what they run through `sh -c` or
  another dynamic program is seen by the library as usual.
- Shells other than bash do not run bash's fallback: zsh and dash find
  host commands through the automatic shims only (`fallback` and `full`);
  fish has a fallback of its own in the payload
  (`share/fish/vendor_functions.d`, which the library adds to
  `XDG_DATA_DIRS`), which runs the host's command but always leaves
  `$status` at 127, as fish does after any command-not-found hook.
- The host cannot see the sandbox: a script in `/app`, an argument naming an
  `/app` file, or a callback such as `GIT_ASKPASS=/app/...` does not work on
  the host.
- `fexecve`/`execveat` are not forwarded.
- A process whose parent removed `LD_PRELOAD` has no library: VS Code's
  extension host and pty host and everything they start. There only shims
  (yours, and the automatic ones at `fallback` and `full`) and bash's
  fallback for commands the sandbox lacks reach the host; at `listed` and
  below a same-name command (`git`) runs in the sandbox.
- The automatic shims are made at the app's first request to the host:
  right after switching on (or after a new session) a process that goes by
  `PATH` alone finds them once some other command has reached the host.
  A tool only a project directory has (mise, direnv) gets none.
- A program started as the local fallback of a shim (an argument naming
  `/app`, a name under `local`), and everything it starts, has no shims in
  `PATH`.
- At `full` a bare `env`, `sh` or `python3` the app runs goes to the host
  like every other command the host has (the app's launcher included);
  an app that must keep one in the sandbox lists it under `local`.
- When the payload an app's override names is gone (removed by hand),
  every process of the app prints `ERROR: ld.so: object ... cannot be
  preloaded` on stderr and runs as without flatpark-spawn; tools that
  treat any stderr output as failure may then fail. `flatpark-spawn
  status` and Parkland report it.
- An absolute path missing in the sandbox and on the host alike
  (`/usr/bin/nope`) has already been handed to the host when that turns out:
  the caller sees `No such file or directory` and exit 127 (a shell reports
  127 as it would anyway), but Python's `subprocess` gets returncode 127
  rather than `FileNotFoundError`. A bare name missing everywhere still
  fails exactly as without flatpark-spawn, unless an automatic shim of the
  same name is in `PATH` (the host had it when the set was made): then it
  is the shim's 127 `command not found`.
- From a terminal, a forwarded command gets a terminal of its own on the
  host (so `/dev/tty`, sudo and ssh prompts, editors, fzf and less work),
  and Ctrl-C interrupts it. Ctrl-Z typed on the terminal does nothing; a
  stop sent by the calling shell (`kill -TSTP`) works. Keys typed ahead
  while such a command runs go to it, and are lost if it does not read
  them. A background job of the terminal gets no terminal of its own (as
  a native background job, it should not use one).
- A forwarded command costs about 5 ms (a D-Bus round trip through the
  Flatpak session helper); a local one about 50 µs more than without
  flatpark-spawn. The first command in a directory not seen before costs
  one run of the user's login shell more (about 75 ms here), since the
  login PATH is taken per directory.
- After `mise use` switches a tool's version, the host may run the old one
  for up to about a minute and a half (cached login PATH).
- The payload directory is below Flatpak's own user directory
  (`~/.local/share/flatpak/flatpark-spawn`), which Flatpak ignores today
  (`flatpak repair` leaves it alone) but does not promise to.
- The library needs glibc 2.34 or later in the app's runtime (freedesktop
  22.08 and later). On an older runtime it fails to load: one ld.so line
  per process, the app runs as without it.

## How it works

### The pieces

| Piece | What it is | What it does |
|---|---|---|
| `libflatpark-spawn.so` | C, `LD_PRELOAD` | Its constructor finds its own payload (`dladdr`), puts the shim directories into `PATH` and the payload's `share` into `XDG_DATA_DIRS`. It hooks the exec and posix_spawn families and decides where each runs (`preload/route.c`, a pure function the Go tests call through cgo). It creates sockets the sandbox refuses (AF_VSOCK) on the host. |
| `flatpark-spawn` | one static Go binary | The user's command (`check`, `set`, `enable`, ...) and host-spawn's; a shim, when run through a link in a shim directory; the sandbox side of a forward (internal `--x-*` modes); and, run on the host through `HostCommand`, the agent: the only reader of config.yaml, the writer of each app's policy and automatic shims. |
| fish's fallback | `share/fish/vendor_functions.d/` | fish's command-not-found hook, like bash's. |
| `deploy`, `spawnconf` | public Go packages | The switch and the configuration, shared by the command, Parkland and rpak, so that switching on means the same everywhere. |

A forwarded bare name, with a warm cache:

```
app: execvp("git")                                sandbox                     host
  └ library: route → host
     └ execve(<payload>/bin/flatpark-spawn --x-exec git git args...)
        └ cache d/<cwd>/host/git (full path, < 30 s) ── HostCommand(/usr/bin/git args..., PATH=the search path) ──→ git
        └ waits for HostCommandExited, forwards signals, exits with git's status or signal
```

Without a fresh entry it asks the agent instead: `HostCommand` runs the
payload's `flatpark-spawn --x-agent` on the host (the payload has the same
path on both sides), with a control socket as fd 3. The caller's
environment goes as the first packet on it (not in argv: `/proc/PID/cmdline`
is readable by every user). The agent looks the name up, answers
`found` / `none` / `nocwd` with the full path, the search path and a
generation, and `execve`s the command in the same process. The caller's
PID is the flatpark-spawn process for the whole run, so to the caller it is
an ordinary child. Control packets are limited to 128 KiB each way (one
SOCK_SEQPACKET packet must fit the socket buffer); an environment too large
fails the forward, and the command falls back to the sandbox.

### Routing

The library acts only when `FLATPARK_SPAWN_ENABLE=1` is in the exec's own
environment. For a bare name (`execvp`, `posix_spawnp`, and an `execve`
whose argv[0] is a bare name equal to the basename of a path in `PATH`,
which is how Python's `subprocess` and bash try each `PATH` candidate), in
this order: under `local` → sandbox; the sandbox has it and an argument or
the cwd mentions a sandbox-only path → sandbox; then by level (see the
table in [What runs where](#what-runs-where)), asking the host once and
caching the answer per directory. A path in a shim directory is routed as
its bare name. An absolute path that exists in the sandbox runs there; one
that does not goes to the host, unless it lies under a location the host
does not have.

Sandbox-only paths are matched at word boundaries (after the start or one
of `` \t\n'"=:;(`,<>|&@{ ``), so `/application` and the `/app/` inside a
URL do not count; `-I/usr/include` is missed. Two lists answer two
questions: an argument naming `/usr`, `/bin` or `/lib*` means the
sandbox's runtime files (fc-cache, compiler include paths), but a program
path there the sandbox lacks can only be the host's (`/usr/bin/nvim`).
`/etc` is shared on purpose (`cat /etc/os-release` should say the host's
distribution), and so are `~/.var/app/<id>`, `$XDG_RUNTIME_DIR/app/<id>`
and the document portal: they are the same path on the host. `/tmp` is
private unless the app has `--filesystem=/tmp` (read from
`/.flatpak-info`); `--filesystem=host` does not share it. `/var/run/host`
and `/var/run/flatpak` are private too (VS Code's launcher links
`/var/run/host/etc/shells`).

A name missing everywhere fails as it would without flatpark-spawn
(ENOENT, Python's `FileNotFoundError`, a shell's 127); a command's own exit
127 is a different thing, and the agent's `none` reply keeps them apart.

### The host side

- **The search path** is the login shell's `PATH` in the command's working
  directory, so mise, asdf, nvm and direnv pins apply, then `include_path`,
  minus `exclude_path`. The login shell runs as `$SHELL -l -i -c` in a new
  session with no terminal, stdin from `/dev/null`, stderr dropped and a
  10 s limit, so nothing an rc file does reaches the caller. Its result is
  cached per directory in `$XDG_RUNTIME_DIR/flatpark-spawn/login-path.d/`
  for 60 s, refreshed on a failed lookup (at most every 2 s). Tools that
  change `PATH` only in a prompt hook (`direnv hook`) are not seen.
- **The command's environment** starts from the session helper's (the
  host's `HOME`, `DISPLAY`, D-Bus and ssh-agent addresses) with the
  caller's on top, so `GIT_TERMINAL_PROMPT=0` or `LC_ALL=C` still arrive.
  Left out: what describes the sandbox (`PATH`, `LD_*`, `FLATPAK_*`,
  `XDG_*`, runtime layout variables), what the host has its own value for
  (`HOME`, `SHELL`, `DISPLAY`, `SSH_AUTH_SOCK`, ...), values naming a path
  the host does not have (`GIT_ASKPASS=/app/...`) and
  `ELECTRON_RUN_AS_NODE`. The list is `internal/sandbox/env.go`.
- **The working directory** is the caller's. When the host does not have
  it, the agent says so (`nocwd`) and the command runs in the sandbox if
  it can; it is never silently replaced by `$HOME`.

### Policy, caches and when a change applies

Everything per app is in `ROOT/apps/<app-id>/`, the same path on both
sides, writable by that app only (it holds the talk-name anyway):

- `policy`: the app's level and lists as the agent resolved them, one field
  per line (`format 1`, `gen`, `level`, `forward NAME`, `local NAME`). The
  agent writes it before it answers; the switch, `set` and `sync` write it
  with `gen 0`, so a cold start has it. Without a policy the library
  behaves as at `explicit`; one in a format it does not know (another
  version's) counts as none and is replaced before the next command.
- `d/<cwd-key>/`: the lookup cache, per working directory (FNV-64a of the
  physical cwd, the same in C and Go). `host/<name>` holds the host's full
  path; within 30 s it is started directly through `HostCommand`, without
  the agent. `none/<name>` is a negative entry: 60 s when the sandbox has
  the command, 3 s when neither side does. A new generation (the search
  path, its directories' mtimes, config.yaml's fingerprint) clears the
  directory.

So a change to the configuration reaches a running app at its next request
to the host. At `listed` and up the app also asks again before its next
command when its policy is older than 30 s, so a wider setting arrives
within about 30 s even if the old one never asks the host. A narrower one
waits at most for the 30 s of a direct start. `explicit` does not refresh
(the app does not ask the host on its own there), and a new shim directory,
the switch and home and `/tmp` of `full` need a restart, since `PATH` and
the override are read when a process starts. In a signal handler or a
vfork child the policy is not refreshed.

### Shims

A shim is a link to the payload's `flatpark-spawn` in
`apps/<id>/shims-<version>/` (the names you list) or
`apps/<id>/auto-<version>/` (automatic ones). It exists on disk and is
found through `PATH`, so it works where the library cannot: processes
whose parent removed `LD_PRELOAD`, static programs, shells that look up
commands themselves, and programs that check for a file before running it
(vscode-neovim's `findNvim`, `which`).

Run as a shim, the command recognizes itself by the path the kernel ran
(`AT_EXECFN`), not argv[0]. It routes like the library: `local` and
sandbox-only paths keep it in the sandbox, otherwise the host, and the
sandbox's own copy when the host lacks it; an automatic shim also follows
the level (at `fallback` the sandbox's copy first). A command run locally
this way gets `PATH` without the shim directories and
`FLATPARK_SPAWN_SHIM_DEPTH` (counted, 126 at 8): a shim reached again below
it (a launcher putting `PATH` back by hand) runs the sandbox's copy
directly, and the library's constructor does not put shim directories back
below it.

Automatic shims are written by the agent, at `fallback` and `full` while
the app is on: every executable name in the search path of `$HOME`, minus
`local` and a few reserved names (`flatpark-spawn`, `host-spawn`,
`flatpak-spawn`, `xdg-open`, `xdg-email`, `zypak-*`, `ld*.so*`). A stamp of
the search path decides when to rebuild; a new set replaces the old one by
renaming a symlink, so no process sees half a set. They go last in `PATH`,
at `full` too: VS Code's launcher (`exec env PATH=... zypak-wrapper.sh`)
broke when they came first and its `env`, `ln` and `realpath` ran on the
host. At `full` a name the sandbox has goes to the host only where the
library sees the exec.

### Shells

bash's `command_not_found_handle` arrives as the exported function
`BASH_FUNC_command_not_found_handle%%`, from the override (so the
outermost bash `flatpak run` starts has it) and again from the library's
constructor in every process (for `sh -c` and nested shells). The
constructor calls libc's `setenv` through `dlsym(RTLD_NEXT)` and also
updates the `envp` array `main` received: bash defines its own `setenv`
and builds its variables from that array, so without both, a bash
launcher and everything it starts would not see the new `PATH`. fish
reads its hook from `XDG_DATA_DIRS`, which the constructor extends; zsh
and dash take no hook from the environment and rely on automatic shims.

### Terminals

A forwarded command whose stdin, stdout or stderr is a terminal, called in
that terminal's foreground, gets a new pseudo-terminal: the terminal fds
become its slave and the rest are passed as they are, so `ls | fzf` keeps
its pipes. The slave becomes the host process's controlling terminal (by
the session helper, or by the agent from fd 5 when stdin is not a
terminal), so `/dev/tty`, sudo, ssh, editors and fzf work. The caller's
terminal is set raw only after the host has found the command, and always
restored, also when stopped or killed.

The foreground check cannot compare process groups (outside the sandbox's
PID namespace they read as 0). It opens `/dev/tty` anew, non-blocking, and
does a 0-byte read with SIGTTIN blocked: the kernel's job control gives a
background group EIO. A blocking read on the caller's fd would wait for
the next key whenever another thread reads the terminal. A background job
gets no pseudo-terminal, like a native one. Ctrl-Z typed on the terminal
does nothing: the host process leads its own session in an orphaned process
group, where the kernel drops a terminal's SIGTSTP.

### The exec path

Chromium, node-pty and libuv fork in threaded processes and exec in the
child; Python and glibc's `posix_spawn` use vfork children that share the
parent's memory. Between a hook's entry and the exec, the library
therefore does only async-signal-safe work: no malloc, no stdio, no
`getenv`, no `getcwd` (the raw system call instead), no
`posix_spawn_file_actions_addopen`. `TestNoHeapOrStdioImports` checks the
library's imports. `dlsym` and `setenv` run only in the constructor.

Crash reporters exec from signal handlers on 16-32 KiB alternate stacks,
and 32 KiB thread stacks are legal. The hooks' own code uses at most
2048 bytes of stack on any call chain (`TestStackBound` sums gcc's
`-fstack-usage` along the call graph; the deepest is about 1.7 KiB on both
architectures). Larger buffers live in a per-process scratch block mapped
once and claimed per call (a temporary `mmap` when it is taken), and
argument arrays beyond 16 entries are mapped too. `TestSmallStacks` execs
from a 16 KiB alternate stack and a 32 KiB thread at every level.

In a signal handler (on the alternate stack, or with a fault signal
blocked) the library does not ask the host: an unknown name runs in the
sandbox. A vfork child asks as usual (Python's `subprocess` execs there),
but does not refresh the policy. Every wait for the host is bounded: the
command gives up after 5 s, the library kills it after 7 s (`pidfd`).

### The switch and the payload

- **Where the payload lives.** Below `~/.local/share/flatpak/`, which
  Flatpak hides from every app, including those with
  `--filesystem=home`. Anywhere an app can write, a library it changed
  would be loaded into another app that has the talk-name. config.yaml and
  the status files are there for the same reason.
- **Versions.** Each version has its own directory, and a running app keeps
  the one it started with, so its library and command always match. A
  manager moves an app only up, never to an older payload; a payload of an
  existing version with different content is refused. `deploy.GC` keeps
  every version an override names and the newest two.
- **The override.** It is edited line by line: only the switch's entries
  change, everything else is written back as it was, and switching off
  gives the file back byte for byte. The talk-name, home and `/tmp` are
  removed only when the switch added them (`FLATPARK_SPAWN_TALK`,
  `FLATPARK_SPAWN_FS`). `PATH` and `XDG_DATA_DIRS` are not in it: an
  override replaces a value whole and would hide what the app's metadata
  and extensions add.

### Decided against

- **Putting the library back** into children whose parent removed
  `LD_PRELOAD`. Tried: VS Code then crashed at start. Its CLI removes
  `LD_PRELOAD` and restarts Electron, which zypak wraps again only when
  `LD_PRELOAD` is empty; with the library put back, the main process ran
  without zypak and Chromium's SUID sandbox check was fatal. Narrower
  variants depend on VS Code, zypak and Chromium internals, app by app.
  Shims cover these processes instead.
- **A shared Flatpak extension.** Only an app's own manifest can declare
  one, so apps from Flathub could never use it. The switch writes the
  user's override instead, for any app.
- **A Flatpak app of its own** for the payload: metainfo, install paths to
  find, running apps losing the library on update.
- **A pipelined D-Bus connection** (writing SASL, Hello, AddMatch and
  HostCommand at once): it saved about 0.4 ms per forward but needed
  godbus internals.

### Performance

Medians from the e2e runs (x86_64, freedesktop 26.08 / GNOME 51): a
forwarded `true` 4.5-6 ms (target 6 ms; about 1 ms of it is the Go
runtime's start, 1.5 ms `HostCommand`); a bare name only the sandbox has,
from the second call, 0.46 ms (0.42 ms without the library); a name
neither side has 0.05 ms; a local exec 20-80 µs more than without the
library. The e2e reports a time over its target as slow and fails at three
times the target.

## Building and testing

```
make            # lint, unit tests, build
make test       # Go unit tests, including the C routing rules through cgo
make payload    # .build/dist/flatpark-spawn-<version>-<arch>.tar.gz
make e2e        # see below
```

The tests of the command line (`enable`, `disable`, `sync`, `status`,
`set`, `check APP-ID`) run it with a temporary `HOME`, XDG directories and
Flatpak installation (`FLATPAK_USER_DIR`, `FLATPAK_SYSTEM_DIR`,
`FLATPAK_CONFIG_DIR`, and so ROOT below it), calling a fake flatpak
through `FLATPARK_SPAWN_FLATPAK`: your config.yaml and overrides are never
touched. The deploy package's tests check the override entries, that
writing them and removing them again gives the override file back byte for
byte, only up, `Check` and `GC`.

`make e2e` builds the payload (and a second one, version 999.0.0, for the
upgrade) and two test apps with nothing of flatpark-spawn in them
(freedesktop 26.08 and GNOME 51), installs the apps into a Flatpak user
directory of the run's own (`.build/e2e-run/flatpak-user`; the runtimes
come from your installations, read only), switches flatpark-spawn on for
them with `flatpark-spawn enable` from the unpacked tarball, and runs: the
matrix (at level `full`), the checks of every level
(`tests/e2e/levels.sh`), the timings, and the switch's checks
(`tests/e2e/switch.sh`: the user's override entries kept, automatic shims
for a static Go program at `full` and `fallback`, home and `/tmp` at
`full` and their removal below it, a cold start, a missing payload,
bash's fallback in the outermost bash, fish's if the runtime has fish, an
upgrade, only up, and `disable` giving the override back byte for byte),
in both apps; then it removes everything it added. ROOT is
`.build/e2e-run/root` (`FLATPARK_SPAWN_ROOT`); your overrides, your ROOT
and the old config locations below `~/.config` and `~/.local/state` are compared
before and after. It needs flatpak, `org.flatpak.Builder`, the two
runtimes with their SDKs, go and `script(1)`, and installs the Electron
BaseApp for the run if it is missing. `E2E_KEEP=1 make e2e` leaves the
test setup in place; `tests/e2e/run.sh --clean` removes it.

Names (`flatpark-spawn`, `FLATPARK_SPAWN_*`, the directories below ROOT,
...) are defined once, in `names.mk`; `make gen` regenerates
`internal/names` and `spawnconf/names.go`.

Two public Go packages, pure Go, no cgo, for Parkland, rpak and other
tools:

- `github.com/flatpark/flatpark-spawn/spawnconf`: the configuration's
  schema, ROOT and the files below it, the per-app policy (`Resolve`), the
  routing rules (`Route`, the same as the library's, tested against it),
  the status file and changes to config.yaml that keep its comments and
  layout (`Edit`).
- `github.com/flatpark/flatpark-spawn/deploy`: the switch. `Install` (a
  payload below ROOT), `Entries` (the override entries for an app, a
  payload and a level), `Owned`/`OwnedIn`, `WriteOverride`/`RemoveOverride`
  (editing the override file in place), `Sync` (policy and shims), `Check`
  and `GC`.

Releases: pushing a `v*` tag builds the x86_64 and aarch64 tarballs
(`bin/`, `lib/`, `share/`, `VERSION`, `LICENSE`) and publishes them with
their sha256 and sizes, which Parkland's manifest and rpak pin.

## Credits

The pseudo-terminal code (`internal/pty`), the host-spawn command line and
the approach of running commands through the Flatpak session helper's
`HostCommand` come from [1player/host-spawn](https://github.com/1player/host-spawn)
by Stéphane Travostino, under the MIT-0 license. Thank you.

## License

MIT, see [LICENSE](LICENSE).
