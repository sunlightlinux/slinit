package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSystemdDependencyMapping(t *testing.T) {
	tests := []struct {
		name                     string
		unit                     string
		depends, waits           []string
		after, before            []string
		partOf                   []string
		conflicts, onFailure     []string
		upholds                  []string
		reloadTo, reloadFrom     []string
		onSuccess                []string
		stopTo, stopFrom         []string
		asserts                  []string
		stopWhenUnneeded         bool
		noteContains, notWarnFor string
	}{
		{
			name:  "After= orders only",
			unit:  "[Unit]\nAfter=db.service\n",
			after: []string{"db"},
		},
		{
			name:   "Before= orders only",
			unit:   "[Unit]\nBefore=web.service\n",
			before: []string{"web"},
		},
		{
			// waits-for orders only while it holds; after: keeps the order
			// for a restart once the link broke.
			name:  "Wants= and After= on one service keep both",
			unit:  "[Unit]\nWants=db.service\nAfter=db.service cache.service\n",
			waits: []string{"db"},
			after: []string{"db", "cache"},
		},
		{
			name:    "BindsTo= is depends-on, and After= adds no second edge",
			unit:    "[Unit]\nBindsTo=dev.service\nAfter=dev.service\n",
			depends: []string{"dev"},
		},
		{
			name:    "BindTo= is the old spelling of BindsTo=",
			unit:    "[Unit]\nBindTo=dev.service\n",
			depends: []string{"dev"},
		},
		{
			name:    "RequiresOverridable= reads as Requires=",
			unit:    "[Unit]\nRequiresOverridable=db.service\n",
			depends: []string{"db"},
		},
		{
			name:    "RequisiteOverridable= reads as Requisite=",
			unit:    "[Unit]\nRequisiteOverridable=db.service\n",
			asserts: []string{"db"},
		},
		{
			name:  "a target in After= is dropped, the service kept",
			unit:  "[Unit]\nAfter=network.target db.service\n",
			after: []string{"db"},
		},
		{
			name:         "Conflicts= is conflicts, a target dropped",
			unit:         "[Unit]\nConflicts=tlp.service shutdown.target\n",
			conflicts:    []string{"tlp"},
			noteContains: "shutdown.target",
		},
		{
			name:         "OnFailure= is on-failure, emergency.target dropped",
			unit:         "[Unit]\nOnFailure=notify@x.service emergency.target\n",
			onFailure:    []string{"notify@x"},
			noteContains: "emergency.target",
		},
		{
			name:    "Upholds= is upholds",
			unit:    "[Unit]\nUpholds=keeper.service\n",
			upholds: []string{"keeper"},
		},
		{
			name: "reload propagation, the old names too, a target dropped",
			unit: "[Unit]\nPropagatesReloadTo=cache.service web.target\nPropagateReloadTo=cdn.service\n" +
				"ReloadPropagatedFrom=nginx.service\nPropagateReloadFrom=nginx.service\n",
			reloadTo:   []string{"cache", "cdn"},
			reloadFrom: []string{"nginx"},
		},
		{
			name:         "stop propagation, a target dropped",
			unit:         "[Unit]\nPropagatesStopTo=worker.service shutdown.target\nStopPropagatedFrom=db.service\n",
			stopTo:       []string{"worker"},
			stopFrom:     []string{"db"},
			noteContains: "shutdown.target",
		},
		{
			name:      "OnSuccess= is on-success, a target dropped",
			unit:      "[Unit]\nOnSuccess=next.service done.target\n",
			onSuccess: []string{"next"},
		},
		{
			name:         "PartOf= is part-of, a target in it dropped",
			unit:         "[Unit]\nPartOf=db.service graphical.target\nPartOf=db.service web.service\n",
			partOf:       []string{"db", "web"},
			noteContains: "graphical.target",
		},
		{
			name:             "StopWhenUnneeded=yes is stop-when-unneeded",
			unit:             "[Unit]\nStopWhenUnneeded=yes\n",
			stopWhenUnneeded: true,
			notWarnFor:       "StopWhenUnneeded",
		},
		{
			name:       "StopWhenUnneeded=no",
			unit:       "[Unit]\nStopWhenUnneeded=no\n",
			notWarnFor: "StopWhenUnneeded",
		},
		{
			name:       "OnFailureJobMode= is systemd-internal: no note",
			unit:       "[Unit]\nOnFailureJobMode=replace\n",
			notWarnFor: "OnFailureJobMode",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			desc, warns := convertWarns(t, tc.unit+"[Service]\nExecStart=/bin/true\n")
			eq := func(what string, got, want []string) {
				if len(got) == 0 && len(want) == 0 {
					return
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s = %q, want %q", what, got, want)
				}
			}
			eq("depends-on", desc.DependsOn, tc.depends)
			eq("waits-for", desc.WaitsFor, tc.waits)
			eq("after", desc.After, tc.after)
			eq("before", desc.Before, tc.before)
			eq("part-of", desc.PartOf, tc.partOf)
			eq("conflicts", desc.Conflicts, tc.conflicts)
			eq("on-failure", desc.OnFailure, tc.onFailure)
			eq("upholds", desc.Upholds, tc.upholds)
			eq("propagates-reload-to", desc.PropagatesReloadTo, tc.reloadTo)
			eq("reload-propagated-from", desc.ReloadPropagatedFrom, tc.reloadFrom)
			eq("on-success", desc.OnSuccess, tc.onSuccess)
			eq("propagates-stop-to", desc.PropagatesStopTo, tc.stopTo)
			eq("stop-propagated-from", desc.StopPropagatedFrom, tc.stopFrom)
			var asserts []string
			for _, p := range desc.Predicates {
				if strings.Contains(p.String(), "service-started") {
					asserts = append(asserts, p.Param)
				}
			}
			eq("assert-service-started", asserts, tc.asserts)
			if desc.StopWhenUnneeded != tc.stopWhenUnneeded {
				t.Errorf("stop-when-unneeded = %v, want %v", desc.StopWhenUnneeded, tc.stopWhenUnneeded)
			}
			all := ""
			for _, w := range warns {
				all += w.Level + ": " + w.Msg + "\n"
			}
			if tc.noteContains != "" && !strings.Contains(all, tc.noteContains) {
				t.Errorf("no warning containing %q in:\n%s", tc.noteContains, all)
			}
			if tc.notWarnFor != "" && strings.Contains(all, tc.notWarnFor) {
				t.Errorf("unexpected warning about %s:\n%s", tc.notWarnFor, all)
			}
		})
	}
}

