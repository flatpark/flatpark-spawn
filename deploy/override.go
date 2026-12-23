package deploy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/flatpark/gate/gateconf"
)

// ErrDowngrade: the app's override points at a newer payload than the
// entries being written. Payloads only ever move up (Parkland and rpak
// may carry different versions).
var ErrDowngrade = errors.New("the app is switched on with a newer payload")

// ErrSymlink: an override file that is a symlink is not edited (it is not
// ours to replace, and writing through it is not done).
var ErrSymlink = errors.New("the override file is a symlink; not edited")

// AppState is what an app's override says of the switch.
type AppState struct {
	App string
	// On: the switch's entries are there, for this ROOT.
	On bool
	// Version is the payload they point at.
	Version string
	// Talk: the talk-name is the switch's (FLATPARK_GATE_TALK).
	Talk bool
	// FS: the filesystem entries level full added (FLATPARK_GATE_FS).
	FS []string
	// Old: the override still has the switch under the project's old name
	// (rename.go); Version is then a payload of the old ROOT.
	Old bool
}

func (d *Deploy) readOverride(app string) (*keyfile, bool, error) {
	if !gateconf.ValidAppID(app) {
		return nil, false, fmt.Errorf("%q is not a Flatpak app id", app)
	}
	file := d.OverrideFile(app)
	st, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return parseKeyfile(nil), false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return nil, true, fmt.Errorf("%s: %w", file, ErrSymlink)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, true, err
	}
	return parseKeyfile(b), true, nil
}

func (d *Deploy) stateOf(app string, kf *keyfile) AppState {
	old := d.renameOld(kf)
	s := AppState{App: app, On: d.switchedOn(kf), Version: d.versionIn(kf), Old: old}
	if t, _ := kf.get(GroupEnvironment, envTalk); t == "1" {
		s.Talk = true
	}
	if v, ok := kf.get(GroupEnvironment, envFS); ok && v != "" {
		s.FS = strings.Split(v, ",")
	}
	return s
}

// State reads the app's override.
func (d *Deploy) State(app string) (AppState, error) {
	kf, _, err := d.readOverride(app)
	if err != nil {
		return AppState{App: app}, err
	}
	return d.stateOf(app, kf), nil
}

