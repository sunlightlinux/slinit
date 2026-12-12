package service

import (
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// "A directory another running service also names is left
// open: closing it would cut that service off" (lockDynamicServiceDirs).
// serviceDirInUseElsewhere compares whole paths only, so a running
// service whose directory lies inside the stopping one's
// (state-directory = app/data under the dynamic service's app, which
// parseServiceDirNames permits) is cut off all the same: its parent
// becomes root's, 0700.
func TestDynamicStopLeavesOpenAParentOfARunningServicesDir(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	base := t.TempDir()
	app := process.ServiceDir{Path: filepath.Join(base, "app"), Base: base, Mode: 0o755, Kind: "state"}
	set, svc, other, uid := dynFixture(t, []process.ServiceDir{app}, filepath.Join(app.Path, "data"))
	if other.State() != StateStarted {
		t.Fatalf("other is %v; want STARTED", other.State())
	}
	set.StopService(svc)
	if u, m := modeOwner(t, app.Path); u == 0 && m == 0o700 {
		t.Errorf("%s closed (root, 0700) while running service 'other' has its state directory %s inside it",
			app.Path, filepath.Join(app.Path, "data"))
	}
	if !set.UIDPool().InUse(uid) {
		t.Errorf("UID %d released while a running service's directory lies inside the one it owned", uid)
	}
}
