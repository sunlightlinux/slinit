package process

import (
	"strings"
	"testing"
)

// A start writes the slices' values before the service's cgroup is made, and
// goes on when they are refused.
func TestStartWritesSliceSettings(t *testing.T) {
	var order []string
	var got error
	pid, done, err := StartProcess(ExecParams{
		Command:    []string{"/bin/true"},
		CgroupPath: "/nonexistent/slice/svc",
		SliceSettings: []SliceCgroup{{Path: "/nonexistent/slice", Settings: []CgroupSetting{{File: "memory.max", Value: "1"}},
			Written: func(err error) { order, got = append(order, "slice"), err }}},
		CgroupWriting: func() { order = append(order, "own") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if pid > 0 {
		<-done
	}
	if strings.Join(order, " ") != "slice own" || got == nil || !strings.Contains(got.Error(), "outside") {
		t.Errorf("order %v, the slice's result %v", order, got)
	}
}
