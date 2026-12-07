package process

import (
	"os"
	"path/filepath"
	"testing"
)

// A symlink a service's user planted on the lock-file path does not have
// root create the lock file in the link's target.
func TestLockFileRefusesPlantedLink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root every file here is root's, which the rule trusts")
	}
	old := pathSelf
	pathSelf = func() uint32 { return 0 }
	defer func() { pathSelf = old }()
	base, victim := t.TempDir(), t.TempDir()
	os.Symlink(victim, filepath.Join(base, "sub"))
	p := ExecParams{ServiceName: "svc", Command: []string{"/bin/true"}, LockFile: filepath.Join(base, "sub", "nologin")}
	if _, ch, err := StartProcess(p); err == nil {
		<-ch
		t.Error("lock-file followed a service user's symlink")
	}
	if _, err := os.Lstat(filepath.Join(victim, "nologin")); err == nil {
		t.Fatal("lock file created in the link's target")
	}
}
