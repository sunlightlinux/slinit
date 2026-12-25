package service

import "testing"

// The cgroup file system may be mounted by a service: the finder is asked at
// the start of each service with a cgroup, until it has an answer.
func TestCgroupFinderAskedUntilMounted(t *testing.T) {
	set, _ := newTestSet()
	asked, mounted := 0, false
	set.SetCgroupFinder(func() bool {
		asked++
		if mounted {
			set.SetSliceRoot("/sys/fs/cgroup/pod")
		}
		return mounted
	})
	enter := func(slice string) string {
		s := NewProcessService(set, "s"+slice)
		s.Record().SetSlice(slice)
		s.Record().enterCgroup()
		return s.Record().OwnCgroupPath()
	}
	enter("")
	if asked != 0 {
		t.Errorf("asked for a service without a cgroup")
	}
	if got := enter("a.slice"); asked != 1 || got != "/sys/fs/cgroup/a.slice/sa.slice" {
		t.Errorf("before the mount: asked %d times, %s", asked, got)
	}
	mounted = true
	if got := enter("a.slice"); asked != 2 || got != "/sys/fs/cgroup/pod/a.slice/sa.slice" {
		t.Errorf("after it: asked %d times, %s", asked, got)
	}
	if enter("a.slice"); asked != 2 {
		t.Errorf("asked again: %d", asked)
	}
}
