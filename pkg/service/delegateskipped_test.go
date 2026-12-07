package service

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A delegation skipped at the start (a cgroup slinit added on its own,
// best-effort since 4.15.0) left the record saying delegate: guess-main-
// pid looked in a delegate-subgroup that was never made ("failed to
// discover daemon pid"), the stop removed the cgroup as a delegated
// tree, and show said Delegate yes. The skip is now recorded and undone
// at the next start.
func TestDelegationSkippedAtStart(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "d")
	rec := svc.Record()
	rec.SetCgroupPath("/sys/fs/cgroup/x")
	rec.SetDelegate(true, nil)
	rec.SetDelegateSubgroup("sup")

	var p process.ExecParams
	rec.ApplyProcessAttrs(&p)
	if p.DelegationSkipped == nil {
		t.Fatal("no DelegationSkipped callback in the start's parameters")
	}
	p.DelegationSkipped()
	if got := rec.mainCgroupPath(); got != "/sys/fs/cgroup/x" {
		t.Errorf("mainCgroupPath = %q after a skipped delegation; want the service's own cgroup", got)
	}
	if out := RenderShow(svc); strings.Contains(out, "Delegate=yes") || strings.Contains(out, "DelegateSubgroup") {
		t.Errorf("show still reports the delegation:\n%s", out)
	}
	var tree bool
	oldTree, oldPlain := removeCgroupTreeFunc, removeCgroupFunc
	removeCgroupTreeFunc = func(string) error { tree = true; return nil }
	removeCgroupFunc = func(string) error { return nil }
	defer func() { removeCgroupTreeFunc, removeCgroupFunc = oldTree, oldPlain }()
	rec.removeOwnCgroup()
	if tree {
		t.Error("the cgroup was removed as a delegated tree")
	}

	rec.resetDelegateSkipped()
	if got := rec.mainCgroupPath(); got != "/sys/fs/cgroup/x/sup" {
		t.Errorf("mainCgroupPath = %q at the next start; want the delegate-subgroup", got)
	}
}
