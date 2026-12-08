/* libflatpark-spawn.so: loaded with LD_PRELOAD, which the user-level
 * override that switches flatpark-spawn on for an app sets (deploy.Entries,
 * written by Parkland, rpak or `flatpark-spawn enable`) together with
 * FLATPARK_SPAWN_ENABLE=1; without that variable it does nothing.
 *
 * - It finds its payload by its own path (dladdr, in the constructor):
 *   <payload>/lib/libflatpark-spawn.so, the command <payload>/bin/
 *   flatpark-spawn. The constructor also puts the app's shim directories
 *   into PATH and <payload>/share into XDG_DATA_DIRS (set_up_environment).
 * - exec family and posix_spawn family: route.c decides, by the app's
 *   level and lists from the policy file (load_policy); a host exec
 *   becomes an exec of the flatpark-spawn command, which runs it through
 *   HostCommand. Below level listed only shims are routed.
 * - bash's command_not_found_handle, exported as an environment function,
 *   covers commands bash looks up itself (`sh -c name`).
 * - socket/socketpair: a family the sandbox's seccomp filter refuses
 *   (AF_VSOCK, ...) is created on the host and the fd passed back, from
 *   level listed up.
 *
 * Not hooked on purpose: fexecve/execveat (an fd of a sandbox file has no
 * host meaning), access/stat/open (no host OS fallback in this version). */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <poll.h>
#include <pthread.h>
#include <signal.h>
#include <spawn.h>
#include <stdarg.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

#include "names.h"
#include "route.h"

#define EXPORT __attribute__((visibility("default")))
/* Kept out of its callers: its frame is then on the stack only while it
 * runs, not for the whole of the caller's (TestStackBound). */
#define NOINLINE __attribute__((noinline))

extern char **environ;

typedef int (*execve_fn)(const char *, char *const[], char *const[]);
typedef int (*execvp_fn)(const char *, char *const[]);
typedef int (*execvpe_fn)(const char *, char *const[], char *const[]);
typedef int (*spawn_fn)(pid_t *, const char *, const posix_spawn_file_actions_t *,
                        const posix_spawnattr_t *, char *const[], char *const[]);
typedef int (*socket_fn)(int, int, int);
typedef int (*socketpair_fn)(int, int, int, int[2]);

static execve_fn real_execve;
static execvp_fn real_execvp;
static execvpe_fn real_execvpe;
static spawn_fn real_posix_spawn;
static spawn_fn real_posix_spawnp;
static socket_fn real_socket;
static socketpair_fn real_socketpair;

/* dlsym returns void *; the cast to a function pointer is the POSIX idiom. */
#define RESOLVE(var, name) \
    do { if (!var) *(void **)(&var) = dlsym(RTLD_NEXT, name); } while (0)

static void resolve(void) {
    RESOLVE(real_execve, "execve");
    RESOLVE(real_execvp, "execvp");
    RESOLVE(real_execvpe, "execvpe");
    RESOLVE(real_posix_spawn, "posix_spawn");
    RESOLVE(real_posix_spawnp, "posix_spawnp");
    RESOLVE(real_socket, "socket");
    RESOLVE(real_socketpair, "socketpair");
}

/* A variable as the new program will see it: from the envp passed to the
 * exec (bash passes `VAR=x cmd` only there), else from our environment.
 * Scans the array itself rather than calling getenv, which POSIX does not
 * count as async-signal-safe (the exec hooks run in fork/vfork children). */
static const char *env_get(char *const envp[], const char *name) {
    char *const *e = envp ? envp : environ;
    size_t n = strlen(name);
    for (size_t i = 0; e && e[i]; i++)
        if (strncmp(e[i], name, n) == 0 && e[i][n] == '=') return e[i] + n + 1;
    return NULL;
}

static int active_in(char *const envp[]) {
    const char *v = env_get(envp, FPS_ENV("ENABLE"));
    return v && v[0] == '1' && v[1] == '\0';
}

static int active(void) { return active_in(NULL); }

static int debug(void) {
    const char *v = env_get(NULL, FPS_ENV("DEBUG"));
    return v && *v && strcmp(v, "0") != 0;
}

/* stderr without stdio: fprintf takes the FILE lock, which another thread
 * may have held when this process forked. In pieces of a small buffer
 * (the stack is small here, see "Memory" below). */
static NOINLINE void say(const char *const parts[], size_t n) {
    char buf[256];
    size_t pos = 0;
    for (size_t i = 0; i <= n; i++) {
        const char *s = i < n ? parts[i] : "\n";
        for (size_t len = strlen(s); len > 0;) {
            if (pos == sizeof(buf)) {
                if (write(2, buf, pos) < 0) return;
                pos = 0;
            }
            size_t k = len < sizeof(buf) - pos ? len : sizeof(buf) - pos;
            memcpy(buf + pos, s, k);
            pos += k;
            s += k;
            len -= k;
        }
    }
    ssize_t w;
    for (size_t off = 0; off < pos; off += (size_t)w)
        if ((w = write(2, buf + off, pos - off)) <= 0) break;
}

/* Memory, fork and vfork, and the stack.
 *
 * The exec hooks run in the child of a fork in a multithreaded process
 * (Chromium, node-pty, libuv) and in vfork children (Python's subprocess),
 * which share the parent's memory and whose parent may hold locks or library
 * state of other threads (zypak's preload keeps sd-bus/sd-event state). So
 * the exec path is async-signal-safe: no malloc, no stdio, no getenv, no
 * locks.
 *
 * And it runs where the stack is small: execve is async-signal-safe, and a
 * crash handler (Crashpad, Breakpad) calls it on a sigaltstack of
 * SIGSTKSZ-16 KiB; a thread may have 32 KiB. So no hook keeps more than a
 * few hundred bytes on the stack: the whole call chain stays under the
 * bound internal/preloadtest's TestStackBound checks (README, The exec path).
 * What is larger lives in anonymous memory (mmap: a system call, no
 * allocator state):
 *   - one scratch block per decision (struct scratch): the policy text,
 *     the working directory, the cache's paths, route.c's path buffer;
 *   - argument and environment arrays beyond SMALL_WORDS entries. */
#define SMALL_WORDS 16

