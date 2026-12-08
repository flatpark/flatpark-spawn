/* Where an exec goes: the sandbox or the host. Pure decision code, no libc
 * hooks, so that the Go tests can drive it through cgo (internal/routetest).
 * The rules and their reasons are in README, "Routing" and "What runs where". */
#ifndef FPS_ROUTE_H
#define FPS_ROUTE_H

#include <stddef.h>

enum fps_route { FPS_LOCAL = 0, FPS_HOST = 1 };

/* How long "the host has no such command" is trusted, in seconds. A name
 * the sandbox has (an app's own /app/bin tool) keeps running locally for
 * longer; a name neither side has is asked again soon, so that a command
 * installed on the host right after a failed call shows up quickly. */
#define FPS_NEG_TTL_LOCAL 60
#define FPS_NEG_TTL_MISSING 3

/* Levels (spawnconf.Level; README, Levels), from the policy file. */
#define FPS_LEVEL_OFF 0
#define FPS_LEVEL_EXPLICIT 1
#define FPS_LEVEL_LISTED 2
#define FPS_LEVEL_FALLBACK 3
#define FPS_LEVEL_FULL 4

/* The command's own names (names.mk's NAME and COMPAT_NAME;
 * internal/routetest checks that they agree). A link of the first name,
 * or of a name starting with the second, in the shim directory is the
 * command itself (its command line, host-spawn's), never a shim to route:
 * deploy.Sync puts both in every app's shim directory. Nor are these names
 * routed as bare names: the host's copy is another program. */
#define FPS_CMD_NAME "flatpark-spawn"
#define FPS_CMD_COMPAT "host-spawn"

/* Results of fps_host_lookup_fn. */
#define FPS_LOOKUP_HOST 1
#define FPS_LOOKUP_NONE 0
#define FPS_LOOKUP_ERROR (-1)

/* Room for one path built by the functions below (fps_path_has,
 * fps_cache_state): ctx->buf. Not on the stack: the exec hooks may run on
 * a signal handler's alternate stack or a small thread stack (README,
 * The exec path). */
#define FPS_PATH_BUF 4096

/* Timing shared with the command (internal/sandbox, which a Go test
 * compares with these). */
/* The command gives up a request to the host after this long
 * (sandbox.AnswerTimeout): a lookup, a policy refresh, a socket. */
#define FPS_ANSWER_TIMEOUT_MS 5000
/* The library's own bound on that command, for when even its timer does
 * not end it (stopped, stuck before Go's runtime runs): then it is
 * killed. */
#define FPS_HELPER_WAIT_MS (FPS_ANSWER_TIMEOUT_MS + 2000)
/* A policy file older than this is refreshed before the next exec that
 * routes by it (sandbox.PolicyRefresh): a wider configuration reaches an
 * app whose old policy would never ask the host (README, Policy, caches and when a change applies). */
#define FPS_POLICY_REFRESH 30

struct fps_ctx;
typedef int (*fps_local_exists_fn)(const struct fps_ctx *, const char *name);
typedef int (*fps_host_lookup_fn)(const struct fps_ctx *, const char *name);

struct fps_ctx {
    const char *path;       /* the sandbox's PATH */
    const char *cache_host; /* <cache>/host, or NULL when there is no cache */
    const char *cache_none; /* <cache>/none, or NULL */
    const char *cwd;        /* current directory, or NULL */
    const char *shim_dir;   /* FLATPARK_SPAWN_SHIMS (absolute), or NULL */
    int tmp_shared;         /* 1 when the app was granted the host's /tmp */
    long long now;          /* seconds, same clock as file mtimes */
    int level;              /* FPS_LEVEL_*: what the policy file says */
    const char *policy;     /* the policy file's text ("forward x", "local y" lines), or NULL */
    fps_local_exists_fn local_exists;
    fps_host_lookup_fn host_lookup;
    void *user;
    /* FPS_PATH_BUF bytes of scratch for the paths built here; NULL: the
     * cache and the sandbox's PATH count as empty. */
    char *buf;
};

/* Decides an exec of `file` (as passed to execve/execvp/posix_spawn*).
 * path_search: the caller searches PATH itself (execvp, posix_spawnp).
 * On FPS_HOST, *target is what to run on the host: a bare name or an
 * absolute path. */
enum fps_route fps_route_exec(const struct fps_ctx *ctx, const char *file,
                              char *const argv[], int path_search,
                              const char **target);

/* The policy file (README, Policy, caches and when a change applies): one field per line,
 *   format <n>      (none: 1; FPS_POLICY_FORMAT is the one this version reads)
 *   gen <generation>
 *   level <off|explicit|listed|fallback|full>
 *   forward <name or absolute path>
 *   local <name>
 * written on the host by the agent (internal/policyfile) and by
 * deploy.Sync. A file of another format is read as no policy (level
 * explicit) and refreshed: this version's agent writes it again. */
#define FPS_POLICY_FORMAT "1"
/* The longest policy file read (proto.MaxPolicy); a longer one counts as
 * missing, i.e. level explicit. */
#define FPS_POLICY_MAX 16384
/* The level the text names; FPS_LEVEL_EXPLICIT without a (known) level,
 * and for a format this version does not know. */
int fps_policy_level(const char *policy);
/* Whether the text is of FPS_POLICY_FORMAT (no format line counts as 1;
 * the first format line decides). */
int fps_policy_format_known(const char *policy);
/* Whether a line "<key> <value>" is in the text. */
int fps_policy_has(const char *policy, const char *key, const char *value);

/* Building blocks, exported for the tests. */
int fps_is_private_path(const struct fps_ctx *ctx, const char *path);
int fps_is_sandbox_only_path(const struct fps_ctx *ctx, const char *path);
int fps_mentions_private_path(const struct fps_ctx *ctx, const char *arg);
int fps_list_has(const char *list, const char *name);
int fps_valid_name(const char *name);
int fps_is_path_candidate(const struct fps_ctx *ctx, const char *file, char *const argv[]);
/* Whether file is <shim_dir>/<valid name> (README, Shims). */
int fps_in_shim_dir(const struct fps_ctx *ctx, const char *file);

/* Cache state of a bare name. */
#define FPS_CACHE_UNKNOWN 0
#define FPS_CACHE_HOST 1
#define FPS_CACHE_NONE 2
int fps_cache_state(const struct fps_ctx *ctx, const char *name, int local);

/* Default local_exists: an executable regular file in ctx->path, the shim
 * directory left out (a shim is not the sandbox's own copy). Uses ctx->buf. */
int fps_path_has(const struct fps_ctx *ctx, const char *name);

const char *fps_base_name(const char *path);

/* Appends n bytes of s to out (capacity cap, NUL-terminated, *pos bytes
 * used); -1 when it does not fit. snprintf without stdio, for the exec
 * path (async-signal-safe). */
int fps_append(char *out, size_t cap, size_t *pos, const char *s, size_t n);

/* The cache directory name of a working directory: FNV-64a of the path as
 * 16 hex digits (internal/agent.Key computes the same). out: 17 bytes. */
void fps_cwd_key(const char *cwd, char out[17]);

#endif
