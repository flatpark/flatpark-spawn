/* launch MODE PROG [ARGS...]
 *
 * Starts PROG through one member of the exec or posix_spawn family, with
 * the environment unchanged, as an app would. execle/execvpe/spawn* pass an
 * explicit copy of environ (the hook must read the envp it is given).
 * fork: fork while a second thread keeps malloc busy, exec in the child
 * (Chromium, node-pty): the hook must not take the allocator's locks.
 * vfork: execvp in a vfork child (Python's subprocess).
 * execl* take at most two arguments. Exits with PROG's status, or 111 when
 * it could not start it.
 *
 * launch repolicy NEW PROG [ARGS...]: posix_spawnp PROG twice, then rename
 * NEW over $FLATPARK_SPAWN_CACHE/policy and posix_spawnp it once more: the
 * library must notice the new policy within the same process.
 *
 * Small stacks, each of SIZE bytes with inaccessible memory directly below
 * it (a frame larger than the stack faults instead of writing over memory):
 *   launch sig SIZE MODE PROG [ARGS...]      MODE's exec in a SIGUSR1
 *                                            handler on a sigaltstack
 *   launch sigfork SIZE MODE PROG [ARGS...]  the handler forks, the child
 *                                            (still on that stack) execs
 *   launch thread SIZE MODE PROG [ARGS...]   in a thread with that stack
 * Below a sigaltstack, and below a thread's where SIZE is at least the
 * system's smallest thread stack, that is one page. Where the smallest is
 * larger (aarch64: PTHREAD_STACK_MIN is 128 KiB), the thread is given that
 * minimum and all of it below the top SIZE bytes is inaccessible: what the
 * thread can use is still SIZE (glibc keeps its thread descriptor and the
 * static TLS at the top of a stack it is given, as on any size).
 * MODE: execve, execve0 (execve(PROG, [ARGS...]): ARGS[0] is argv[0]),
 * execvp, execl, spawnp (posix_spawnp and waitpid). When the
 * exec fails (or after spawnp) it prints "stack used: N of SIZE" to
 * stderr: the bytes the call wrote, by the pattern painted beforehand,
 * and for a thread how large a stack pthread was given. Exits 2, with the
 * reason on stderr, when it could not set the stack up. */
#define _GNU_SOURCE
#include <errno.h>
#include <pthread.h>
#include <spawn.h>
#include <stdio.h>
#include <stdlib.h>
#include <signal.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/wait.h>
#include <unistd.h>

extern char **environ;

/* What the handler or thread runs: set in main before. */
static const char *small_mode;
static char **small_child;
static unsigned char *small_stack;
static size_t small_size;
static volatile int small_status = 111;

static int status_code(int st);

/* Async-signal-safe: it runs in a signal handler. */
static void small_exec(void) {
    char **c = small_child;
    if (!strcmp(small_mode, "execve")) execve(c[0], c, environ);
    else if (!strcmp(small_mode, "execve0")) execve(c[0], c + 1, environ);
    else if (!strcmp(small_mode, "execvp")) execvp(c[0], c);
    else if (!strcmp(small_mode, "execl")) execl(c[0], c[0], c[1], (char *)NULL);
    else if (!strcmp(small_mode, "spawnp")) {
        pid_t pid;
        int st;
        if (posix_spawnp(&pid, c[0], NULL, NULL, c, environ) == 0 && waitpid(pid, &st, 0) == pid)
            small_status = status_code(st);
    }
}

static void on_usr1(int sig) {
    (void)sig;
    small_exec();
}

static void on_usr1_fork(int sig) {
    (void)sig;
    pid_t pid = fork();
    if (pid == 0) {
        small_exec();
        _exit(111);
    }
    int st;
    if (pid > 0 && waitpid(pid, &st, 0) == pid) small_status = status_code(st);
}

static void *small_thread(void *arg) {
    (void)arg;
    small_exec();
    return NULL;
}

/* SIZE bytes of stack, painted, with BELOW bytes (whole pages) of
 * PROT_NONE directly under them. Returns the start of the whole. */