// Enabled are the apps whose override has the switch for this ROOT,
// sorted by id. Unreadable files are skipped.
func (d *Deploy) Enabled() ([]AppState, error) {
	entries, err := os.ReadDir(filepath.Join(d.UserDir, "overrides"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []AppState
	for _, e := range entries {
		if !e.Type().IsRegular() || !gateconf.ValidAppID(e.Name()) {
			continue
		}
		if st, err := d.State(e.Name()); err == nil && st.On {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App < out[j].App })
	return out, nil
}

// strip removes the switch's entries from kf (what RemoveOverride does).
// md: the app's metadata, to tell a preload list that only repeats the
// manifest's (removed) from one the user set (kept, without the library).
func (d *Deploy) strip(kf *keyfile, md Metadata) {
	on := d.switchedOn(kf)
	marked := map[string]bool{}
	if v, ok := kf.get(GroupEnvironment, envFS); ok {
		for _, f := range strings.Split(v, ",") {
			marked[f] = true
		}
	}
	if fss := kf.list(GroupContext, KeyFilesystems); fss != nil {
		var keep []string
		for _, f := range fss {
			if !d.Owned(GroupContext, KeyFilesystems, f) && !marked[f] {
				keep = append(keep, f)
			}
		}
		if len(keep) != len(fss) {
			kf.setList(GroupContext, KeyFilesystems, keep)
		}
	}
	if t, _ := kf.get(GroupEnvironment, envTalk); t == "1" {
		kf.del(GroupSessionBus, TalkName)
	}
	for _, kv := range kf.keys(GroupEnvironment) {
		k, v := kv[0], kv[1]
		switch {
		case k == envPreload || k == envZypakPreload:
			var keep []string
			for _, p := range strings.Split(v, ":") {
				if p != "" && !d.inRoot(p) {
					keep = append(keep, p)
				}
			}
			rest := strings.Join(keep, ":")
			switch {
			case rest == v:
			case rest == "" || rest == md.Env[k]:
				kf.del(GroupEnvironment, k)
			default:
				kf.set(GroupEnvironment, k, rest)
			}
		case k == envTmpdir:
			if on && d.Owned(GroupEnvironment, k, v) {
				kf.del(GroupEnvironment, k)
			}
		case d.Owned(GroupEnvironment, k, v):
			kf.del(GroupEnvironment, k)
		}
	}
	kf.dropEmptyGroups()
}

// add puts entries into kf, where the file does not say otherwise: a
// talk-name, TMPDIR or bash handler the file already has (the user's) is
// left, and so is not marked as the switch's; a preload list the file
// has keeps its entries after the library; host or /tmp already granted
// is not added again (nor listed in FLATPARK_GATE_FS).
func (d *Deploy) add(kf *keyfile, entries []Entry) {
	fss := kf.list(GroupContext, KeyFilesystems)
	var addFS, fullAdded []string
	talkAdded := false
	for _, e := range entries {
		switch e.Group {
		case GroupContext:
			if e.Key != KeyFilesystems {
				kf.set(e.Group, e.Key, e.Value)
				continue
			}
			if d.Owned(e.Group, e.Key, e.Value) {
				addFS = append(addFS, e.Value)
			} else if !hasFilesystem(fss, e.Value) {
				addFS = append(addFS, e.Value)
				fullAdded = append(fullAdded, e.Value)
			}
		case GroupSessionBus:
			if _, ok := kf.get(e.Group, e.Key); !ok {
				kf.set(e.Group, e.Key, e.Value)
				talkAdded = true
			}
		}
	}
	if len(addFS) > 0 {
		kf.setList(GroupContext, KeyFilesystems, append(fss, addFS...))
	}
	for _, e := range entries {
		if e.Group != GroupEnvironment {
			continue
		}
		old, has := kf.get(e.Group, e.Key)
		switch e.Key {
		case envTalk:
			if talkAdded {
				kf.set(e.Group, e.Key, e.Value)
			}
		case envFS:
			if len(fullAdded) > 0 {
				kf.set(e.Group, e.Key, strings.Join(fullAdded, ","))
			}
		case envPreload, envZypakPreload:
			lib, _, _ := strings.Cut(e.Value, ":")
			if has && old != "" {
				kf.set(e.Group, e.Key, lib+":"+old)
			} else {
				kf.set(e.Group, e.Key, e.Value)
			}
		case envTmpdir, envBashFunc:
			if !has {
				kf.set(e.Group, e.Key, e.Value)
			}
		default:
			kf.set(e.Group, e.Key, e.Value)
		}
	}
}

// WriteOverride puts entries (from Entries) into the app's override file,
// replacing the switch's previous entries (another payload version, home
// and /tmp that only level full has) and leaving everything else in
// the file as it was. Only up: when the file's switch points at a newer
// payload than entries, nothing is written (ErrDowngrade). The file is
// replaced by a rename, never written through a symlink (ErrSymlink).
func (d *Deploy) WriteOverride(app string, entries []Entry, md Metadata) error {
	kf, _, err := d.readOverride(app)
	if err != nil {
		return err
	}
	newVersion := ""
	for _, e := range entries {
		if e.Group == GroupContext && e.Key == KeyFilesystems && strings.HasSuffix(e.Value, ":ro") {
			p := filepath.Clean(d.expand(strings.TrimSuffix(e.Value, ":ro")))
			if filepath.Dir(p) == d.Root {
				newVersion = filepath.Base(p)
			}
		}
	}
	if newVersion == "" {
		return errors.New("the entries name no payload below ROOT")
	}
	old := d.renameOld(kf)
	if cur := d.versionIn(kf); !old && d.switchedOn(kf) && cur != "" && CompareVersions(newVersion, cur) < 0 {
		return fmt.Errorf("%s: %s, not %s: %w", app, cur, newVersion, ErrDowngrade)
	}
	d.strip(kf, md)
	d.add(kf, entries)
	return d.saveOverride(app, kf)
}

// RemoveOverride takes the switch's entries out of the app's override
// file; a file left with nothing in it is removed. md is the app's
// metadata (see strip); for an app no longer installed, Metadata{}.
func (d *Deploy) RemoveOverride(app string, md Metadata) error {
	kf, exists, err := d.readOverride(app)
	if err != nil || !exists {
		return err
	}
	d.renameOld(kf)
	d.strip(kf, md)
	return d.saveOverride(app, kf)
}

func (d *Deploy) saveOverride(app string, kf *keyfile) error {
	file := d.OverrideFile(app)
	if kf.empty() {
		err := os.Remove(file)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return writeFile(filepath.Dir(file), app, kf.bytes(), 0o644)
}
