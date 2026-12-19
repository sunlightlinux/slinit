package process

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
)

// findInOwnPath looks for a command written without a slash in the PATH the
// command itself gets, when slinit's own PATH does not lead to it. os/exec
// looks in slinit's only, which PID 1 often does not have at all: then no
// such command started, whatever PATH or exec-search-path the service was
// given, while the same service with a sandbox, where slinit-runner looks
// it up, did. Only absolute directories count, as for slinit's own.
func findInOwnPath(cmd *exec.Cmd, name string) {
	if !errors.Is(cmd.Err, exec.ErrNotFound) || strings.Contains(name, "/") {
		return
	}
	path := ""
	for _, kv := range cmd.Env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v // the last one is what the command sees
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			cmd.Path, cmd.Err = p, nil
			return
		}
	}
}
