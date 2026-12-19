package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// warnIgnoredOnType reports the settings of a scripted or bgprocess service
// that only a type = process one acts on (updateTypeSpecificFields gives the
// others none of them). A health check or a hook that never ran looked the
// same as one that did. Nothing is confined by any of these, so the service
// still loads.
func warnIgnoredOnType(name string, desc *ServiceDescription) {
	if OnIgnoredSetting == nil || (desc.Type != service.TypeScripted && desc.Type != service.TypeBGProcess) {
		return
	}
	ignored := func(setting, value string) {
		if value != "" {
			OnIgnoredSetting(name, setting, value,
				fmt.Sprintf("it works for type = process only (type = %s)", desc.Type))
		}
	}
	yes := func(on bool) string {
		if on {
			return "yes"
		}
		return ""
	}
	cmd := func(argv []string) string { return strings.Join(argv, " ") }

	ignored("env-dir", desc.EnvDir)
	ignored("env-generator", desc.EnvGenerator)
	if desc.StartDelay > 0 {
		ignored("start-delay", desc.StartDelay.String())
	}
	ignored("start-when-idle", yes(desc.StartWhenIdle))
	ignored("ready-check-command", cmd(desc.ReadyCheckCommand))
	ignored("pre-stop-hook", cmd(desc.PreStopHook))
	signals := make([]string, 0, len(desc.ControlCommands))
	for sig := range desc.ControlCommands {
		signals = append(signals, sig)
	}
	sort.Strings(signals)
	for _, sig := range signals {
		ignored("control-command-"+sig, cmd(desc.ControlCommands[sig]))
	}
	ignored("healthcheck-command", cmd(desc.HealthCheckCommand))
	ignored("cron-command", cmd(desc.CronCommand))
	ignored("vtty", yes(desc.VTTYEnabled))
	ignored("stderr-logfile", desc.StderrLogFile)
	ignored("output-logger", cmd(desc.OutputLogger))
	ignored("error-logger", cmd(desc.ErrorLogger))
	if desc.Type == service.TypeScripted && desc.ExitType == service.ExitTypeCgroup {
		ignored("exit-type", "cgroup")
	}
}
