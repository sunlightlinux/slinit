package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A typo in a capability or securebit name used to drop the whole
// setting at load time without a word: the service ran without the
// ambient caps, the bounding set or the securebits its file declared.
func TestCapabilitySettingsRejectUnknownNames(t *testing.T) {
	for _, line := range []string{
		"capabilities = cap_net_bind_service cap_net_bind_servce",
		"capability-bounding-set = cap_chown,cap_nosuch",
		"securebits = noroot keep-capz",
	} {
		_, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+line+"\n"),
			"svc", "svc")
		if err == nil {
			t.Errorf("%q: parsed without error", line)
			continue
		}
		key := strings.Fields(line)[0]
		if !strings.Contains(err.Error(), key) {
			t.Errorf("%q: error does not name the setting: %v", line, err)
		}
	}
}

// += appends, as for every other list setting; it used to replace.
func TestCapabilitySettingsPlusEqualAppends(t *testing.T) {
	desc, err := Parse(strings.NewReader(`type = process
command = /bin/true
capabilities = cap_chown
capabilities += cap_net_bind_service
capability-bounding-set = cap_chown
capability-bounding-set += cap_kill
securebits = noroot
securebits += keep-caps
`), "svc", "svc")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(desc.Capabilities); len(got) != 2 {
		t.Errorf("capabilities = %q, want both entries", desc.Capabilities)
	}
	if got := strings.Fields(desc.CapabilityBoundingSet); len(got) != 2 {
		t.Errorf("capability-bounding-set = %q, want both entries", desc.CapabilityBoundingSet)
	}
	if got := strings.Fields(desc.Securebits); len(got) != 2 {
		t.Errorf("securebits = %q, want both entries", desc.Securebits)
	}
}

// Commas separate securebits too, as they do capabilities.
func TestSecurebitsAcceptsCommas(t *testing.T) {
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsecurebits = keep-caps,no-setuid-fixup\n"),
		"svc", "svc"); err != nil {
		t.Errorf("comma-separated securebits refused: %v", err)
	}
}

// capability-bounding-set = none asks for an empty bounding set. "none"
// used to be a load error, and an empty value is no set at all (the
// directive left out), so a service could not be stripped of every
// capability. The empty set and the absent directive must stay apart
// from the file to the runner flags: absent never drops, none always does.
func TestCapabilityBoundingSetNone(t *testing.T) {
	load := func(t *testing.T, lines string) process.ExecParams {
		t.Helper()
		dir := t.TempDir()
		writeNSServiceFile(t, dir, "svc", "type = process\ncommand = /bin/true\n"+lines)
		ss := service.NewServiceSet(&testServiceLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		svc, err := loader.LoadService("svc")
		if err != nil {
			t.Fatalf("%q: %v", lines, err)
		}
		var p process.ExecParams
		svc.Record().ApplyProcessAttrs(&p)
		return p
	}
	p := load(t, "capability-bounding-set = none\n")
	if !p.BoundingCapsNone || len(p.BoundingCaps) != 0 {
		t.Errorf("= none: BoundingCapsNone %v, BoundingCaps %v; want the empty set", p.BoundingCapsNone, p.BoundingCaps)
	}

	p = load(t, "")
	if p.BoundingCapsNone || p.BoundingCaps != nil {
		t.Errorf("absent: BoundingCapsNone %v, BoundingCaps %v; want no narrowing", p.BoundingCapsNone, p.BoundingCaps)
	}

	// += adds to the empty set: what is added is what is kept.
	p = load(t, "capability-bounding-set = none\ncapability-bounding-set += cap_kill\n")
	if p.BoundingCapsNone || len(p.BoundingCaps) != 1 {
		t.Errorf("none += cap_kill: BoundingCapsNone %v, BoundingCaps %v", p.BoundingCapsNone, p.BoundingCaps)
	}
	// A later = replaces, either way.
	p = load(t, "capability-bounding-set = cap_kill\ncapability-bounding-set = NONE\n")
	if !p.BoundingCapsNone || len(p.BoundingCaps) != 0 {
		t.Errorf("cap_kill then = NONE: BoundingCapsNone %v, BoundingCaps %v", p.BoundingCapsNone, p.BoundingCaps)
	}

	// none beside a name, or added to a list, says two things at once.
	for _, lines := range []string{
		"capability-bounding-set = none cap_kill\n",
		"capability-bounding-set = cap_kill\ncapability-bounding-set += none\n",
	} {
		if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+lines), "svc", "svc"); err == nil {
			t.Errorf("%q parsed; want an error", lines)
		} else if !strings.Contains(err.Error(), "capability-bounding-set") {
			t.Errorf("%q: error does not name the setting: %v", lines, err)
		}
	}
}
