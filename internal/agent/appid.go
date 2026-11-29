package agent

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/flatpark/flatpark-spawn/spawnconf"
)

// AppID is the app a request comes from, for its policy. The sandbox side
// passes its FLATPAK_ID (AppArg); the agent checks it against the
// .flatpak-info of the process at the other end of the control socket
// (SO_PEERCRED, then /proc/<pid>/root/.flatpak-info, [Application] name=)
// and goes by .flatpak-info when the two differ. That keeps a wrong
// FLATPAK_ID from picking another app's policy; it is no security measure
// (code in the app can call HostCommand without the agent). Without a
// readable .flatpak-info (tests on the host) it is the argument, "" when
// that is not a valid id either.
func AppID(fd int, claimed, procRoot string) string {
	if id, err := PeerAppID(fd, procRoot); err == nil {
		return id
	}
	if spawnconf.ValidAppID(claimed) {
		return claimed
	}
	return ""
}

// PeerAppID reads the app id of the peer of fd from its .flatpak-info.
func PeerAppID(fd int, procRoot string) (string, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return "", err
	}
	if cred.Pid <= 0 {
		return "", fmt.Errorf("no peer process")
	}
	return InfoAppID(filepath.Join(procRoot, fmt.Sprint(cred.Pid), "root", ".flatpak-info"))
}

// InfoAppID reads [Application] name= of a .flatpak-info.
func InfoAppID(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	section := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		if section != "Application" {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "name" {
			id := strings.TrimSpace(v)
			if !spawnconf.ValidAppID(id) {
				return "", fmt.Errorf("%s: %q is not an app id", file, id)
			}
			return id, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("%s: no [Application] name", file)
}
