//go:build cgo

package routetest

/*
#cgo CFLAGS: -std=c11 -Wall -Wextra -Werror
#include <stdlib.h>
#include "route.h"

void rt_reset(const char *host);
void rt_set_shim_dir(const char *dir);
void rt_set_policy(const char *text);
int rt_policy_level(const char *text);
int rt_lookups(void);
int rt_route(const char *path, const char *cache_host, const char *cache_none,
             const char *cwd, int tmp_shared, long long now, const char *file, char **argv,
             int path_search, char *target, int target_len);
int rt_mentions_private(const char *arg, int tmp_shared);
int rt_is_private(const char *path, int tmp_shared);
int rt_cache_state(const char *cache_host, const char *cache_none, long long now,
                   const char *name, int local);
void rt_cwd_key(const char *cwd, char *out);
static const char *rt_cmd_name(void) { return FPS_CMD_NAME; }
static const char *rt_cmd_compat(void) { return FPS_CMD_COMPAT; }
static const char *rt_policy_format(void) { return FPS_POLICY_FORMAT; }
int rt_policy_format_known(const char *text);
*/
import "C"

import (
	"strings"
	"unsafe"
)

// Route constants and TTLs from route.h.
const (
	Local         = int(C.FPS_LOCAL)
	Host          = int(C.FPS_HOST)
	CacheUnknown  = int(C.FPS_CACHE_UNKNOWN)
	CacheHost     = int(C.FPS_CACHE_HOST)
	CacheNone     = int(C.FPS_CACHE_NONE)
	NegTTLLocal   = int64(C.FPS_NEG_TTL_LOCAL)
	NegTTLMissing = int64(C.FPS_NEG_TTL_MISSING)

	LevelOff      = int(C.FPS_LEVEL_OFF)
	LevelExplicit = int(C.FPS_LEVEL_EXPLICIT)
	LevelListed   = int(C.FPS_LEVEL_LISTED)
	LevelFallback = int(C.FPS_LEVEL_FALLBACK)
	LevelFull     = int(C.FPS_LEVEL_FULL)
	PolicyMax     = int(C.FPS_POLICY_MAX)

	AnswerTimeoutMS = int64(C.FPS_ANSWER_TIMEOUT_MS)
	HelperWaitMS    = int64(C.FPS_HELPER_WAIT_MS)
	PolicyRefreshS  = int64(C.FPS_POLICY_REFRESH)
)

// CmdName and CmdCompat are route.h's FPS_CMD_NAME and FPS_CMD_COMPAT.
func CmdName() string   { return C.GoString(C.rt_cmd_name()) }
func CmdCompat() string { return C.GoString(C.rt_cmd_compat()) }

// PolicyFormat is route.h's FPS_POLICY_FORMAT.
func PolicyFormat() string { return C.GoString(C.rt_policy_format()) }

// PolicyFormatKnown runs fps_policy_format_known.
func PolicyFormatKnown(text string) bool {
	c := C.CString(text)
	defer C.free(unsafe.Pointer(c))
	return C.rt_policy_format_known(c) != 0
}

// Ctx is the input of one decision.
type Ctx struct {
	Path      string // sandbox PATH
	Local     string // ':'-separated names the policy keeps local (local lines)
	CacheHost string // "" for no cache
	CacheNone string
	Cwd       string
	TmpShared bool
	Now       int64
	HostHas   string // ':'-separated names the fake host lookup reports
	ShimDir   string // FLATPARK_SPAWN_SHIMS
	// Policy is the policy file's text; "" for none, which these tests
	// take as level full (0.2's behaviour).
	Policy string
}

func cstr(s string) *C.char {
	if s == "" {
		return nil
	}
	return C.CString(s)
}

func free(p *C.char) {
	if p != nil {
		C.free(unsafe.Pointer(p))
	}
}

func b2i(b bool) C.int {
	if b {
		return 1
	}
	return 0
}

// Route runs fps_route_exec. It returns the route, the host target and how
// many times the host was asked.
func Route(c Ctx, file string, argv []string, pathSearch bool) (int, string, int) {
	if c.Local != "" {
		// Kept local by the policy (the only local list since 0.4).
		if c.Policy == "" {
			c.Policy = "gen 1\nlevel full\n"
		}
		for _, n := range strings.Split(c.Local, ":") {
			c.Policy += "local " + n + "\n"
		}
	}
	host := cstr(c.HostHas)
	C.rt_reset(host)
	free(host)
	shims := cstr(c.ShimDir)
	C.rt_set_shim_dir(shims)
	defer func() { C.rt_set_shim_dir(nil); free(shims) }()
	pol := cstr(c.Policy)
	C.rt_set_policy(pol)
	defer func() { C.rt_set_policy(nil); free(pol) }()
	cargv := C.malloc(C.size_t(len(argv)+1) * C.size_t(unsafe.Sizeof(uintptr(0))))
	defer C.free(cargv)
	slots := unsafe.Slice((**C.char)(cargv), len(argv)+1)
	if c.Local != "" {
		// Kept local by the policy (the only local list since 0.4).
		if c.Policy == "" {
			c.Policy = "gen 1\nlevel full\n"
		}
		for _, n := range strings.Split(c.Local, ":") {
			c.Policy += "local " + n + "\n"
		}
	}
	for i, a := range argv {
		slots[i] = C.CString(a)
	}
	slots[len(argv)] = nil
	defer func() {
		for i := range argv {
			C.free(unsafe.Pointer(slots[i]))
		}
	}()
	strs := []*C.char{cstr(c.Path), cstr(c.CacheHost), cstr(c.CacheNone), cstr(c.Cwd), cstr(file)}
	defer func() {
		for _, s := range strs {
			free(s)
		}
	}()
	var target [4096]C.char
	r := C.rt_route(strs[0], strs[1], strs[2], strs[3], b2i(c.TmpShared), C.longlong(c.Now),
		strs[4], (**C.char)(cargv), b2i(pathSearch), &target[0], C.int(len(target)))
	return int(r), C.GoString(&target[0]), int(C.rt_lookups())
}

// MentionsPrivate runs fps_mentions_private_path.
func MentionsPrivate(arg string, tmpShared bool) bool {
	a := C.CString(arg)
	defer free(a)
	return C.rt_mentions_private(a, b2i(tmpShared)) != 0
}

// IsPrivate runs fps_is_private_path.
func IsPrivate(path string, tmpShared bool) bool {
	p := C.CString(path)
	defer free(p)
	return C.rt_is_private(p, b2i(tmpShared)) != 0
}

// CacheState runs fps_cache_state.
func CacheState(cacheHost, cacheNone string, now int64, name string, local bool) int {
	h, n, nm := cstr(cacheHost), cstr(cacheNone), cstr(name)
	defer free(h)
	defer free(n)
	defer free(nm)
	return int(C.rt_cache_state(h, n, C.longlong(now), nm, b2i(local)))
}

// CwdKey runs fps_cwd_key.
func CwdKey(cwd string) string {
	c := C.CString(cwd)
	defer C.free(unsafe.Pointer(c))
	var out [17]C.char
	C.rt_cwd_key(c, &out[0])
	return C.GoString(&out[0])
}

// PolicyLevel runs fps_policy_level.
func PolicyLevel(text string) int {
	p := C.CString(text)
	defer free(p)
	return int(C.rt_policy_level(p))
}