// RefuseManualStart= and RefuseManualStop= were skipped as
// informational: the converted auditd could be stopped by hand.
func TestSystemdRefuseManualMapping(t *testing.T) {
	for _, tc := range []struct {
		unit        string
		start, stop bool
	}{
		{"[Unit]\nRefuseManualStart=yes\n", true, false},
		{"[Unit]\nRefuseManualStop=true\n", false, true},
		{"[Unit]\nRefuseManualStart=1\nRefuseManualStop=on\n", true, true},
		{"[Unit]\nRefuseManualStart=yes\nRefuseManualStart=no\n", false, false},
		{"[Unit]\nRefuseManualStop=no\n", false, false},
	} {
		p := filepath.Join(t.TempDir(), "x.service")
		if err := os.WriteFile(p, []byte(tc.unit+"[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		desc, err := SystemdUnitToServiceDescription(p, "x")
		if err != nil {
			t.Fatalf("%q: %v", tc.unit, err)
		}
		if desc.RefuseManualStart != tc.start || desc.RefuseManualStop != tc.stop {
			t.Errorf("%q: refuse-manual-start=%v refuse-manual-stop=%v, want %v %v",
				tc.unit, desc.RefuseManualStart, desc.RefuseManualStop, tc.start, tc.stop)
		}
	}
	_, warns := convertWarns(t, "[Unit]\nRefuseManualStop=yes\n[Service]\nExecStart=/bin/true\n")
	if !slices.ContainsFunc(warns, func(w SystemdWarning) bool {
		return w.Level == "NOTE" && strings.Contains(w.Msg, "--force stop")
	}) {
		t.Errorf("no note about slinitctl --force stop: %v", warns)
	}
}

// Wants=X with Before=X starts X after the unit: wants: and before:.
// Requires=X is the same, with X's stop stopping the unit. Without the
// Before=, or with After= too, nothing changes.
func TestSystemdPulledInBefore(t *testing.T) {
	for _, c := range []struct {
		unit                                         string
		wants, waitsFor, dependsOn, before, stopFrom []string
	}{
		{"Wants=r.service\nBefore=r.service o.service\n", []string{"r"}, nil, nil, []string{"r", "o"}, nil},
		{"Before=o.service r.service\nRequires=r.service\nWants=r.service w.service\n",
			[]string{"r"}, []string{"w"}, nil, []string{"o", "r"}, []string{"r"}},
		{"BindsTo=r.service\nBefore=r.service\n", []string{"r"}, nil, nil, []string{"r"}, []string{"r"}},
		{"Wants=r.service\nAfter=r.service\n", nil, []string{"r"}, nil, nil, nil},
		{"Wants=r.service\nBefore=o.service\n", nil, []string{"r"}, nil, []string{"o"}, nil},
		{"Requires=r.service\n", nil, nil, []string{"r"}, nil, nil},
	} {
		d, warns := convertWarns(t, "[Unit]\n"+c.unit+"[Service]\nExecStart=/bin/true\n")
		if !slices.Equal(d.Wants, c.wants) || !slices.Equal(d.WaitsFor, c.waitsFor) || !slices.Equal(d.DependsOn, c.dependsOn) ||
			!slices.Equal(d.Before, c.before) || !slices.Equal(d.StopPropagatedFrom, c.stopFrom) {
			t.Errorf("%q: wants %q waits-for %q depends-on %q before %q stop-propagated-from %q", c.unit,
				d.Wants, d.WaitsFor, d.DependsOn, d.Before, d.StopPropagatedFrom)
		}
		for _, w := range warns {
			if w.Level == "WARN" {
				t.Errorf("%q: %s", c.unit, w.Msg)
			}
		}
	}
}
