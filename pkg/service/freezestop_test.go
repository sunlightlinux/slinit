package service

import (
	"os"
	"path/filepath"
	"testing"
)

// The stop of a frozen service thaws it first, and only then signals it;
// one that is not frozen is left alone.
func TestStopThawsAFrozenService(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "web")
	set.AddService(svc)
	dir := t.TempDir()
	svc.Record().SetCgroupPath(dir)
	file := filepath.Join(dir, "cgroup.freeze")
	state := func() string { data, _ := os.ReadFile(file); return string(data) }

	for _, freeze := range []bool{true, false} {
		set.StartService(svc)
		want := ""
		if freeze {
			if err := svc.Record().Freeze(); err != nil {
				t.Fatal(err)
			}
			if state() != "1" {
				t.Fatalf("cgroup.freeze = %q after a freeze", state())
			}
			want = "0"
		}
		set.StopService(svc)
		if svc.State() != StateStopped {
			t.Fatalf("state %v, want STOPPED", svc.State())
		}
		if state() != want {
			t.Errorf("frozen %v: cgroup.freeze = %q after the stop, want %q", freeze, state(), want)
		}
		os.Remove(file)
	}
}