static void *map_scratch(size_t bytes) {
    void *p = mmap(NULL, bytes, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    return p == MAP_FAILED ? NULL : p;
}

static void unmap(void *p, size_t bytes) {
    int saved = errno;
    munmap(p, bytes);
    errno = saved;
}

/* The key of a policy file: it is read again only when this changes. */
struct policy_key {
    dev_t dev;
    ino_t ino;
    off_t size;
    long long sec, nsec;
};

/* /.flatpak-info is read once per process (tmp_shared), up to this much. */
#define INFO_MAX 16384

struct scratch {
    /* The policy file last read into this block, while key_valid: the
     * process's arena keeps it across calls, so that an unchanged file is
     * not read again. */
    struct policy_key key;
    int key_valid;
    int level;
    char policy[FPS_POLICY_MAX];
    /* The policy file's path when the cache directory's is too long for
     * the stack (POLICY_PATH_STACK). */
    char policy_path[4096];
    union {
        char info[INFO_MAX]; /* tmp_shared, before the rest is filled in */
        struct {
            char cwd[4096];
            char host[2048]; /* <cache>/d/<key>/host */
            char none[2048];
            char path[FPS_PATH_BUF]; /* route.c's ctx->buf */
        } d;
    } u;
};

/* Scratch blocks. Each process maps one block (the arena) the first time it
 * needs one and keeps it; a decision claims it with a compare-and-swap of
 * the owner's thread id, and gives it back before the exec or spawn it
 * decided. A decision that finds it claimed (another thread, a signal
 * handler that interrupted the owner, a vfork child sharing the memory)
 * maps a block of its own and unmaps it afterwards (some 10 us). An owner
 * that died holding it (a vfork child killed half-way) is replaced: its id
 * no longer exists. After fork only the forking thread is left, which holds
 * no claim (after_fork_child). */
static struct scratch *arena;
static pid_t arena_owner;

struct claim {
    struct scratch *s;
    int own; /* s is a block of this call's, not the arena */
};

static pid_t thread_id(void) { return (pid_t)syscall(SYS_gettid); }

static int claim_arena(struct scratch *a) {
    pid_t me = thread_id(), free_ = 0;
    if (__atomic_compare_exchange_n(&arena_owner, &free_, me, 0, __ATOMIC_ACQUIRE, __ATOMIC_RELAXED))
        return 1;
    /* free_ now holds the owner: gone, or ourselves in a signal handler? */
    if (free_ != me && kill(free_, 0) != 0 && errno == ESRCH &&
        __atomic_compare_exchange_n(&arena_owner, &free_, me, 0, __ATOMIC_ACQUIRE, __ATOMIC_RELAXED)) {
        a->key_valid = 0; /* it may have been half-way through filling it */
        return 1;
    }
    return 0;
}

/* Makes c->s a scratch block; -1 when no memory could be had. */
static int claim(struct claim *c) {
    if (c->s) return 0;
    int saved = errno;
    struct scratch *a = __atomic_load_n(&arena, __ATOMIC_ACQUIRE);
    if (!a && (a = map_scratch(sizeof(*a)))) {
        struct scratch *none = NULL;
        if (!__atomic_compare_exchange_n(&arena, &none, a, 0, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE)) {
            unmap(a, sizeof(*a));
            a = none;
        }
    }
    if (a && claim_arena(a)) {
        c->s = a;
        c->own = 0;
    } else if ((c->s = map_scratch(sizeof(*c->s)))) {
        c->own = 1;
    }
    errno = saved;
    return c->s ? 0 : -1;
}

static void release(struct claim *c) {
    if (!c->s) return;
    if (c->own) unmap(c->s, sizeof(*c->s));
    else __atomic_store_n(&arena_owner, 0, __ATOMIC_RELEASE);
    c->s = NULL;
}

/* This process's pid, as of the constructor or the last fork (by
 * pthread_atfork): a vfork child, which shares our memory but runs no fork
 * handlers, has another (in_vfork_child). */
static pid_t self_pid;

static void after_fork_child(void) {
    __atomic_store_n(&arena_owner, 0, __ATOMIC_RELAXED);
    self_pid = getpid();
}

/* Whether this call runs in a vfork child (or another child of ours that
 * shares our memory: clone with CLONE_VM, not a thread). Also true in a
 * child of a raw clone or _Fork, which run no fork handlers either; what
 * is skipped there is only an optimisation (the policy refresh). */
static int in_vfork_child(void) { return getpid() != self_pid; }

static size_t count(char *const v[]) {
    size_t n = 0;
    while (v && v[n]) n++;
    return n;
}

/* The environment of the flatpark-spawn command (a forward or a lookup):
 * it is a Go program, and Go's runtime starts measurably faster with one P
 * (GOMAXPROCS=1, about 0.2 ms of the ~4.5 ms a forward costs). Added only
 * when the caller has no GOMAXPROCS of its own, together with a marker by
 * which the command removes it again before anything reaches the host or a
 * local fallback. A local exec gets its envp exactly as the caller passed
 * it (README, Decided against). */
struct env_plan {
    size_t n; /* entries in src */
    int gomax;
};

static void plan_env(char *const src[], struct env_plan *p) {
    p->gomax = 1;
    size_t n = 0;
    for (; src[n]; n++)
        if (strncmp(src[n], "GOMAXPROCS=", 11) == 0) p->gomax = 0;
    p->n = n;
}

/* Writes the new environment into out (room for n + 3 entries); returns
 * src itself when nothing changes. */
static char *const *build_env(char *const src[], const struct env_plan *p, char **out) {
    if (!p->gomax) return src;
    memcpy(out, src, p->n * sizeof(*out));
    out[p->n] = (char *)"GOMAXPROCS=1";
    out[p->n + 1] = (char *)FPS_ENV("GOMAXPROCS") "=1";
    out[p->n + 2] = NULL;
    return out;
}

/* ---- the payload and the constructor ----
 *
 * The command is <payload>/bin/flatpark-spawn, where <payload> is the
 * directory above the one this library was loaded from: found once, in the
 * constructor (dladdr), and read-only from then on, also in vfork
 * children. Empty when it could not be found (a path longer than the
 * buffer, a relative LD_PRELOAD entry realpath cannot resolve): then
 * nothing is routed. Not PATH_MAX: a .bss of that size would be a page of
 * its own in every process (TestNoBssOnlyPages). */
#define HELPER_MAX 1024
static char helper[HELPER_MAX];

/* <payload>'s length in helper (helper is <payload>/bin/flatpark-spawn). */
static size_t payload_len;

static void find_helper(void) {
    Dl_info info;
    if (!dladdr((void *)&helper, &info) || !info.dli_fname) return;
    const char *lib = info.dli_fname;
    char resolved[PATH_MAX];
    if (lib[0] != '/') {
        if (!realpath(lib, resolved)) return;
        lib = resolved;
    }
    /* <payload>/lib/<library>: two components up. */
    const char *slash = strrchr(lib, '/');
    if (!slash || slash == lib) return;
    const char *up = slash - 1;
    while (up > lib && *up != '/') up--;
    if (*up != '/') return;
    size_t n = (size_t)(up - lib);
    static const char tail[] = "/bin/" FPS_NAME;
    if (n + sizeof(tail) > sizeof(helper)) return;
    memcpy(helper, lib, n);
    memcpy(helper + n, tail, sizeof(tail));
    payload_len = n;
}

/* Whether dir is an entry of the colon-separated list. */
static int list_has(const char *list, const char *dir) {
    size_t n = strlen(dir);
    for (const char *p = list; p && *p;) {
        const char *end = strchr(p, ':');
        size_t len = end ? (size_t)(end - p) : strlen(p);
        if (len == n && strncmp(p, dir, n) == 0) return 1;
        if (!end) break;
        p = end + 1;
    }
    return 0;
}

static int is_dir(const char *path) {
    struct stat st;
    return stat(path, &st) == 0 && S_ISDIR(st.st_mode);
}

/* The constructor's strings are built on its stack (it runs on the main
 * thread's, in a freshly executed process) with route.c's fps_append: the
 * library imports no allocator and no stdio (TestNoHeapOrStdioImports).
 * A value that does not fit is not set. */
#define ENV_BUF 16384

/* libc's setenv, not the program's: bash has a setenv of its own (it
 * works on its shell variables, which do not exist yet when a
 * constructor runs) and, the executable coming first, a plain call would
 * reach that one. */
typedef int (*setenv_fn)(const char *, const char *, int);
static setenv_fn libc_setenv;

/* Sets name to the concatenation of parts (NULL ends them). */
static void set_joined(const char *name, const char *const parts[]) {
    char buf[ENV_BUF];
    size_t pos = 0;
    for (size_t i = 0; parts[i]; i++)
        if (fps_append(buf, sizeof(buf), &pos, parts[i], strlen(parts[i])) < 0) return;
    libc_setenv(name, buf, 1);
}

/* path as a word for the shell: as is when it has nothing special, else in
 * single quotes; -1 when it has a single quote itself. The same rule as
 * deploy's shellWord (the override's BASH_FUNC value). */
static int shell_word(const char *path, char *out, size_t cap) {
    int plain = 1;
    for (const char *p = path; *p; p++) {
        char c = *p;
        if (c == '\'') return -1;
        if (!((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
              strchr("/._+-@%:,=", c)))
            plain = 0;
    }
    size_t pos = 0;
    if (!plain && fps_append(out, cap, &pos, "'", 1) < 0) return -1;
    if (fps_append(out, cap, &pos, path, strlen(path)) < 0) return -1;
    if (!plain && fps_append(out, cap, &pos, "'", 1) < 0) return -1;
    return 0;
}

/* The app's level as its policy file says (explicit without one). */
static int constructor_level(const char *cache) {
    char path[PATH_MAX];
    size_t pos = 0;
    if (fps_append(path, sizeof(path), &pos, cache, strlen(cache)) < 0 ||
        fps_append(path, sizeof(path), &pos, "/" FPS_CACHE_POLICY, strlen("/" FPS_CACHE_POLICY)) < 0)
        return FPS_LEVEL_EXPLICIT;
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return FPS_LEVEL_EXPLICIT;
    /* The level line comes right after the gen line. */
    char buf[512];
    ssize_t len = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (len <= 0) return FPS_LEVEL_EXPLICIT;
    buf[len] = '\0';
    return fps_policy_level(buf);
}

/* The automatic shims' directory: <cache>/auto-<version>, the version
 * being <payload>'s last component. 0 when it fits. */
static int auto_dir(const char *cache, char *out, size_t cap) {
    const char *version = helper;
    for (size_t i = 0; i < payload_len; i++)
        if (helper[i] == '/') version = helper + i + 1;
    size_t vlen = (size_t)(helper + payload_len - version), pos = 0;
    if (vlen == 0 || fps_append(out, cap, &pos, cache, strlen(cache)) < 0 ||
        fps_append(out, cap, &pos, "/" FPS_AUTO_DIR "-", strlen("/" FPS_AUTO_DIR "-")) < 0 || fps_append(out, cap, &pos, version, vlen) < 0)
        return -1;
    return 0;
}

/* Set up, in every process the library is loaded in (README, Shims and
 * Shells). Each step is a string comparison where the parent already did
 * it (the environment is inherited); a stat or a read only where it has
 * not.
 *   - FLATPARK_SPAWN_SHIMS (the app's shims for this payload) first in
 *     PATH, when it exists (not below a shim's local fallback).
 *   - The automatic shims, <cache>/auto-<version> (the agent makes them
 *     from the host's login PATH): last in PATH at levels full and
 *     fallback, not at all below. Only what the sandbox lacks reaches
 *     them; a name it has is the preload library's to route (first in
 *     PATH they took over the app's own scripts: `env`, `realpath`, `ln`
 *     in VS Code's launcher).
 *   - <payload>/share last in XDG_DATA_DIRS: fish loads its
 *     command-not-found hook from there.
 *   - bash's command_not_found_handle, exported as a function: it reaches
 *     every bash in the process tree, `sh -c` included (bash in POSIX
 *     mode; /bin/sh is bash in the freedesktop runtimes). The override
 *     gives it too (for a bash flatpak starts directly, which reads its
 *     environment before any constructor), and an app's own handler is
 *     left alone. */
static void set_up_environment(void) {
    const char *path = env_get(NULL, "PATH");
    const char *shims = env_get(NULL, FPS_ENV("SHIMS"));
    /* Below a shim's local fallback (cmd/flatpark-spawn runShim, which
     * takes both shim directories out of PATH and sets this): the
     * sandbox's own program and what it runs stay without shims, as they
     * did in 0.3, else the next shim would find itself run again from its
     * own fallback. */
    const char *depth = env_get(NULL, FPS_ENV("SHIM_DEPTH"));
    int no_shims = depth && *depth;
    if (!no_shims && shims && shims[0] == '/' && !list_has(path, shims) && is_dir(shims)) {
        const char *parts[] = {shims, path && *path ? ":" : NULL, path, NULL};
        set_joined("PATH", parts);
        path = env_get(NULL, "PATH");
    }

    const char *cache = env_get(NULL, FPS_ENV("CACHE"));
    char autodir[PATH_MAX];
    if (!no_shims && cache && cache[0] == '/' && auto_dir(cache, autodir, sizeof(autodir)) == 0 &&
        !list_has(path, autodir)) {
        int level = constructor_level(cache);
        if ((level == FPS_LEVEL_FULL || level == FPS_LEVEL_FALLBACK) && is_dir(autodir)) {
            if (!path || !*path) {
                libc_setenv("PATH", autodir, 1);
            } else {
                const char *parts[] = {path, ":", autodir, NULL};
                set_joined("PATH", parts);
            }
        }
    }

    char share[HELPER_MAX + 8];
    memcpy(share, helper, payload_len);
    memcpy(share + payload_len, "/share", sizeof("/share"));
    const char *data = env_get(NULL, "XDG_DATA_DIRS");
    if (!data || !*data) {
        const char *parts[] = {"/usr/local/share:/usr/share:", share, NULL};
        set_joined("XDG_DATA_DIRS", parts);
    } else if (!list_has(data, share)) {
        const char *parts[] = {data, ":", share, NULL};
        set_joined("XDG_DATA_DIRS", parts);
    }

    if (!env_get(NULL, "BASH_FUNC_command_not_found_handle%%")) {
        char word[HELPER_MAX + 2];
        if (shell_word(helper, word, sizeof(word)) == 0) {
            const char *parts[] = {"() { ", word, " " FPS_MODE_SHELL " \"${0##*/}\" \"$@\"; }", NULL};
            set_joined("BASH_FUNC_command_not_found_handle%%", parts);
        }
    }
}

/* setenv changes an existing variable in place, but makes environ a new
 * array to add one (and a libc may copy it at any change); the original
 * array, on the stack, is what main gets as its third argument, and bash
 * builds its variables from that, not from environ: a bash
 * launcher or terminal, and everything it starts (a static Go program
 * among them), would never see the constructor's PATH. So the entries of
 * the original array whose variable setenv changed are pointed at the new
 * strings. A variable it does not have cannot be added there (PATH and
 * XDG_DATA_DIRS always are, under flatpak; the bash handler comes with
 * the override). */
static void update_original(char **envp) {
    if (!envp || envp == environ) return;
    for (size_t i = 0; envp[i]; i++) {
        const char *eq = strchr(envp[i], '=');
        if (!eq) continue;
        size_t n = (size_t)(eq - envp[i]);
        for (char **e = environ; e && *e; e++)
            if (strncmp(*e, envp[i], n + 1) == 0) {
                envp[i] = *e;
                break;
            }
    }
}

/* glibc calls a library's constructors with (argc, argv, envp), envp
 * being the original environment array (update_original). */
__attribute__((constructor)) static void init(int argc, char **argv, char **envp) {
    (void)argc;
    (void)argv;
    resolve();
    self_pid = getpid();
    pthread_atfork(NULL, NULL, after_fork_child);
    find_helper();
    if (!active() || !helper[0]) return;
    *(void **)(&libc_setenv) = dlsym(RTLD_NEXT, "setenv");
    if (!libc_setenv) libc_setenv = setenv;
    set_up_environment();
    update_original(envp);
}

/* 1 when the app was granted the host's /tmp (`--filesystem=/tmp`).
 * `--filesystem=host` does not share /tmp. No stdio and no malloc: this
 * runs in vfork children (see the note at forward_exec). Read into the
 * scratch block once per process. */
static int tmp_shared(struct scratch *s) {
    static int cached = -1;
    int v = __atomic_load_n(&cached, __ATOMIC_RELAXED);
    if (v >= 0) return v;
    v = 0;
    char *buf = s->u.info;
    int fd = open("/.flatpak-info", O_RDONLY | O_CLOEXEC);
    if (fd < 0) goto done;
    ssize_t n, len = 0;
    while (len < INFO_MAX - 1 && (n = read(fd, buf + len, INFO_MAX - 1 - (size_t)len)) > 0)
        len += n;
    close(fd);
    buf[len] = '\0';
    char *ctx = strstr(buf, "\n[Context]\n");
    if (!ctx) goto done;
    char *end = strstr(ctx + 1, "\n[");
    char *line = strstr(ctx, "\nfilesystems=");
    if (!line || (end && line > end)) goto done;
    line += strlen("\nfilesystems=");
    char *eol = strchr(line, '\n');
    for (char *e = line; e && *e && (!eol || e < eol);) {
        size_t elen = strcspn(e, ";\n");
        if ((elen == 4 && strncmp(e, "/tmp", 4) == 0) ||
            (elen > 4 && strncmp(e, "/tmp:", 5) == 0))
            v = 1;
        e += elen;
        if (*e == ';') e++;
        else break;
    }
done:
    __atomic_store_n(&cached, v, __ATOMIC_RELAXED);
    return v;
}

/* Starting the flatpark-spawn command, with the arguments and environment
 * built without the allocator: argv itself, or for a forward
 * (fwd_target != NULL) [flatpark-spawn, --x-exec, target, argv0,
 * argv[1..]]. LAUNCH_EXEC replaces this process (returns only when that
 * failed: the caller then goes on with the original exec); LAUNCH_SPAWN
 * posix_spawns it (sa). When the memory for the arrays cannot be had it
 * fails with ENOMEM. Direct calls, not callbacks: TestStackBound follows
 * them. */
enum launch_how { LAUNCH_EXEC, LAUNCH_SPAWN };

struct spawn_args {
    spawn_fn real;
    const char *file;
    pid_t *pid;
    const posix_spawn_file_actions_t *fa;
    const posix_spawnattr_t *attr;
};

static size_t fill_argv(char **out, const char *target, char *const argv[]) {
    size_t argc = count(argv);
    out[0] = (char *)FPS_NAME;
    out[1] = (char *)FPS_MODE_EXEC;
    out[2] = (char *)target;
    out[3] = argc > 0 ? argv[0] : (char *)target;
    for (size_t i = 1; i < argc; i++) out[i + 3] = argv[i];
    size_t end = argc > 0 ? argc + 3 : 4;
    out[end] = NULL;
    return end + 1;
}

static int launch_with(enum launch_how how, char *const argv[], char *const envp[],
                       const struct spawn_args *sa) {
    if (how == LAUNCH_EXEC) return real_execve(helper, argv, envp);
    return sa->real(sa->pid, sa->file, sa->fa, sa->attr, argv, envp);
}

static int launch(const char *fwd_target, char *const argv[], char *const envp[],
                  enum launch_how how, const struct spawn_args *sa) {
    char *const *src = envp ? envp : environ;
    struct env_plan plan;
    plan_env(src, &plan);
    size_t words = fwd_target ? count(argv) + 5 : 0;
    if (plan.gomax) words += plan.n + 3;
    if (words == 0) return launch_with(how, argv, src, sa);
    char *small[SMALL_WORDS];
    char **mem = small;
    size_t bytes = words * sizeof(char *);
    if (words > SMALL_WORDS && !(mem = map_scratch(bytes))) {
        errno = ENOMEM;
        return -1;
    }
    size_t used = 0;
    char *const *a = argv;
    if (fwd_target) {
        used = fill_argv(mem, fwd_target, argv);
        a = mem;
    }
    int rc = launch_with(how, a, build_env(src, &plan, mem + used), sa);
    if (mem != small) unmap(mem, bytes);
    return rc;
}

/* ---- waiting for the command ----
 *
 * A lookup (and a socket) waits for the command it started, which waits for
 * the host: the session bus, the session helper, the agent. None of that
 * may keep the app's exec waiting for long. The command gives up itself
 * after FPS_ANSWER_TIMEOUT_MS (closing its bus connection ends the host
 * side: HostCommand's watch-bus flag); here the wait for the command is
 * bounded too, by FPS_HELPER_WAIT_MS, after which it is killed. A timeout
 * is FPS_LOOKUP_ERROR: the exec goes on locally. */
#ifndef SYS_pidfd_open
#define SYS_pidfd_open 434
#endif
#ifndef P_PIDFD
#define P_PIDFD 3
#endif
/* How long a killed command gets to be gone before it is left to whoever
 * reaps this process's children (it may hang in the kernel, on a stuck
 * file system, where even SIGKILL waits). */
#define KILLED_WAIT_MS 1000

static long long monotonic_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (long long)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}

/* 1 when fd is readable before deadline, 0 at the deadline, -1 on error. */
static int poll_until(int fd, long long deadline) {
    for (;;) {
        long long left = deadline - monotonic_ms();
        struct pollfd p = {.fd = fd, .events = POLLIN, .revents = 0};
        int n = poll(&p, 1, left > 0 ? (int)left : 0);
        if (n > 0) return 1;
        if (n < 0 && errno != EINTR) return -1;
        if (n == 0 && left <= 0) return 0;
    }
}

/* Waits for our child pid, at most FPS_HELPER_WAIT_MS (then kills it):
 * 0 and its status, or -1. The deadline needs a pidfd (Linux 5.4: pidfd
 * and waitid P_PIDFD); without one it waits as long as the command takes,
 * which its own timer bounds. waitid(P_PIDFD) first makes sure the pidfd is
 * our child: a pid someone else reaped (a SIGCHLD handler of the app) and
 * the kernel gave to another process is never waited for, nor killed. */
static NOINLINE int wait_helper(pid_t pid, int *status) {
    int fd = (int)syscall(SYS_pidfd_open, pid, 0);
    if (fd >= 0) {
        siginfo_t si;
        memset(&si, 0, sizeof(si));
        int ours = waitid(P_PIDFD, (id_t)fd, &si, WEXITED | WNOHANG | WNOWAIT) == 0;
        int r = ours ? poll_until(fd, monotonic_ms() + FPS_HELPER_WAIT_MS) : -1;
        if (r == 0) {
            kill(pid, SIGKILL);
            r = poll_until(fd, monotonic_ms() + KILLED_WAIT_MS);
            close(fd);
            if (r == 1) waitpid(pid, status, 0);
            return -1;
        }
        close(fd);
        if (!ours) return -1;
    }
    while (waitpid(pid, status, 0) < 0)
        if (errno != EINTR) return -1;
    return 0;
}

/* Whether this call runs in a signal handler, as far as that can be told
 * (README, The exec path): on the alternate signal stack,
 * or with a synchronous fault signal (or SIGABRT) blocked, which a program
 * does not do outside the handler of that signal (where the kernel blocks
 * it). A handler on the normal stack for another signal is not seen. */
static NOINLINE int in_signal_handler(void) {
    stack_t ss;
    if (sigaltstack(NULL, &ss) == 0 && (ss.ss_flags & SS_ONSTACK)) return 1;
    sigset_t cur;
    if (sigprocmask(SIG_BLOCK, NULL, &cur) != 0) return 0;
    static const int faults[] = {SIGSEGV, SIGBUS, SIGILL, SIGFPE, SIGTRAP, SIGSYS, SIGABRT};
    for (size_t i = 0; i < sizeof(faults) / sizeof(*faults); i++)
        if (sigismember(&cur, faults[i]) == 1) return 1;
    return 0;
}

/* Runs the command with argv (an internal mode) and waits for it: its
 * exit status, or -1. No file actions: posix_spawn_file_actions_addopen
 * copies the path with malloc; the command points the host side's stdin
 * and stdout at /dev/null itself in these modes. */
static int run_helper(char *const argv[]) {
    pid_t pid;
    struct spawn_args a = {real_posix_spawn, helper, &pid, NULL, NULL};
    if (launch(NULL, argv, environ, LAUNCH_SPAWN, &a) != 0) return -1;
    int status;
    if (wait_helper(pid, &status) != 0 || !WIFEXITED(status)) return -1;
    return WEXITSTATUS(status);
}

/* Not from a signal handler: posix_spawn is not async-signal-safe (glibc's
 * takes the abort lock), and a handler must not wait seconds for the host.
 * The name then runs as if the host did not answer: locally. A vfork
 * child does ask (Python's subprocess execs every PATH candidate there):
 * posix_spawn's own child has a stack of its own, and the wait is bounded. */
static int lookup_on_host(const struct fps_ctx *ctx, const char *name) {
    (void)ctx;
    if (in_signal_handler()) return FPS_LOOKUP_ERROR;
    char *argv[] = {(char *)FPS_NAME, (char *)FPS_MODE_LOOKUP, (char *)name, NULL};
    switch (run_helper(argv)) {
    case 0: return FPS_LOOKUP_HOST;
    case 1: return FPS_LOOKUP_NONE;
    default: return FPS_LOOKUP_ERROR;
    }
}

/* getcwd as the system call: glibc's getcwd falls back to an opendir walk
 * (malloc) for long or unreachable paths. */
static const char *physical_cwd(char *buf, size_t size) {
    long n = syscall(SYS_getcwd, buf, size);
    return n > 0 && buf[0] == '/' ? buf : NULL;
}

static int cache_dir(char *out, size_t cap, const char *cache, const char *key, const char *leaf) {
    size_t pos = 0;
    const char *parts[] = {cache, "/" FPS_CACHE_CWD_DIR "/", key, "/", leaf};
    for (size_t i = 0; i < sizeof(parts) / sizeof(*parts); i++)
        if (fps_append(out, cap, &pos, parts[i], strlen(parts[i])) < 0) return -1;
    return 0;
}

static void make_ctx(struct fps_ctx *ctx, struct scratch *s, char *const envp[]) {
    memset(ctx, 0, sizeof(*ctx));
    /* First: it may use the part of the block the rest goes into. */
    ctx->tmp_shared = tmp_shared(s);
    ctx->path = env_get(envp, "PATH");
    ctx->shim_dir = env_get(envp, FPS_ENV("SHIMS"));
    ctx->cwd = physical_cwd(s->u.d.cwd, sizeof(s->u.d.cwd));
    /* The cache is per working directory: what the host has depends on it
     * (mise, direnv). */
    const char *cache = env_get(envp, FPS_ENV("CACHE"));
    if (cache && cache[0] == '/' && ctx->cwd) {
        char key[17];
        fps_cwd_key(ctx->cwd, key);
        if (cache_dir(s->u.d.host, sizeof(s->u.d.host), cache, key, FPS_CACHE_HOST_DIR) == 0 &&
            cache_dir(s->u.d.none, sizeof(s->u.d.none), cache, key, FPS_CACHE_NONE_DIR) == 0) {
            ctx->cache_host = s->u.d.host;
            ctx->cache_none = s->u.d.none;
        }
    }
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    ctx->now = (long long)ts.tv_sec;
    ctx->local_exists = fps_path_has;
    ctx->host_lookup = lookup_on_host;
    ctx->buf = s->u.d.path;
}

/* ---- the policy file ----
 *
 * <cache>/policy (route.h) says the app's level and lists; the command
 * rewrites it (a new file, renamed over the old) after every answer of the
 * host agent. It is read again only when it changed: stat, and compare
 * device, inode, size and mtime with what was read last.
 *
 * Two copies of what was read last, both without locks:
 *   - policy_cache, its key and level only, which every thread of the
 *     process (and a vfork child, which shares the memory) may read and
 *     write at once: a sequence counter, odd while one writer fills it in
 *     (a writer claims it with a compare-and-swap; when that fails it just
 *     does not publish). A reader keeps what it copied out only if the
 *     counter was even and unchanged around it. A writer that dies half-way
 *     (a vfork child killed) leaves the counter odd: every later call reads
 *     the level from the file, which costs a few microseconds and is
 *     otherwise the same. Below level listed (no shim) that is all a
 *     decision needs, without a scratch block.
 *   - the text, in the arena (struct scratch), which only its owner uses.
 * Only async-signal-safe calls: stat, open, read, fstat, close, and the
 * atomic builtins.
 *
 * Neither is FPS_POLICY_MAX bytes of .bss: that gives the library a page of
 * its own that the dynamic loader maps in every process it is loaded in
 * (and unmaps at exit), which measured 10-20 us more per exec inside the
 * sandbox (seccomp-filtered system calls); see TestNoBssOnlyPages. */
static struct {
    unsigned seq;
    int valid;
    struct policy_key key;
    int level;
} policy_cache;

static void policy_key_of(const struct stat *st, struct policy_key *k) {
    memset(k, 0, sizeof(*k));
    k->dev = st->st_dev;
    k->ino = st->st_ino;
    k->size = st->st_size;
    k->sec = (long long)st->st_mtim.tv_sec;
    k->nsec = (long long)st->st_mtim.tv_nsec;
}

static int policy_key_eq(const struct policy_key *a, const struct policy_key *b) {
    return a->dev == b->dev && a->ino == b->ino && a->size == b->size && a->sec == b->sec &&
           a->nsec == b->nsec;
}

static int cached_level(const struct policy_key *k, int *level) {
    unsigned s1 = __atomic_load_n(&policy_cache.seq, __ATOMIC_ACQUIRE);
    if ((s1 & 1) || !policy_cache.valid || !policy_key_eq(&policy_cache.key, k)) return 0;
    int l = policy_cache.level;
    __atomic_thread_fence(__ATOMIC_ACQUIRE);
    if (__atomic_load_n(&policy_cache.seq, __ATOMIC_RELAXED) != s1) return 0;
    *level = l;
    return 1;
}

static void publish_level(const struct policy_key *k, int level) {
    unsigned s = __atomic_load_n(&policy_cache.seq, __ATOMIC_RELAXED);
    if ((s & 1) ||
        !__atomic_compare_exchange_n(&policy_cache.seq, &s, s + 1, 0, __ATOMIC_ACQUIRE, __ATOMIC_RELAXED))
        return;
    __atomic_thread_fence(__ATOMIC_RELEASE);
    policy_cache.key = *k;
    policy_cache.level = level;
    policy_cache.valid = 1;
    __atomic_store_n(&policy_cache.seq, s + 2, __ATOMIC_RELEASE);
}

/* The cached level (policy_cache, struct scratch) carries this bit for a
 * file of a format this version does not know: read as level explicit,
 * and refreshed (refresh_due). */
#define STALE_FORMAT 0x100

/* Reads the file into the block's policy (FPS_POLICY_MAX bytes); 0 when it
 * holds the file of key *k afterwards (k is updated to what was read: the
 * file may have been replaced since stat). */
static NOINLINE int read_policy(const char *path, struct scratch *s, struct policy_key *k) {
    s->key_valid = 0;
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return -1;
    ssize_t n;
    size_t len = 0;
    while (len < FPS_POLICY_MAX - 1 &&
           ((n = read(fd, s->policy + len, FPS_POLICY_MAX - 1 - len)) > 0 || (n < 0 && errno == EINTR)))
        if (n > 0) len += (size_t)n;
    struct stat st;
    int ok = fstat(fd, &st) == 0 && st.st_size < FPS_POLICY_MAX && (size_t)st.st_size == len;
    close(fd);
    if (!ok) return -1;
    s->policy[len] = '\0';
    policy_key_of(&st, k);
    s->key = *k;
    s->level = fps_policy_level(s->policy) | (fps_policy_format_known(s->policy) ? 0 : STALE_FORMAT);
    s->key_valid = 1;
    return 0;
}

/* What a decision needs of the policy (NEED_*): the level alone, or the
 * text too where it routes (listed and up), or also where a shim is
 * routed (below listed, but not at off). */
enum { NEED_LEVEL, NEED_ROUTED, NEED_SHIM };

static int wants_text(int level, int need) {
    return need != NEED_LEVEL && (level >= FPS_LEVEL_LISTED || (need == NEED_SHIM && level > FPS_LEVEL_OFF));
}

/* The policy file's path fits here for any usual cache directory
 * (~/.local/share/flatpak/flatpark-spawn/apps/<app-id>); a longer one is
 * built in the scratch block. */
#define POLICY_PATH_STACK 256

struct policy {
    int level;
    int stale_format; /* a format this version does not know (level explicit) */
    const char *text; /* NULL: not read (not needed), or there is none */
    const char *path; /* the file, when there is one */
    long long mtime;  /* its mtime, seconds */
};

/* Fills *p: level explicit when there is no policy to read (no cache
 * directory, no file yet, too large, unreadable). The text, when needed,
 * is in c's block (claimed here). -1 when a scratch block was needed and
 * could not be had: the caller routes nothing. */
static NOINLINE int load_policy(char *const envp[], int need, struct claim *c,
                                char small[POLICY_PATH_STACK], struct policy *p) {
    p->level = FPS_LEVEL_EXPLICIT;
    p->stale_format = 0;
    p->text = NULL;
    p->path = NULL;
    const char *cache = env_get(envp, FPS_ENV("CACHE"));
    if (!cache || cache[0] != '/') return 0;
    size_t clen = strlen(cache), tail = strlen("/" FPS_CACHE_POLICY);
    char *path = small;
    size_t cap = POLICY_PATH_STACK, pos = 0;
    if (clen + tail >= cap) {
        if (claim(c) != 0) return -1;
        path = c->s->policy_path;
        cap = sizeof(c->s->policy_path);
    }
    if (fps_append(path, cap, &pos, cache, clen) < 0 ||
        fps_append(path, cap, &pos, "/" FPS_CACHE_POLICY, tail) < 0)
        return 0;
    struct stat st;
    if (stat(path, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size >= FPS_POLICY_MAX) return 0;
    p->path = path;
    p->mtime = (long long)st.st_mtim.tv_sec;
    struct policy_key k;
    policy_key_of(&st, &k);
    int level;
    int known = cached_level(&k, &level);
    if (known && !wants_text(level & ~STALE_FORMAT, need)) {
        p->level = level & ~STALE_FORMAT;
        p->stale_format = (level & STALE_FORMAT) != 0;
        return 0;
    }
    if (claim(c) != 0) return -1;
    struct scratch *s = c->s;
    if (!(s->key_valid && policy_key_eq(&s->key, &k)) && read_policy(path, s, &k) != 0) return 0;
    if (!known) publish_level(&k, s->level);
    p->mtime = s->key.sec;
    p->level = s->level & ~STALE_FORMAT;
    p->stale_format = (s->level & STALE_FORMAT) != 0;
    /* A file of an unknown format is no policy: not even its lists. */
    if (wants_text(p->level, need) && !p->stale_format) p->text = s->policy;
    return 0;
}

/* ---- the policy refresh ----
 *
 * The policy file changes only when some request reaches the agent. Where
 * the old policy keeps a name in the sandbox without asking (not under
 * forward at listed, the sandbox's own copy at fallback, a local name), a
 * wider configuration would never arrive: so at the levels that route,
 * a policy file older than FPS_POLICY_REFRESH is brought up to date
 * before the exec is decided (the command's policy mode: one round trip
 * to the agent, which looks nothing up, and writes the file). The agent
 * renews the mtime of an unchanged policy whenever it answers
 * (policyfile.Store), so an app that talks to the host anyway does not
 * refresh. A file of a format this version does not know (another
 * version's agent wrote it) is refreshed the same way, at any level: this
 * version's agent then writes it again.
 *
 * Once per FPS_POLICY_REFRESH for the whole app, not per process: whoever
 * refreshes first sets the file's mtime to now, and every other process
 * then finds it fresh. A file that cannot be touched is not refreshed
 * (else every exec would try). Not in a signal handler, and not in a vfork
 * child, whose parent waits: that exec decides by the policy it has. */
static int refresh_due(const struct policy *p) {
    if (!p->path || (p->level < FPS_LEVEL_LISTED && !p->stale_format)) return 0;
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    long long age = (long long)ts.tv_sec - p->mtime;
    return age >= FPS_POLICY_REFRESH || age < -1;
}

/* 1 when a refresh ran (and the file is worth reading again). */
static NOINLINE int refresh_policy(const struct policy *p) {
    if (in_signal_handler() || in_vfork_child()) return 0;
    if (utimensat(AT_FDCWD, p->path, NULL, 0) != 0) return 0;
    char *argv[] = {(char *)FPS_NAME, (char *)FPS_MODE_POLICY, NULL};
    run_helper(argv);
    return 1;
}

/* load_policy for decide, and the refresh when it is due. A frame of its
 * own: the policy file's path is off the stack again before the route is
 * made (TestStackBound), and p->path with it. */
static NOINLINE int policy_for_exec(char *const envp[], int need, struct claim *c, struct policy *p) {
    char path[POLICY_PATH_STACK];
    if (load_policy(envp, need, c, path, p) != 0) return -1;
    if (refresh_due(p) && refresh_policy(p) && load_policy(envp, need, c, path, p) != 0) return -1;
    p->path = NULL;
    return 0;
}

/* FPS_HOST and the target, or FPS_LOCAL. The target points into file or
 * argv, never into the scratch block, which goes back before the exec. */
static enum fps_route decide(const char *file, char *const argv[], char *const envp[],
                             int path_search, const char **target) {
    *target = NULL;
    if (!active_in(envp) || !helper[0]) return FPS_LOCAL;
    struct fps_ctx ctx;
    memset(&ctx, 0, sizeof(ctx));
    ctx.shim_dir = env_get(envp, FPS_ENV("SHIMS"));
    int shim = fps_in_shim_dir(&ctx, file);
    struct claim c = {NULL, 0};
    struct policy p;
    enum fps_route r = FPS_LOCAL;
    if (policy_for_exec(envp, shim ? NEED_SHIM : NEED_ROUTED, &c, &p) != 0) goto out;
    /* Below listed only a shim is routed (fps_route_exec): spare the rest. */
    if (p.level == FPS_LEVEL_OFF || (p.level < FPS_LEVEL_LISTED && !shim)) goto out;
    if (claim(&c) != 0) goto out;
    make_ctx(&ctx, c.s, envp);
    ctx.level = p.level;
    ctx.policy = p.text;
    r = fps_route_exec(&ctx, file, argv, path_search, target);
    if (debug()) {
        const char *parts[] = {FPS_NAME ": ", file ? file : "(null)",
                               r == FPS_HOST ? " -> host" : " -> sandbox"};
        say(parts, 3);
    }
out:
    release(&c);
    return r;
}

/* Returns only when the command could not be started; the caller then
 * goes on with the original exec. */
static void forward_exec(const char *target, char *const argv[], char *const envp[]) {
    int saved = errno;
    launch(target, argv, envp, LAUNCH_EXEC, NULL);
    errno = saved;
}

EXPORT int execve(const char *file, char *const argv[], char *const envp[]) {
    resolve();
    const char *target;
    if (decide(file, argv, envp, 0, &target) == FPS_HOST) forward_exec(target, argv, envp);
    return real_execve(file, argv, envp);
}

EXPORT int execv(const char *file, char *const argv[]) {
    return execve(file, argv, environ);
}

EXPORT int execvp(const char *file, char *const argv[]) {
    resolve();
    const char *target;
    if (decide(file, argv, NULL, 1, &target) == FPS_HOST) forward_exec(target, argv, environ);
    return real_execvp(file, argv);
}

EXPORT int execvpe(const char *file, char *const argv[], char *const envp[]) {
    resolve();
    const char *target;
    if (decide(file, argv, envp, 1, &target) == FPS_HOST) forward_exec(target, argv, envp);
    return real_execvpe(file, argv, envp);
}

/* execl, execle and execlp: the variadic arguments are counted first and
 * put in an array on the stack (or an mmap): execl and execle are
 * async-signal-safe in POSIX, so they may not allocate either.
 *
 * The body is a macro, not a function given a va_list: where the va_list
 * leaves the variadic function, gcc saves every argument register in its
 * frame, the eight floating-point ones too (128 bytes), and the function
 * it goes to is a second frame on the deepest path. Taking only pointers
 * with va_arg here, it saves the integer ones alone (TestStackBound;
 * aarch64's save area is larger than x86_64's). gcc does not inline a
 * function that uses va_arg. */
enum { VIA_EXECVE, VIA_EXECVP };
#define SMALL_ARGS 16

#define EXEC_LIST(via, with_envp)                                              \
    do {                                                                       \
        va_list ap;                                                            \
        size_t n = 0;                                                          \
        /* glibc declares arg0 nonnull; execl(f, NULL) is argc 0 all the same, \
         * so the check must not be optimized away. */                         \
        const char *first = arg0;                                              \
        __asm__("" : "+r"(first));                                             \
        if (first) {                                                           \
            va_start(ap, arg0);                                                \
            for (n = 1; va_arg(ap, const char *); n++) {}                      \
            va_end(ap);                                                        \
        }                                                                      \
        size_t bytes = (n + 1) * sizeof(char *);                               \
        char *small[SMALL_ARGS];                                               \
        char **argv = n < SMALL_ARGS ? small : map_scratch(bytes);             \
        if (!argv) { errno = ENOMEM; return -1; }                              \
        va_start(ap, arg0);                                                    \
        if (first) {                                                           \
            argv[0] = (char *)first;                                           \
            for (size_t i = 1; i < n; i++) argv[i] = va_arg(ap, char *);       \
            (void)va_arg(ap, char *); /* the terminating NULL */               \
        }                                                                      \
        argv[n] = NULL;                                                        \
        char *const *envp = (with_envp) ? va_arg(ap, char *const *) : environ; \
        va_end(ap);                                                            \
        int r = (via) == VIA_EXECVP ? execvp(file, argv) : execve(file, argv, envp); \
        if (argv != small) unmap(argv, bytes);                                 \
        return r;                                                              \
    } while (0)

EXPORT int execl(const char *file, const char *arg0, ...) {
    EXEC_LIST(VIA_EXECVE, 0);
}

EXPORT int execlp(const char *file, const char *arg0, ...) {
    EXEC_LIST(VIA_EXECVP, 0);
}

EXPORT int execle(const char *file, const char *arg0, ...) {
    EXEC_LIST(VIA_EXECVE, 1);
}

static int spawn_routed(spawn_fn real, int path_search, pid_t *pid, const char *file,
                        const posix_spawn_file_actions_t *fa, const posix_spawnattr_t *attr,
                        char *const argv[], char *const envp[]) {
    resolve();
    const char *target;
    if (decide(file, argv, envp, path_search, &target) == FPS_HOST) {
        struct spawn_args h = {real_posix_spawn, helper, pid, fa, attr};
        if (launch(target, argv, envp, LAUNCH_SPAWN, &h) == 0) return 0;
    }
    return real(pid, file, fa, attr, argv, envp);
}

EXPORT int posix_spawn(pid_t *pid, const char *path, const posix_spawn_file_actions_t *fa,
                       const posix_spawnattr_t *attr, char *const argv[], char *const envp[]) {
    resolve();
    return spawn_routed(real_posix_spawn, 0, pid, path, fa, attr, argv, envp);
}

EXPORT int posix_spawnp(pid_t *pid, const char *file, const posix_spawn_file_actions_t *fa,
                        const posix_spawnattr_t *attr, char *const argv[], char *const envp[]) {
    resolve();
    return spawn_routed(real_posix_spawnp, 1, pid, file, fa, attr, argv, envp);
}

/* ---- socket delegation ---- */

static int recv_fds(int control, int *fds, size_t count, int cloexec) {
    char data;
    union {
        char buf[CMSG_SPACE(sizeof(int) * 2)];
        struct cmsghdr align;
    } u;
    struct iovec iov = {.iov_base = &data, .iov_len = 1};
    struct msghdr msg;
    memset(&msg, 0, sizeof(msg));
    msg.msg_iov = &iov;
    msg.msg_iovlen = 1;
    msg.msg_control = u.buf;
    msg.msg_controllen = sizeof(u.buf);
    /* The command closes its end when it is done, or gives up itself. */
    if (poll_until(control, monotonic_ms() + FPS_HELPER_WAIT_MS) != 1) return -1;
    ssize_t n;
    while ((n = recvmsg(control, &msg, cloexec ? MSG_CMSG_CLOEXEC | MSG_DONTWAIT : MSG_DONTWAIT)) < 0 &&
           errno == EINTR) {}
    if (n <= 0) return -1;
    struct cmsghdr *c = CMSG_FIRSTHDR(&msg);
    if (!c || c->cmsg_level != SOL_SOCKET || c->cmsg_type != SCM_RIGHTS ||
        c->cmsg_len != CMSG_LEN(sizeof(int) * count))
        return -1;
    memcpy(fds, CMSG_DATA(c), sizeof(int) * count);
    return 0;
}

static void decimal(long long v, char out[24]) {
    char tmp[24];
    size_t n = 0;
    unsigned long long u = v < 0 ? 0ULL - (unsigned long long)v : (unsigned long long)v;
    do { tmp[n++] = (char)('0' + u % 10); u /= 10; } while (u);
    size_t k = 0;
    if (v < 0) out[k++] = '-';
    while (n) out[k++] = tmp[--n];
    out[k] = '\0';
}

/* Creates the socket(s) on the host: the command runs itself there through
 * HostCommand with the control socket as fd 3, and sends the result back
 * with SCM_RIGHTS. One short-lived helper per call; no resident broker. */
static int delegate_socket(int domain, int type, int protocol, int *fds, size_t count) {
    int ctl[2];
    if (real_socketpair(AF_UNIX, SOCK_SEQPACKET | SOCK_CLOEXEC, 0, ctl) < 0) return -1;
    if (ctl[1] == 3) { /* dup2(3, 3) would keep FD_CLOEXEC */
        int moved = fcntl(ctl[1], F_DUPFD_CLOEXEC, 4);
        close(ctl[1]);
        ctl[1] = moved;
        if (moved < 0) { close(ctl[0]); return -1; }
    }
    char d[24], t[24], p[24], c[24];
    decimal(domain, d);
    decimal(type, t);
    decimal(protocol, p);
    decimal((long long)count, c);
    char *argv[] = {(char *)FPS_NAME, (char *)FPS_MODE_SOCKET, d, t, p, c, NULL};
    posix_spawn_file_actions_t fa;
    pid_t pid;
    int rc = posix_spawn_file_actions_init(&fa);
    if (rc == 0) {
        posix_spawn_file_actions_adddup2(&fa, ctl[1], 3);
        rc = real_posix_spawn(&pid, helper, &fa, NULL, argv, environ);
        posix_spawn_file_actions_destroy(&fa);
    }
    close(ctl[1]);
    if (rc != 0) { close(ctl[0]); return -1; }
    int result = recv_fds(ctl[0], fds, count, (type & SOCK_CLOEXEC) != 0);
    close(ctl[0]);
    int status;
    wait_helper(pid, &status);
    return result;
}

/* Sockets are delegated where execs are routed: from level listed up. */
static int delegates_sockets(void) {
    struct claim c = {NULL, 0};
    char path[POLICY_PATH_STACK];
    struct policy p;
    int yes = load_policy(NULL, NEED_LEVEL, &c, path, &p) == 0 && p.level >= FPS_LEVEL_LISTED;
    release(&c);
    return yes;
}

EXPORT int socket(int domain, int type, int protocol) {
    resolve();
    int fd = real_socket(domain, type, protocol);
    if (fd >= 0 || errno != EAFNOSUPPORT || !active() || !helper[0]) return fd;
    if (!delegates_sockets()) {
        errno = EAFNOSUPPORT;
        return -1;
    }
    int out;
    if (delegate_socket(domain, type, protocol, &out, 1) < 0) {
        errno = EAFNOSUPPORT;
        return -1;
    }
    return out;
}

EXPORT int socketpair(int domain, int type, int protocol, int sv[2]) {
    resolve();
    int r = real_socketpair(domain, type, protocol, sv);
    if (r == 0 || errno != EAFNOSUPPORT || !active() || !helper[0]) return r;
    if (!delegates_sockets()) {
        errno = EAFNOSUPPORT;
        return -1;
    }
    if (delegate_socket(domain, type, protocol, sv, 2) < 0) {
        errno = EAFNOSUPPORT;
        return -1;
    }
    return 0;
}
