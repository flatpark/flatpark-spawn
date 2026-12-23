# gate

gate lets a Flatpak app use the host's command-line tools as if they were
installed in its sandbox: system commands, `~/.local/bin`, and what mise, nvm
or cargo put in your login shell's `PATH`. When the app runs `git status`, the
host's git runs, with your configuration, and its output, exit code and
signals reach the app as if it were a local child.

It works for any installed app, from any remote. The app's package is not
changed: gate is switched on per app through its user-level Flatpak override,
and switching it off takes the same entries out again.

**gate takes the Flatpak sandbox apart.** With it on, any code in the app can
run any command on the host as you, whatever the app's other permissions are.
It is for apps you would also install without a sandbox: editors, IDEs, AI
agents. Only switching it off is a security boundary.

Status: 0.1, a preview, used day to day with VS Code. It was called
flatpark-spawn before, whose last version was 0.4
([upgrading](#upgrading-from-flatpark-spawn)).

## Switching it on

In [Parkland](https://github.com/flatpark/parkland): the app's gate switch. Or
on the host, from the release tarball:

```sh
mkdir -p ~/opt/gate && tar -xzf gate-0.1.0-x86_64.tar.gz -C ~/opt/gate
~/opt/gate/bin/gate enable com.visualstudio.code
```

Restart the app afterwards.

```sh
gate disable com.visualstudio.code   # off; its settings are kept
gate status                          # the apps that are on, and leftovers
gate sync                            # apply a config.yaml edited by hand
```

Uninstalling Parkland leaves the apps switched on: switch them off first.

## Levels

A level says how much of the app's normal work goes to the host:

| Level | Runs on the host |
|---|---|
| `explicit` | only `gate CMD`, `host-spawn`, a terminal's host shell, and the shims you list |
| `listed` | also the commands under `forward` |
| `fallback` (default) | also every command the sandbox lacks |
| `full` | every command the host has, also when the sandbox has it too; the app sees your home directory and `/tmp` |

Levels limit what the app does in normal use, not what malicious code in it
can do. (`off` in config.yaml routes nothing, but the switch is the real off.)

```sh
gate check com.visualstudio.code     # level, lists, what the host has
gate set com.visualstudio.code level=listed forward+=git forward+=gh
gate set com.visualstudio.code local+=python3
gate set com.visualstudio.code level=default    # or --reset, for all of its settings
gate set --default level=explicit               # for apps without a level
```

Running apps follow within about 30 s. New shims, a move to or from `full`,
and anything wider from `explicit` need a restart of the app.

## What runs where

- A name both sides have (`python3`) runs in the sandbox, on the host at
  `full` or when it is under `forward`.
- A name under `local` always stays in the sandbox.
- A path that exists in the sandbox runs there. One it lacks
  (`/usr/bin/nvim`) goes to the host at `fallback` and `full`, or when it is
  under `forward`.
- A command with sandbox-only paths in its arguments or working directory
  (`/app`, `/usr`, a private `/tmp`) stays in the sandbox if the sandbox has
  it.
- What neither side has fails as it would without gate.

## Configuration and shims

`gate set` and Parkland write
`~/.local/share/flatpak/flatpark-gate/config.yaml`, which no app can see. Your
comments are kept.

```yaml
default: fallback             # the level of an app without its own
use_login_shell_path: true    # look in the login shell's PATH,
include_path: [/opt/tools/bin] # then here,
exclude_path: [/snap/bin]     # never here
shims: [nvim]                 # for every app
local: []                     # always in the sandbox, for every app
apps:
  com.visualstudio.code:
    level: listed
    forward: [git, gh]        # always to the host
    shims: [rg, -nvim]        # added to the global list; -name removes
    local: [python3]          # wins over forward
```

A shim is a link in the app's `PATH` that runs the host's command. Programs
that lose the preload library (VS Code's extensions) and static ones (Go, musl
Rust) need them. At `fallback` and `full` every host command has an automatic
one, last in `PATH`; `shims` adds others that come first.

With an error in the file, apps run at the defaults, or at `explicit` if the
file has `apps:` or `default:`. `gate check` shows the error.

## The command

In an app that is on, `gate` and `host-spawn` are in `PATH`:

```
gate [-pty|-no-pty] [-cwd DIR] [-env VAR,...] [command [args...]]
```

Without a command it opens your login shell on the host. `host-spawn` takes
[host-spawn](https://github.com/1player/host-spawn)'s command line, so
existing terminal profiles keep working.

## Known limits

- VS Code's extension host and pty host drop the library: there, a command the
  sandbox has too runs in the sandbox unless it is under `shims`.
- The host cannot see `/app`: scripts and callbacks there
  (`GIT_ASKPASS=/app/...`) do not work on the host.
- Automatic shims appear at the app's first request to the host. Tools only a
  project directory has (mise, direnv) get none.
- Ctrl-Z typed on a forwarded command does nothing.
- A path neither side has gives exit 127 instead of ENOENT, which Python's
  `subprocess` reports differently.
- fish finds host commands but leaves `$status` at 127.
- After `mise use`, the old version may run for up to 90 s.
- A forwarded command costs about 5 ms.
- The app's runtime needs glibc 2.34 or later (freedesktop 22.08).
- Not tested: fish's fallback, live window resizes, dynamically linked Rust
  callers.

## Upgrading from flatpark-spawn

Parkland's next start, or `gate sync`, copies the old config.yaml and rewrites
the overrides; restart the apps afterwards. The old directory
(`~/.local/share/flatpak/flatpark-spawn`) is removed once nothing has named it
for 14 days. The `flatpark-spawn` command and `FLATPARK_SPAWN_*` variables have
no alias.

## How it works

The switch puts a payload at ROOT/`<version>`, where ROOT is
`~/.local/share/flatpak/flatpark-gate`, and grants
`--talk-name=org.freedesktop.Flatpak`. The payload has two parts:

- `libgate.so`, an `LD_PRELOAD` library that hooks exec and posix_spawn and
  decides where each command runs;
- `gate`, a static Go binary: the command, the shims, and the agent, which
  runs on the host through Flatpak's `HostCommand`, finds the command and
  execs it.

### Routing

The rules are in `preload/route.c` and, the same, in `gateconf.Route`. `/usr`
in an argument means the sandbox's files; as the program's own path, when the
sandbox lacks it, it can only mean the host's. `/etc` counts as shared.

The host looks commands up in the login shell's `PATH` for the working
directory, so mise, asdf and nvm pins apply. The command gets the caller's
environment without what describes the sandbox (`internal/sandbox/env.go`).

### Policy, caches and when a change applies

ROOT/`apps/<app-id>/` holds the app's `policy` (its resolved level and lists)
and a cache of lookups per directory, both good for 30 s. Only the agent reads
config.yaml. Without a policy the library acts as at `explicit`.

### Shims

They are in `shims-<version>/` and `auto-<version>/` of the same directory. A
shim that ends up running the sandbox's copy takes the shim directories out of
`PATH`, so it cannot loop. Automatic shims go last because app launchers break
when their `env` or `ln` runs on the host.

### Shells

bash gets a `command_not_found_handle` through the environment, fish a function
through `XDG_DATA_DIRS`; zsh and dash rely on the automatic shims.

### Terminals

A command in a terminal's foreground gets a pseudo-terminal on the host, so
sudo, ssh, editors and fzf work. The foreground test is a 0-byte read with
SIGTTIN blocked, as process groups cannot be compared across PID namespaces.

### The exec path

Hooks run in vfork children, signal handlers and on small stacks: between
entry and exec there is no malloc, stdio or getenv, and at most 2048 bytes of
stack. Every wait for the host is bounded (5 s, then the sandbox's copy). The
tests in `internal/preloadtest` hold this.

### The switch and the payload

Flatpak hides ROOT from every app, also with `--filesystem=home`, so no app can
change the library another one loads. Each version has its own directory and
apps only move up; a running app keeps the one it started with. Of the
override, only the switch's own entries are edited.

### Decided against

- Putting the library back where a parent removed it: VS Code then crashes at
  start (zypak needs `LD_PRELOAD` empty).
- A shared Flatpak extension: only an app's own manifest can declare one.
- Pipelining the D-Bus handshake: 0.4 ms saved, at the cost of godbus
  internals.

### Performance

A forwarded `true` takes 4.5-6 ms, a local exec 20-80 µs more than without the
library. The e2e fails at three times its targets.

## Building and testing

```
make            # lint, unit tests, build
make payload    # .build/dist/gate-<version>-<arch>.tar.gz
make e2e        # in real Flatpak apps; tests/e2e/run.sh says what it needs
```

Names are defined in `names.mk`; run `make gen` after changing them. Pushing a
`v*` tag releases the tarballs. Parkland uses the public Go packages `deploy`
(the switch) and `gateconf` (the configuration).

## Credits

The pseudo-terminal code (`internal/pty`), the host-spawn command line and the
use of `HostCommand` come from
[1player/host-spawn](https://github.com/1player/host-spawn) by Stéphane
Travostino (MIT-0). Thank you.

MIT, see [LICENSE](LICENSE).
