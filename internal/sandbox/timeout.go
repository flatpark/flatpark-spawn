package sandbox

import "time"

// AnswerTimeout bounds every request to the host whose answer a caller
// waits for before anything runs: the preload library's lookup, a policy
// refresh, a socket, a forward's (or a shim's) wait for the agent's answer
// or for a direct start. Not the command's run once it started. As long as
// enable.sh's probe. When it passes, the caller goes on as if the host had
// not answered (locally); this process ends or execs, which closes its end
// of the bus connection, and HostCommand ends the host side
// (hostcmd.FlagWatchBus). A bus that accepts the connection but never
// answers (a hung proxy or session helper) would otherwise keep the app's
// exec waiting forever. preload/route.h's FPS_ANSWER_TIMEOUT_MS says the
// same (internal/routetest checks it).
const AnswerTimeout = 5 * time.Second

// PolicyRefresh: a policy file older than this is refreshed (names.ModePolicy)
// by the preload library before the next exec it routes, at the levels that
// route (listed and up); an agent answer that brings the same policy again
// makes it new (Cache.StorePolicy). So a wider configuration reaches a
// running app within this long even where its old policy would never ask
// the host (a name kept local, or not under forward at listed). As
// preload/route.h's FPS_POLICY_REFRESH (internal/routetest checks it).
const PolicyRefresh = 30 * time.Second

// Within runs f and waits at most d for it to return; false when it did
// not. f goes on in the background: the caller must not read what f
// writes then, and what f holds (a bus connection) is released when this
// process exits or execs.
func Within(d time.Duration, f func()) bool {
	done := make(chan struct{})
	go func() {
		f()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}
