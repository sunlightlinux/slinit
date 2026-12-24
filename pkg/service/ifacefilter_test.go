package service

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// The commands of a service are given the interface filter its start came
// to, also once a reload has replaced the record.
func TestIfaceFilterOfTheRun(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "x")
	var start, command process.ExecParams
	svc.Record().ApplyProcessAttrs(&start)
	run := &bpfiface.Filter{}
	start.IfaceFilterStarted(run)
	svc.Record().ApplyProcessAttrs(&command)
	if command.IfaceFilterRun != run {
		t.Errorf("a command got %p, want the start's %p", command.IfaceFilterRun, run)
	}
	nu := NewScriptedService(set, "x")
	nu.Record().CarryFilterState(svc.Record())
	var after process.ExecParams
	nu.Record().ApplyProcessAttrs(&after)
	if after.IfaceFilterRun != run {
		t.Error("the record of another type does not know the run's filter")
	}
}