static unsigned char *guarded(size_t size, size_t below) {
    unsigned char *m = mmap(NULL, below + size, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    if (m == MAP_FAILED) return NULL;
    if (mprotect(m, below, PROT_NONE) != 0) {
        munmap(m, below + size);
        return NULL;
    }
    memset(m + below, 0xa5, size);
    return m;
}

/* The smallest stack pthread_attr_setstack takes here. */
static size_t thread_stack_min(void) {
    long m = sysconf(_SC_THREAD_STACK_MIN);
    return m > 0 ? (size_t)m : 0;
}

static int small_stacks(const char *how, char **argv) {
    small_size = (size_t)atol(argv[0]);
    small_mode = argv[1];
    small_child = argv + 2;
    if (!small_size || !small_child[0]) return 2;
    int thread = !strcmp(how, "thread");
    size_t page = (size_t)sysconf(_SC_PAGESIZE), below = page, min = thread ? thread_stack_min() : 0;
    if (small_size + below < min) below = (min - small_size + page - 1) / page * page;
    unsigned char *base = guarded(small_size, below);
    if (!base) {
        fprintf(stderr, "%s: %zu bytes above %zu: %s\n", how, small_size, below, strerror(errno));
        return 2;
    }
    small_stack = base + below;
    if (thread) {
        pthread_attr_t a;
        pthread_t t;
        int rc = pthread_attr_init(&a);
        if (rc == 0) rc = pthread_attr_setstack(&a, base, below + small_size);
        if (rc == 0) rc = pthread_create(&t, &a, small_thread, NULL);
        if (rc != 0) {
            fprintf(stderr, "thread: a stack of %zu (%zu usable, the smallest is %zu): %s\n",
                    below + small_size, small_size, min, strerror(rc));
            return 2;
        }
        pthread_join(t, NULL);
    } else {
        stack_t ss = {.ss_sp = small_stack, .ss_size = small_size, .ss_flags = 0};
        struct sigaction sa;
        memset(&sa, 0, sizeof(sa));
        sa.sa_handler = !strcmp(how, "sigfork") ? on_usr1_fork : on_usr1;
        sa.sa_flags = SA_ONSTACK;
        if (sigaltstack(&ss, NULL) != 0 || sigaction(SIGUSR1, &sa, NULL) != 0) {
            fprintf(stderr, "%s: sigaltstack of %zu: %s\n", how, small_size, strerror(errno));
            return 2;
        }
        raise(SIGUSR1);
    }
    size_t untouched = 0;
    while (untouched < small_size && small_stack[untouched] == 0xa5) untouched++;
    fprintf(stderr, "stack used: %zu of %zu", small_size - untouched, small_size);
    if (thread) fprintf(stderr, " (pthread's stack %zu, the lowest %zu inaccessible)", below + small_size, below);
    fprintf(stderr, "\n");
    return small_status;
}

static void *spin(void *arg) {
    (void)arg;
    for (;;) {
        free(malloc(64));
        usleep(100);
    }
    return NULL;
}

static int status_code(int st) { return WIFEXITED(st) ? WEXITSTATUS(st) : 128 + WTERMSIG(st); }

int main(int argc, char **argv) {
    if (argc < 3) return 2;
    const char *mode = argv[1];
    if (!strcmp(mode, "sig") || !strcmp(mode, "sigfork") || !strcmp(mode, "thread")) {
        if (argc < 5) return 2;
        return small_stacks(mode, argv + 2);
    }
    if (!strcmp(mode, "repolicy")) {
        if (argc < 4) return 2;
        const char *cache = getenv("FLATPARK_SPAWN_CACHE");
        char dst[4096];
        snprintf(dst, sizeof(dst), "%s/policy", cache ? cache : "");
        int code = 0;
        for (int i = 0; i < 3; i++) {
            if (i == 2 && rename(argv[2], dst) != 0) { perror("rename"); return 2; }
            pid_t pid;
            int rc = posix_spawnp(&pid, argv[3], NULL, NULL, argv + 3, environ);
            if (rc != 0) { printf("spawn: %s\n", strerror(rc)); fflush(stdout); code = 111; continue; }
            int st;
            waitpid(pid, &st, 0);
            if (status_code(st)) code = status_code(st);
        }
        return code;
    }
    char **child = argv + 2;
    size_t n = 0;
    while (environ[n]) n++;
    char **env = calloc(n + 1, sizeof(*env));
    memcpy(env, environ, n * sizeof(*env));
    char *a1 = child[1], *a2 = a1 ? child[2] : NULL;
    if (!strncmp(mode, "execl", 5) && a2 && child[3]) return 2;

    if (!strcmp(mode, "execve")) execve(child[0], child, env);
    else if (!strcmp(mode, "execv")) execv(child[0], child);
    else if (!strcmp(mode, "execvp")) execvp(child[0], child);
    else if (!strcmp(mode, "execvpe")) execvpe(child[0], child, env);
    else if (!strcmp(mode, "execl")) execl(child[0], child[0], a1, a2, (char *)NULL);
    else if (!strcmp(mode, "execlp")) execlp(child[0], child[0], a1, a2, (char *)NULL);
    else if (!strcmp(mode, "execle")) execle(child[0], child[0], a1, a2, (char *)NULL, env);
    else if (!strcmp(mode, "spawn") || !strcmp(mode, "spawnp")) {
        pid_t pid;
        int rc = mode[5] ? posix_spawnp(&pid, child[0], NULL, NULL, child, env)
                         : posix_spawn(&pid, child[0], NULL, NULL, child, env);
        if (rc != 0) { fprintf(stderr, "%s: %s\n", mode, strerror(rc)); return 111; }
        int st;
        waitpid(pid, &st, 0);
        return status_code(st);
    } else if (!strcmp(mode, "vfork")) {
        pid_t pid = vfork();
        if (pid == 0) {
            execvp(child[0], child);
            _exit(111);
        }
        int st;
        waitpid(pid, &st, 0);
        return status_code(st);
    } else if (!strcmp(mode, "fork")) {
        pthread_t t;
        pthread_create(&t, NULL, spin, NULL);
        usleep(1000);
        fflush(NULL);
        pid_t pid = fork();
        if (pid == 0) {
            execve(child[0], child, env);
            _exit(111);
        }
        int st;
        waitpid(pid, &st, 0);
        return status_code(st);
    } else return 2;
    fprintf(stderr, "%s: %s\n", mode, strerror(errno));
    return 111;
}
