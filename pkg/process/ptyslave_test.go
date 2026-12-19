package process

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A virtual terminal that cannot be opened fails the start; the process
// ran on /dev/null.
func TestStartWithoutItsPTYSlave(t *testing.T) {
	pid, exit, err := StartProcess(ExecParams{
		Command:  []string{"/bin/sleep", "1000"},
		PTYSlave: filepath.Join(t.TempDir(), "gone"),
	})
	if err == nil || !strings.Contains(err.Error(), "virtual tty") {
		t.Errorf("StartProcess = %v, want the virtual tty's error", err)
	}
	if err == nil {
		syscall.Kill(pid, syscall.SIGKILL)
		<-exit
	}
}
