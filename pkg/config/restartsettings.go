package config

import (
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// applyRestartSettings gives a service that has a process the settings its
// restarts are timed and limited by.
func applyRestartSettings(s interface {
	SetRestartDelay(time.Duration)
	SetRestartBackoff(step, limit time.Duration)
	SetRestartSteps(int)
	SetRestartRandomizedDelay(time.Duration)
	SetRestartMaxDelay(time.Duration)
	SetRestartLimits(interval time.Duration, maxCount int)
}, desc *ServiceDescription) {
	s.SetRestartDelay(desc.RestartDelay)
	s.SetRestartBackoff(desc.RestartDelayStep, desc.RestartDelayCap)
	s.SetRestartSteps(desc.RestartSteps)
	s.SetRestartRandomizedDelay(desc.RestartRandomizedDelay)
	s.SetRestartMaxDelay(desc.RestartMaxDelay)
	s.SetRestartLimits(desc.RestartInterval, desc.RestartLimitCount)
}

func applyStabilitySettings(rec *service.ServiceRecord, desc *ServiceDescription) {
	if desc.Stability != nil {
		rec.SetStability(*desc.Stability, true)
	} else {
		rec.SetStability(0, false)
	}
	rec.SetRestartMaxConsecutive(desc.RestartMaxConsecutive)
}

// PlanRestarts is what these settings do with a run that fails at once,
// for up to n restarts (service.RestartPlan). Nothing is loaded.
func (desc *ServiceDescription) PlanRestarts(n int) service.RestartPlan {
	set := service.NewServiceSet(logging.New(logging.LevelError))
	s := service.NewProcessService(set, desc.Name)
	applyRestartSettings(s, desc)
	applyStabilitySettings(s.Record(), desc)
	tellsReady := desc.Type == service.TypeBGProcess || len(desc.ReadyCheckCommand) > 0 ||
		desc.ReadyNotifyFD >= 0 || desc.ReadyNotifyVar != "" || desc.ReadyNotifySD
	return s.PlanRestarts(n, !tellsReady)
}
