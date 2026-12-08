// staticexec is a statically linked caller, as Go and musl programs are:
// the preload library is never in it, so a host command reaches it only
// through a shim in PATH (README, Shims: automatic shims). The e2e
// builds it on the host (CGO_ENABLED=0) and runs it in the test app.
//
//	staticexec NAME ARGS...   exec.LookPath(NAME) in PATH, run it, exit as it did
//	staticexec -which NAME    print what exec.LookPath finds
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-which" {
		p, err := exec.LookPath(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(p)
		return
	}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: staticexec NAME ARGS... | -which NAME")
		os.Exit(2)
	}
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		os.Exit(ee.ExitCode())
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(111)
	}
}
