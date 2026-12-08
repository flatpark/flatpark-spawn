package spawnconf

import "slices"

// Effect is what a change of the configuration means for one app and when
// the app follows it (README, Policy, caches and when a change applies):
//   - wider (a higher level, a name added to forward, one taken out of
//     local), from listed, fallback or full: within about 30 s. The app's
//     policy arrives with its next request to the host; where its old
//     policy would not ask (a name not under forward, the sandbox's own
//     copy at fallback, a local name), the app's first command after its
//     policy is 30 s old refreshes it (PolicyRefresh in the command), so
//     the wider setting does not wait for a request that never comes;
//   - narrower: at the next request too, but until then a command the app
//     ran in the last 30 s may still be started on the host directly from
//     the sandbox's cache; restarting the app applies it at once;
//   - off and back, and shims: only when the app starts again (the
//     permission, the preload library and the shims are set up then);
//   - wider from explicit (up to listed, fallback or full, or a name taken
//     out of local): at explicit nothing the app runs by itself asks the
//     host and nothing refreshes its policy (the preload library does not
//     intercept, bash's fallback and a local shim decide by the cached
//     policy), so it arrives with the next shim or explicit call that does
//     reach the host; a restart applies it for sure.
type Effect struct {
	AppID         string
	Before, After Effective
	// Changed: the app's level or one of its lists differ.
	Changed bool
	// Wider, Narrower: more, or less, of what the app runs may go to the
	// host. Both can hold (a higher level with a new local name).
	Wider, Narrower bool
	// SwitchedOn, SwitchedOff: from off to another level, or back. The
	// app's --talk-name=org.freedesktop.Flatpak should follow.
	SwitchedOn, SwitchedOff bool
	// ShimsChanged: the app's shims differ.
	ShimsChanged bool
	// FromExplicit: wider, from explicit (to a level that forwards by
	// itself, listed and up, or a name out of local); see above.
	FromExplicit bool
}

// Compare is the Effect of going from before to after for appID.
func Compare(before, after Config, appID string) Effect {
	b, a := Resolve(before, appID), Resolve(after, appID)
	e := Effect{AppID: appID, Before: b, After: a}
	bi, ai := slices.Index(Levels, b.Level), slices.Index(Levels, a.Level)
	e.Wider, e.Narrower = ai > bi, ai < bi
	e.SwitchedOn = b.Level == Off && a.Level != Off
	e.SwitchedOff = b.Level != Off && a.Level == Off
	gained := func(from, to []string) bool {
		for _, n := range to {
			if !contains(from, n) {
				return true
			}
		}
		return false
	}
	// At off the lists mean nothing: the level says it all.
	if b.Level != Off && a.Level != Off {
		if gained(b.Forward, a.Forward) || gained(a.Local, b.Local) {
			e.Wider = true
		}
		if gained(a.Forward, b.Forward) || gained(b.Local, a.Local) {
			e.Narrower = true
		}
	}
	e.ShimsChanged = gained(b.Shims, a.Shims) || gained(a.Shims, b.Shims)
	e.FromExplicit = b.Level == Explicit && (a.Level.Intercepts() || e.Wider)
	e.Changed = e.Wider || e.Narrower || e.ShimsChanged
	return e
}

// Restart: the app follows the change only once it starts again.
func (e Effect) Restart() bool {
	return e.SwitchedOn || e.SwitchedOff || e.ShimsChanged || e.FromExplicit
}

// Notes say, in English, when the app follows the change (for
// `flatpark-spawn set`; Parkland words its own).
func (e Effect) Notes() []string {
	if !e.Changed {
		return []string{"no change for this app"}
	}
	var out []string
	switch {
	case e.SwitchedOn:
		out = append(out, "switched on: restart the app (it also needs --talk-name=org.freedesktop.Flatpak)")
	case e.SwitchedOff:
		out = append(out, "switched off: the host refuses the app's requests from now on; restart the app to unload flatpark-spawn")
	case e.FromExplicit:
		out = append(out, "wider, from explicit: at explicit the app does not ask the host by itself, so it follows at its next shim or explicit call; restart the app to apply it")
	case e.Narrower:
		out = append(out, "narrower: applies at the app's next request to the host, within about 30 s; restart the app to apply it at once")
	case e.Wider:
		out = append(out, "wider: applies within about 30 s (at the app's next request to the host, or its first command once its policy is 30 s old); restart the app to apply it at once")
	}
	if e.ShimsChanged && !e.SwitchedOn && !e.SwitchedOff {
		out = append(out, "shims change when the app restarts")
	}
	return out
}
