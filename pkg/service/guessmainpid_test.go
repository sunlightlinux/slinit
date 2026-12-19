package service

import "testing"

// guess-main-pid looks in the delegate-subgroup, where the main process
// was started; elsewhere in the service's own cgroup.
func TestMainCgroupPath(t *testing.T) {
	set, _ := newTestSet()
	rec := NewServiceRecord(nil, set, "d", TypeBGProcess)
	rec.SetCgroupPath("/sys/fs/cgroup/x")
	if got := rec.mainCgroupPath(); got != "/sys/fs/cgroup/x" {
		t.Errorf("plain: %q", got)
	}
	rec.SetDelegateSubgroup("sup")
	if got := rec.mainCgroupPath(); got != "/sys/fs/cgroup/x" {
		t.Errorf("subgroup without delegate: %q", got)
	}
	rec.SetDelegate(true, nil)
	if got := rec.mainCgroupPath(); got != "/sys/fs/cgroup/x/sup" {
		t.Errorf("delegated subgroup: %q", got)
	}
	rec.SetCgroupPath("")
	if got := rec.mainCgroupPath(); got != "" {
		t.Errorf("no cgroup: %q", got)
	}
}
