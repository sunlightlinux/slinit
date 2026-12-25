package service

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A controller named in delegate that the kernel does not have was warned
// about at every start of the service, each restart included.
func TestDelegateMissingWarnedOnce(t *testing.T) {
	_, tl := newTestSet()
	logger := &warnLogger{testLogger: tl}
	rec := NewProcessService(NewServiceSet(logger), "d").Record()
	want := 0
	start := func(what, missing string, more int) {
		t.Helper()
		var p process.ExecParams
		rec.ApplyProcessAttrs(&p)
		p.DelegateMissing("delegate: controllers missing: " + missing)
		want += more
		logger.mu.Lock()
		defer logger.mu.Unlock()
		if len(logger.warns) != want {
			t.Errorf("%s: warnings %q, want %d", what, logger.warns, want)
		}
	}
	rec.SetDelegate(true, []string{"hugetlb", "rdma"})
	start("first start", "hugetlb", 1)
	start("restart", "hugetlb", 0)
	start("another one missing", "hugetlb, rdma", 1)
	rec.SetDelegate(true, []string{"hugetlb", "rdma"})
	start("after a reload", "hugetlb, rdma", 1)
}
