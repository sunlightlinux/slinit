package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// userSliceRoot is the cgroup a user instance makes its slices under: its
// own, as systemd --user makes its slices under user@UID.service. That
// works only when the cgroup was delegated to the user (the system's
// user-manager service with delegate = yes). cgroup v2 forbids a cgroup
// that holds processes from also handing controllers to children, so
// the instance first moves itself into an init.scope child, as systemd
// --user does; the move is also the test that it may write there.
//
// cgroupFile and cgroupRoot are /proc/self/cgroup and /sys/fs/cgroup,
// parameters for the tests; pid is the process to move. On any failure
// it returns "" (slices off) and why.
func userSliceRoot(cgroupFile, cgroupRoot string, pid int) (string, error) {
	b, err := os.ReadFile(cgroupFile)
	if err != nil {
		return "", err
	}
	own := ""
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			own = p
			break
		}
	}
	if own == "" || own == "/" {
		return "", errors.New("not in a cgroup v2 subtree of its own")
	}
	root := filepath.Join(cgroupRoot, own)
	if filepath.Base(root) == "init.scope" {
		// Already moved (a re-exec): its parent is the instance's.
		return filepath.Dir(root), nil
	}
	scope := filepath.Join(root, "init.scope")
	if err := os.Mkdir(scope, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("%s: %w", root, err)
	}
	f, err := os.OpenFile(filepath.Join(scope, "cgroup.procs"), os.O_WRONLY, 0)
	if err != nil {
		os.Remove(scope)
		return "", fmt.Errorf("%s: %w", scope, err)
	}
	_, werr := f.WriteString(strconv.Itoa(pid))
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(scope)
		return "", fmt.Errorf("moving into %s: %w", scope, errors.Join(werr, cerr))
	}
	return root, nil
}
