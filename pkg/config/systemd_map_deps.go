package config

import "slices"

// [Unit] dependency directives the loader classifies through the
// registry: the ones with a slinit mapping are bespoke cases in
// applyUnitKey (Requires=, Wants=, After=, Before=, BindsTo=, ...),
// because they feed the dependency lists rather than one setting.

func sdRegisterDeps() {
	gaps := map[string]sdGap{
		"JoinsNamespaceOf": {confine: true, why: "the service gets namespaces of its own, " +
			"not those of that unit (see the namespace-* settings)"},
	}
	for k, g := range gaps {
		sdUnitNoEquivalent[k] = g
	}
	// part-of: a stop or restart of the named service reaches this one,
	// which neither starts with it nor is ordered by it. A target is
	// dropped, as for After=: slinit has no targets to stop.
	registerUnit("PartOf", sdRule{custom: func(cfg *SystemdConfig, key, val string) []SystemdWarning {
		deps, targets, self := splitUnitRefs(val, cfg.svcName)
		for _, d := range deps {
			if !slices.Contains(cfg.partOf, d) {
				cfg.partOf = append(cfg.partOf, d)
			}
		}
		return noteDroppedTargets(key, targets, self)
	}})

	// Same meaning, same values: the service stops once nothing that
	// depends on it needs it any more.
	registerUnit("StopWhenUnneeded", sdRule{key: "stop-when-unneeded", conv: lcBool})

	// Same meaning: a start (stop) asked for by hand is refused, one that
	// comes through a dependency is not. They were skipped as
	// informational, and auditd could be stopped with slinitctl stop.
	refuse := func(note string) func(string) (string, []SystemdWarning, error) {
		return func(v string) (string, []SystemdWarning, error) {
			on, err := systemdBool(v)
			if err != nil {
				return "", nil, err
			}
			if !on {
				return "no", nil, nil
			}
			var warns []SystemdWarning
			if note != "" {
				warns = []SystemdWarning{{"NOTE", note}}
			}
			return "yes", warns, nil
		}
	}
	registerUnit("RefuseManualStart", sdRule{key: "refuse-manual-start", conv: refuse("")})
	registerUnit("RefuseManualStop", sdRule{key: "refuse-manual-stop", conv: refuse("RefuseManualStop= → refuse-manual-stop; " +
		"slinitctl --force stop still stops the service, where systemd refuses every stop asked for by hand")})

	for k, why := range map[string]string{
		"OnFailureJobMode": "a job mode for OnFailure=; slinit has no job queue",
		"OnSuccessJobMode": "a job mode for OnSuccess=; slinit has no job queue",
		"OnFailureIsolate": "obsolete; systemd reads it as OnFailureJobMode=isolate",
	} {
		sdUnitIgnored[k] = why
	}
}
