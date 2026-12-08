# The one place where flatpark-spawn's names are defined.
#
# `make gen` writes them into internal/names/names.go (Go, committed so that
# `go vet`/`go test` work without make), spawnconf/names.go and
# .build/gen/names.h (C). Code never spells these out. Documentation is
# written by hand and names them literally.

NAME        := flatpark-spawn
MODULE      := github.com/flatpark/flatpark-spawn
ENV_PREFIX  := FLATPARK_SPAWN
LIB         := lib$(NAME).so
# The basename that switches on 1player/host-spawn's command line.
COMPAT_NAME := host-spawn

# The managed layout, below ROOT (the Flatpak user directory's $(NAME)/,
# README, The switch and the payload): ROOT/<version>/ a payload, ROOT/$(APPS_DIR)/<app>/
# one app's cache, policy and shims, ROOT/config.yaml, ROOT/status/.
APPS_DIR    := apps

# Sandbox-side lookup cache, below the app's cache directory
# (FLATPARK_SPAWN_CACHE = ROOT/$(APPS_DIR)/<app>), one directory per working
# directory: $(CACHE_CWD)/<fnv64 of the cwd>/.
CACHE_CWD   := d
CACHE_HOST  := host
CACHE_NONE  := none
# The app's policy (level, forward, local): written by the managing side
# (deploy.Sync) and after every answer of the host agent; the preload
# library reads it.
CACHE_POLICY := policy
# Shims, per payload version, next to the cache: $(SHIM_DIR)-<version>/<name>
# (FLATPARK_SPAWN_SHIMS).
SHIM_DIR    := shims
# Automatic shims (README, Shims): one per executable of the host's
# login PATH, made by the host agent, next to the cache:
# $(AUTO_DIR)-<version>/<name>, a symlink to the directory it last made.
AUTO_DIR    := auto
# Host-side login PATH cache (one file per working directory), below the
# host's $XDG_RUNTIME_DIR/$(NAME)/.
HOST_PATH_CACHE := login-path.d

# Internal protocol between the preload library, the command and its host
# agent. Not a user interface.
MODE_EXEC   := --x-exec
MODE_LOOKUP := --x-lookup
# The preload library's refresh of an app's policy file (nothing looked up).
MODE_POLICY := --x-policy
MODE_SHELL  := --x-shell
MODE_SOCKET := --x-socket
MODE_AGENT  := --x-agent
