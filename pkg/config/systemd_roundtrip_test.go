package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// The converter's own tests compare emitted text against expected
// strings, which is why `no-new-privs = yes` shipped: the expectation
// was written from the same misunderstanding as the code, so the two
// agreed and the parser was never asked. These tests feed the output to
// the real parser instead. Anything the converter can emit must be
// something slinit can load, and that is a contract a string comparison
// cannot check.

// parseEmitted runs a unit through the converter and then through the
// production parser, returning the description the loader would get.
func parseEmitted(t *testing.T, unit string) *ServiceDescription {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "probe.service")
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		t.Fatalf("write unit: %v", err)
	}
	cfg, _, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	desc, err := Parse(bytes.NewReader(buf.Bytes()), "probe", path)
	if err != nil {
		t.Fatalf("emitted file does not parse: %v\n--- emitted ---\n%s", err, buf.String())
	}
	return desc
}

func TestSystemdEmittedFileParses(t *testing.T) {
	// Every directive the converter can emit, in one unit. A rejection
	// here means the converter produces files slinit refuses to load.
	unit := `[Unit]
Description=Probe daemon
After=network.target
Requires=dbus.service

[Service]
Type=simple
ExecStart=/usr/bin/probe --foreground
ExecStop=/usr/bin/probe --stop
ExecStartPre=/usr/bin/probe --check
User=probe
Group=probe
WorkingDirectory=/var/lib/probe
RootDirectory=/srv/probe
EnvironmentFile=/etc/default/probe
PIDFile=/run/probe.pid
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
NoNewPrivileges=yes
UMask=0027
KillSignal=SIGQUIT
LimitNOFILE=8192
LimitCORE=0
OOMScoreAdjust=-100
Nice=5
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=read-only
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ProtectClock=yes
RestrictRealtime=yes
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictAddressFamilies=AF_INET AF_UNIX
SystemCallFilter=@system-service
`
	desc := parseEmitted(t, unit)

	if len(desc.Command) == 0 {
		t.Error("command did not survive the round trip")
	}
	// Description= is a directive, not decoration: it was emitted as a
	// comment, so it survived in the file and never reached the service.
	if desc.Description != "Probe daemon" {
		t.Errorf("description = %q, want %q", desc.Description, "Probe daemon")
	}
	// User= plus Group= collapse into one run-as value.
	if desc.RunAs != "probe:probe" {
		t.Errorf("run-as = %q, want probe:probe", desc.RunAs)
	}
}

// NoNewPrivileges is the specific regression: it was emitted as a
// standalone setting, which the parser rejects as unknown, so every
// converted unit that hardened itself this way was unloadable.
func TestSystemdNoNewPrivilegesIsAnOption(t *testing.T) {
	desc := parseEmitted(t, `[Service]
ExecStart=/bin/true
NoNewPrivileges=yes
`)
	if !desc.NoNewPrivs {
		t.Error("NoNewPrivileges=yes did not reach the description; it must be emitted as `options = no-new-privs`, not a setting of its own")
	}
}

// The hardening switches slinit implements as systemd equivalents should
// be translated, not deferred to the operator with a note.
func TestSystemdHardeningIsTranslated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "h.service")
	os.WriteFile(path, []byte(`[Service]
ExecStart=/bin/true
PrivateTmp=yes
ProtectSystem=full
ProtectHome=tmpfs
SystemCallFilter=@system-service
`), 0o644)
	cfg, warns, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	out := buf.String()
	for _, want := range []string{
		"private-tmp = yes",
		"protect-system = full",
		"protect-home = tmpfs",
		"system-call-filter = @system-service",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in emitted file:\n%s", want, out)
		}
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "check slinit-supports") {
			t.Errorf("directive deferred to the operator though slinit implements it: %s", w.Msg)
		}
	}
	if _, err := Parse(bytes.NewReader(buf.Bytes()), "h", path); err != nil {
		t.Fatalf("hardening output does not parse: %v\n%s", err, out)
	}
}

// The rest of the seccomp family, which used to be dropped: three with a
// "no slinit equivalent" note although slinit has each, three with a
// "not recognised" warning. A unit that asked for them ran without them.
func TestSystemdSeccompFamilyIsTranslated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.service")
	os.WriteFile(path, []byte(`[Service]
ExecStart=/bin/true
RestrictSUIDSGID=yes
ProtectKernelLogs=true
ProtectHostname=yes
SystemCallArchitectures=native
SystemCallErrorNumber=EAFNOSUPPORT
SystemCallLog=@privileged
IOUringFilter=~socket,connect
`), 0o644)
	cfg, warns, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	out := buf.String()
	for _, want := range []string{
		"restrict-suidsgid = yes",
		"protect-kernel-logs = yes",
		"protect-hostname = yes",
		"system-call-architectures = native",
		"system-call-error-number = EAFNOSUPPORT",
		"system-call-log = @privileged",
		"io-uring-filter = ~socket,connect",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in emitted file:\n%s", want, out)
		}
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "no slinit equivalent") || strings.Contains(w.Msg, "not recognised") {
			t.Errorf("dropped a directive slinit implements: %s", w.Msg)
		}
	}
	desc, err := Parse(bytes.NewReader(buf.Bytes()), "s", path)
	if err != nil {
		t.Fatalf("output does not parse: %v\n%s", err, out)
	}
	if !desc.RestrictSUIDSGID || len(desc.IOUringFilter) != 1 || desc.SystemCallErrorNumber != "EAFNOSUPPORT" {
		t.Errorf("description lost settings: suid=%v io_uring=%q errno=%q",
			desc.RestrictSUIDSGID, desc.IOUringFilter, desc.SystemCallErrorNumber)
	}

	// systemd's ProtectHostname=private has no slinit counterpart.
	// Left out, the service could set the host's hostname; it becomes
	// protect-hostname = yes, which is stricter, and says so.
	os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\nProtectHostname=private\n"), 0o644)
	cfg, warns, _ = ConvertSystemdUnit(path)
	buf.Reset()
	EmitSlinitFile(&buf, cfg)
	if !strings.Contains(buf.String(), "protect-hostname = yes") {
		t.Errorf("ProtectHostname=private not made protect-hostname = yes:\n%s", buf.String())
	}
	if len(warns) == 0 {
		t.Error("ProtectHostname=private must warn")
	}
}

// A deny-list of address families and a list of namespace types were
// dropped with a warning, so the service ran with no restriction at all.
// The deny-list becomes the allow-list of every other family; the
// namespace list became "refuse every type" with a WARN, and is the list
// since 4.15.0 (TestSystemdRestrictNamespacesList).
func TestSystemdDenyListsAreKept(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
RestrictAddressFamilies=~AF_PACKET AF_NETLINK
RestrictNamespaces=net ipc
`)
	if !desc.RestrictAFEnabled {
		t.Fatal("RestrictAddressFamilies=~ dropped")
	}
	allowed := map[string]bool{}
	for _, f := range desc.RestrictAddressFamilies {
		allowed[f] = true
	}
	if allowed["17"] || allowed["16"] || !allowed["1"] || !allowed["2"] || !allowed["10"] {
		t.Errorf("~AF_PACKET AF_NETLINK became %v; want every family but 16 and 17", desc.RestrictAddressFamilies)
	}
	if !desc.RestrictNamespaces {
		t.Error("RestrictNamespaces=net ipc dropped")
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "RestrictNamespaces") {
			t.Errorf("RestrictNamespaces=net ipc: %s %s", w.Level, w.Msg)
		}
	}
}

// RestrictNamespaces= with a list of types becomes restrict-namespaces
// with that list, folded across its lines as systemd's
// config_parse_namespace_flags folds them. It used to become "yes",
// refusing every type, with a WARN: stricter than the unit, and enough to
// break a service that needs the one type it lists.
func TestSystemdRestrictNamespacesList(t *testing.T) {
	for lines, want := range map[string]string{
		"RestrictNamespaces=net ipc":                                    "restrict-namespaces = ipc net",
		"RestrictNamespaces=~user mnt":                                  "restrict-namespaces = cgroup ipc net pid uts time",
		"RestrictNamespaces=cgroup ipc\nRestrictNamespaces=cgroup net":  "restrict-namespaces = cgroup ipc net",
		"RestrictNamespaces=cgroup ipc\nRestrictNamespaces=~cgroup net": "restrict-namespaces = ipc",
		"RestrictNamespaces=yes":                                        "restrict-namespaces = yes",
		"RestrictNamespaces=net\nRestrictNamespaces=yes":                "restrict-namespaces = yes",
		"RestrictNamespaces=yes\nRestrictNamespaces=net":                "restrict-namespaces = net",
		"RestrictNamespaces=net\nRestrictNamespaces=":                   "restrict-namespaces = no",
		"RestrictNamespaces=no":                                         "restrict-namespaces = no",
		"RestrictNamespaces=~":                                          "restrict-namespaces = no",
		"RestrictNamespaces=cgroup ipc net mnt pid user uts time":       "restrict-namespaces = no",
		"RestrictNamespaces=~net\nRestrictNamespaces=net":               "restrict-namespaces = no",
	} {
		path := filepath.Join(t.TempDir(), "u.service")
		os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\n"+lines+"\n"), 0o644)
		cfg, warns, err := ConvertSystemdUnit(path)
		if err != nil {
			t.Errorf("%q: %v", lines, err)
			continue
		}
		var buf bytes.Buffer
		EmitSlinitFile(&buf, cfg)
		var got []string
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.HasPrefix(l, "restrict-namespaces") {
				got = append(got, l)
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%q: %q; want %q", lines, got, want)
		}
		for _, w := range warns {
			if strings.Contains(w.Msg, "RestrictNamespaces") {
				t.Errorf("%q: %s %s", lines, w.Level, w.Msg)
			}
		}
		if _, err := SystemdUnitToServiceDescription(path, "u"); err != nil {
			t.Errorf("%q: does not load: %v", lines, err)
		}
	}
	// A type systemd does not know: systemd ignores the line; slinit
	// refuses every type, as it did with any list, and says so.
	path := filepath.Join(t.TempDir(), "u.service")
	os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\nRestrictNamespaces=net bogus\n"), 0o644)
	cfg, warns, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	if !strings.Contains(buf.String(), "restrict-namespaces = yes\n") || !strings.Contains(fmt.Sprint(warns), "bogus") {
		t.Errorf("RestrictNamespaces=net bogus: %v\n%s", warns, buf.String())
	}
}

// RestrictAddressFamilies= folds its assignments as systemd's
// parse_address_families does: a later line of the other kind takes
// families away, an empty one resets, none allows nothing.
func TestSystemdAddressFamiliesFold(t *testing.T) {
	for _, c := range []struct {
		unit string
		want string // "" = directive not in force
	}{
		{"RestrictAddressFamilies=AF_UNIX AF_INET\nRestrictAddressFamilies=~AF_INET", "AF_UNIX"},
		{"RestrictAddressFamilies=AF_UNIX\nRestrictAddressFamilies=AF_INET6", "AF_UNIX AF_INET6"},
		{"RestrictAddressFamilies=AF_UNIX\nRestrictAddressFamilies=", ""},
		{"RestrictAddressFamilies=none", "-"},
	} {
		desc, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+c.unit+"\n")
		got := strings.Join(desc.RestrictAddressFamilies, " ")
		switch {
		case c.want == "" && desc.RestrictAFEnabled:
			t.Errorf("%q: restriction in force (%q); want none", c.unit, got)
		case c.want == "-" && (!desc.RestrictAFEnabled || got != ""):
			t.Errorf("%q: enabled=%v families %q; want an empty allow-list", c.unit, desc.RestrictAFEnabled, got)
		case c.want != "" && c.want != "-" && got != c.want:
			t.Errorf("%q: families %q; want %q", c.unit, got, c.want)
		}
	}
	// An allow-list goes on without a name nobody knows, and says so.
	desc, warns := loadSystemdDirect(t, "[Service]\nExecStart=/bin/true\nRestrictAddressFamilies=AF_FOO AF_UNIX\n")
	if got := strings.Join(desc.RestrictAddressFamilies, " "); got != "AF_UNIX" || !strings.Contains(strings.Join(warns, "\n"), "AF_FOO is no address family") {
		t.Errorf("AF_FOO AF_UNIX: families %q, warnings %q; want AF_UNIX and a warning", got, warns)
	}
	// Nothing known is left: an allow-list of nothing, as in systemd.
	desc, _ = loadSystemdDirect(t, "[Service]\nExecStart=/bin/true\nRestrictAddressFamilies=AF_FOO\n")
	if !desc.RestrictAFEnabled || len(desc.RestrictAddressFamilies) != 0 {
		t.Errorf("AF_FOO: enabled=%v families %q; want an empty allow-list", desc.RestrictAFEnabled, desc.RestrictAddressFamilies)
	}
	// A deny-list naming a family slinit does not know cannot be
	// inverted: the unit is refused.
	path := filepath.Join(t.TempDir(), "u.service")
	os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\nRestrictAddressFamilies=~AF_BOGUS\n"), 0o644)
	if _, _, err := ConvertSystemdUnit(path); err == nil {
		t.Error("~AF_BOGUS converted; want an error")
	}
}

// An empty CapabilityBoundingSet= (systemd: drop every capability) used to
// refuse the unit, since slinit's capability-bounding-set had no way to
// say "none"; it is capability-bounding-set = none now. A later
// assignment after the empty one adds to the empty set, as in systemd.
// PrivateDevices=yes is private-devices (since 4.1).
func TestSystemdUnexpressibleConfinementRefused(t *testing.T) {
	for line, want := range map[string]string{
		"CapabilityBoundingSet=":                                   "capability-bounding-set = none\n",
		"CapabilityBoundingSet=~CAP_CHOWN\nCapabilityBoundingSet=": "capability-bounding-set = none\n",
		"CapabilityBoundingSet=\nCapabilityBoundingSet=CAP_KILL":   "capability-bounding-set = cap_kill\n",
	} {
		path := filepath.Join(t.TempDir(), "u.service")
		os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\n"+line+"\n"), 0o644)
		cfg, _, err := ConvertSystemdUnit(path)
		if err != nil {
			t.Errorf("%q: %v", line, err)
			continue
		}
		var buf bytes.Buffer
		EmitSlinitFile(&buf, cfg)
		if !strings.Contains(buf.String(), want) {
			t.Errorf("%q: no %q in\n%s", line, strings.TrimSpace(want), buf.String())
		}
		if _, err := SystemdUnitToServiceDescription(path, "u"); err != nil {
			t.Errorf("%q: does not load: %v", line, err)
		}
	}
	if desc, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\nPrivateDevices=yes\n"); desc == nil {
		t.Error("PrivateDevices=yes refused")
	} else if !desc.PrivateDevices || strings.Count(fmt.Sprint(warns), "PrivateDevices") != 1 {
		t.Errorf("PrivateDevices=yes: private-devices %v, warnings %v", desc.PrivateDevices, warns)
	}
	// PrivateDevices=no asks for nothing.
	if desc, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\nPrivateDevices=yes\nPrivateDevices=no\n"); desc == nil || desc.PrivateDevices {
		t.Error("PrivateDevices=no after yes: not reset")
	}
}

// After=network.target is in nearly every unit a distribution ships. If
// it becomes a dependency on a service named "network", the unit fails
// to load anywhere that service does not exist — which is most places
// that are not running systemd. The reference is dropped and noted.
func TestSystemdTargetDepsAreDroppedNotInvented(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.service")
	os.WriteFile(path, []byte(`[Unit]
After=network.target sysinit.target real-dep.service
Requires=basic.target another.service
[Service]
ExecStart=/bin/true
`), 0o644)
	cfg, warns, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range append(append(cfg.waitsFor, cfg.depends...), cfg.after...) {
		switch d {
		case "network", "sysinit", "basic":
			t.Errorf("target %q was turned into a service dependency", d)
		}
	}
	// Real unit references must still come through: After= as after:.
	var sawReal, sawAnother bool
	for _, d := range cfg.after {
		if d == "real-dep" {
			sawReal = true
		}
	}
	for _, d := range cfg.depends {
		if d == "another" {
			sawAnother = true
		}
	}
	if !sawReal || !sawAnother {
		t.Errorf("real unit deps lost: after=%v depends=%v", cfg.after, cfg.depends)
	}
	var noted int
	for _, w := range warns {
		if strings.Contains(w.Msg, "dropped") {
			noted++
		}
	}
	if noted < 2 {
		t.Errorf("dropped targets must be reported, got %d notes", noted)
	}
}

// convertWarns is parseEmitted that also returns the conversion notes.
func convertWarns(t *testing.T, unit string) (*ServiceDescription, []SystemdWarning) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "probe.service")
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, warns, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	desc, err := Parse(bytes.NewReader(buf.Bytes()), "probe", path)
	if err != nil {
		t.Fatalf("emitted file does not parse: %v\n--- emitted ---\n%s", err, buf.String())
	}
	return desc, warns
}

// These hardening directives have slinit equivalents but were dropped
// with a note, so a unit loaded directly ran without the confinement it
// declared: no read-only paths, no hidden paths, the host's network.
func TestSystemdSandboxPathsAreTranslated(t *testing.T) {
	there := t.TempDir()
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
ReadOnlyPaths=/etc -`+there+` -/nonexistent/ro
ReadWritePaths=-/nonexistent/rw /var/lib/probe
InaccessiblePaths=-/nonexistent/hidden /boot
ProtectProc=invisible
ProcSubset=pid
BindReadOnlyPaths=/etc/hosts:/run/hosts -/nonexistent/src:/x /usr:/opt/usr:rbind
TemporaryFileSystem=/var/cache:ro
PrivateNetwork=yes
`)
	check := func(name string, got, want []string) {
		t.Helper()
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s = %q; want %q", name, got, want)
		}
	}
	check("read-only-paths", desc.ReadOnlyPaths, []string{"/etc", "-" + there, "-/nonexistent/ro"})
	check("read-write-paths", desc.ReadWritePaths, []string{"-/nonexistent/rw", "/var/lib/probe"})
	check("inaccessible-paths", desc.InaccessiblePaths, []string{"/nonexistent/hidden", "/boot"})
	check("bind-read-only-paths", desc.BindReadOnlyPaths, []string{"/etc/hosts:/run/hosts", "-/nonexistent/src:/x", "/usr:/opt/usr"})
	check("temporary-filesystem", desc.TemporaryFileSystem, []string{"/var/cache:ro,mode=0755"})
	if desc.ProtectProc != "invisible" || desc.ProcSubset != "pid" {
		t.Errorf("protect-proc %q, proc-subset %q; want invisible, pid", desc.ProtectProc, desc.ProcSubset)
	}
	if !desc.NamespaceNet {
		t.Error("PrivateNetwork=yes did not give the service a network namespace")
	}
	for _, w := range warns {
		if w.Level == "WARN" {
			t.Errorf("unexpected warning: %s", w.Msg)
		}
		// slinit-runner brings the namespace's lo up, as systemd does;
		// the converter used to note that slinit left it down.
		if strings.Contains(w.Msg, "PrivateNetwork") {
			t.Errorf("PrivateNetwork=yes: %s %s", w.Level, w.Msg)
		}
	}
}

// CapabilityBoundingSet= and AmbientCapabilities= fold their assignments
// as systemd's parse_capability_set does: ~ removes from the full set.
func TestSystemdCapabilitiesAreTranslated(t *testing.T) {
	desc, _ := convertWarns(t, `[Service]
ExecStart=/bin/true
CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_CHOWN
CapabilityBoundingSet=CAP_SETUID
AmbientCapabilities=CAP_NET_BIND_SERVICE
`)
	if got := desc.CapabilityBoundingSet; got != "cap_chown cap_setuid cap_net_bind_service" {
		t.Errorf("capability-bounding-set = %q", got)
	}
	if got := desc.Capabilities; got != "cap_net_bind_service" {
		t.Errorf("capabilities = %q", got)
	}

	desc, _ = convertWarns(t, `[Service]
ExecStart=/bin/true
CapabilityBoundingSet=~CAP_SYS_ADMIN CAP_SYS_MODULE
`)
	kept := desc.CapabilityBoundingSet
	if strings.Contains(kept, "cap_sys_admin") || strings.Contains(kept, "cap_sys_module") ||
		!strings.Contains(kept, "cap_chown") || len(strings.Fields(kept)) != 39 {
		t.Errorf("~CAP_SYS_ADMIN CAP_SYS_MODULE kept %q; want every other capability", kept)
	}
}

// The forms slinit cannot express stay unmapped, and say so.
func TestSystemdUnmappableSandboxFormsWarn(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
ReadOnlyPaths=+/etc /var/%r
BindReadOnlyPaths=/usr:/opt/usr:norbind
ProtectProc=bogus
`)
	if len(desc.ReadOnlyPaths) != 0 || len(desc.BindReadOnlyPaths) != 0 ||
		desc.ProtectProc != "" {
		t.Errorf("an unmappable form was emitted: %+v", desc)
	}
	var n int
	for _, w := range warns {
		if w.Level == "WARN" {
			n++
		}
	}
	// %r is warned about twice: as a specifier left unexpanded, and as
	// a path slinit cannot take.
	if n != 5 {
		t.Errorf("got %d WARNs, want 5 (+path, %%r twice, norbind, bogus protect-proc): %v", n, warns)
	}
}

// ExecStart=@path argv0 args runs path with argv0 as argv[0]. Stripping
// the @ alone left argv0 in the command, so it became argv[1] and every
// argument moved one place.
func TestSystemdExecArgv0Prefix(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=@/usr/sbin/daemon "my daemon" --flag x
ExecStartPre=@/bin/prep prep-name -v
`)
	if got := strings.Join(desc.Command, "|"); got != "/usr/sbin/daemon|--flag|x" {
		t.Errorf("command = %q; want /usr/sbin/daemon|--flag|x", got)
	}
	if desc.Argv0 != "my daemon" {
		t.Errorf("argv0 = %q; want %q", desc.Argv0, "my daemon")
	}
	if got := strings.Join(desc.PreStartCommand, "|"); got != "/bin/prep|-v" {
		t.Errorf("pre-start-command = %q; want /bin/prep|-v", got)
	}
	warned := false
	for _, w := range warns {
		if w.Level == "WARN" && strings.Contains(w.Msg, "prep-name") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("the dropped argv0 of ExecStartPre= was not a WARN: %v", warns)
	}
}

// A scripted service takes no command-argv0, so a oneshot's @ argv[0]
// is dropped with a warning rather than silently.
func TestSystemdExecArgv0PrefixOneshot(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=@/bin/job job-name -x
Type=oneshot
`)
	if got := strings.Join(desc.Command, "|"); got != "/bin/job|-x" {
		t.Errorf("command = %q; want /bin/job|-x", got)
	}
	for _, w := range warns {
		if w.Level == "WARN" && strings.Contains(w.Msg, "job-name") {
			return
		}
	}
	t.Errorf("the dropped argv0 of a oneshot was not a WARN: %v", warns)
}

// command-argv0 is written as the rest of its line, trimmed and
// unquoted, and the argv[0] an @ gives is C-unescaped first: a "\n" in
// it ended the line, and what followed became a setting of its own
// (here run-as). An argv[0] that cannot be written so that it reads back
// the same is dropped with a WARN; with ":" its $ stay literal.
func TestSystemdExecArgv0Unwritable(t *testing.T) {
	for _, c := range []struct{ line, why string }{
		{`@/bin/sleep "x\nrun-as = nobody" 10`, "control character"},
		{`@/bin/sleep "x\rrun-as = nobody" 10`, "control character"},
		{`@/bin/sleep "x\x01y" 10`, "control character"},
		{`@/bin/sleep "  spaced  " 10`, "blank"},
		{`@/bin/sleep "" 10`, "empty"},
	} {
		unit := "[Service]\nExecStart=" + c.line + "\n"
		desc, warns := convertWarns(t, unit)
		if desc.RunAs != "" || desc.Argv0 != "" {
			t.Errorf("%s: run-as = %q, command-argv0 = %q; want both unset", c.line, desc.RunAs, desc.Argv0)
		}
		if got := strings.Join(desc.Command, "|"); got != "/bin/sleep|10" {
			t.Errorf("%s: command = %q; want /bin/sleep|10", c.line, got)
		}
		warned := false
		for _, w := range warns {
			warned = warned || w.Level == "WARN" && strings.Contains(w.Msg, "argv[0]") && strings.Contains(w.Msg, c.why)
		}
		if !warned {
			t.Errorf("%s: no WARN naming the %s: %v", c.line, c.why, warns)
		}
	}

	t.Setenv("SLINIT_ARGV0_PROBE", "expanded")
	desc, _ := convertWarns(t, "[Service]\nExecStart=:@/bin/sleep \"a$SLINIT_ARGV0_PROBE $$\" 10\n")
	if desc.Argv0 != "a$SLINIT_ARGV0_PROBE $$" {
		t.Errorf(`":@": command-argv0 = %q; want it literal, "a$SLINIT_ARGV0_PROBE $$"`, desc.Argv0)
	}
}

// systemd expands no variable in a path: "$" is a character of it. slinit's
// own settings do expand, so the path was another one, or empty.
func TestSystemdPathsKeepDollars(t *testing.T) {
	t.Setenv("PATHPROBE", "expanded")
	desc, _ := convertWarns(t, `[Service]
ExecStart=/bin/true
PIDFile=/run/$PATHPROBE.pid
WorkingDirectory=/srv/$PATHPROBE/$$
RootDirectory=/jail/${PATHPROBE}
EnvironmentFile=/etc/$PATHPROBE
EnvironmentFile=-/etc/b$PATHPROBE
RuntimeDirectory=r$PATHPROBE r2
StateDirectory=s$1
CacheDirectory=c$PATHPROBE
LogsDirectory=l$PATHPROBE
ConfigurationDirectory=e$PATHPROBE
`)
	got := append([]string{desc.PIDFile, desc.WorkingDir, desc.Chroot}, desc.EnvFiles...)
	for _, d := range [][]string{desc.RuntimeDirs, desc.StateDirs, desc.CacheDirs, desc.LogsDirs, desc.ConfigDirs} {
		got = append(got, d...)
	}
	want := []string{"/run/$PATHPROBE.pid", "/srv/$PATHPROBE/$$", "/jail/${PATHPROBE}", "/etc/$PATHPROBE", "-/etc/b$PATHPROBE",
		"r$PATHPROBE", "r2", "s$1", "c$PATHPROBE", "l$PATHPROBE", "e$PATHPROBE"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// RuntimeDirectory= and its siblings add up, and an empty one resets them
// (config_parse_exec_directories). The last line won, and an empty one, as
// in a drop-in, made a unit slinit could not load.
func TestSystemdDirectoriesAddUp(t *testing.T) {
	for _, c := range []struct {
		lines string
		want  []string
	}{
		{"StateDirectory=a b\nStateDirectory=c\n", []string{"a", "b", "c"}},
		{"StateDirectory=a\nStateDirectory=\nStateDirectory=c\n", []string{"c"}},
		{"StateDirectory=a\nStateDirectory=\n", nil},
		{"StateDirectory=\n", nil},
		// Quotes group words; a word of nothing is an error that ends
		// the line, not a reset.
		{"StateDirectory=\"a\" \"b\" 'c'\n", []string{"a", "b", "c"}},
		{"StateDirectory=a\nStateDirectory=\"\"\n", []string{"a"}},
		{"StateDirectory=a \"\" b\n", []string{"a"}},
		{"StateDirectory=a b a\nStateDirectory=b c\n", []string{"a", "b", "c"}},
		{"StateDirectory=/abs ../up \"two words\" ok\n", []string{"ok"}},
	} {
		desc, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+c.lines)
		if !slices.Equal(desc.StateDirs, c.want) {
			t.Errorf("%q: %q, want %q", c.lines, desc.StateDirs, c.want)
		}
	}
}

// A relative PIDFile= is below /run (config_parse_pid_file); slinit's
// pid-file would be below its own working directory, "/" for PID 1.
func TestSystemdRelativePIDFile(t *testing.T) {
	desc, _ := convertWarns(t, "[Service]\nType=forking\nExecStart=/bin/true\nPIDFile=d/x.pid\n")
	if desc.PIDFile != "/run/d/x.pid" {
		t.Errorf("pid-file = %q, want /run/d/x.pid", desc.PIDFile)
	}
	p := filepath.Join(t.TempDir(), "probe.service")
	if err := os.WriteFile(p, []byte("[Service]\nType=forking\nExecStart=/bin/true\nPIDFile=x.pid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	desc, err := SystemdUnitToServiceDescriptionFor(&ManagerScope{User: true, RuntimeDir: "/run/user/7"}, p, "probe")
	if err != nil {
		t.Fatal(err)
	}
	if desc.PIDFile != "/run/user/7/x.pid" {
		t.Errorf("user instance: pid-file = %q, want /run/user/7/x.pid", desc.PIDFile)
	}
	desc, err = SystemdUnitToServiceDescriptionFor(&ManagerScope{User: true}, p, "probe")
	if err != nil {
		t.Fatal(err)
	}
	if desc.PIDFile != "" {
		t.Errorf("user instance without a runtime directory: pid-file = %q, want none", desc.PIDFile)
	}
	for _, bad := range []string{"../q.pid", "a/../q.pid", "/run/../q.pid"} {
		desc, _ := convertWarns(t, "[Service]\nType=forking\nExecStart=/bin/true\nPIDFile=/run/good.pid\nPIDFile="+bad+"\n")
		if desc.PIDFile != "/run/good.pid" {
			t.Errorf("PIDFile=%s: pid-file = %q, want the earlier one", bad, desc.PIDFile)
		}
	}
}

// systemd expands %-specifiers in Exec lines and paths. They passed
// through literally, so a service ran with "%t/%N.sock" as an argument,
// and nothing said so.
func TestSystemdSpecifiersExpanded(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/usr/bin/d --sock %t/%N.sock --unit %n --name %p%i --state %S/%N --pct 100%% --slice %r
PIDFile=%t/%N.pid
WorkingDirectory=%S/%p
ReadWritePaths=%L/%N %C/%N %E/%N
`)
	want := "/usr/bin/d|--sock|/run/probe.sock|--unit|probe.service|--name|probe|--state|/var/lib/probe|--pct|100%|--slice|%r"
	if got := strings.Join(desc.Command, "|"); got != want {
		t.Errorf("command = %q;\nwant %q", got, want)
	}
	if desc.PIDFile != "/run/probe.pid" {
		t.Errorf("pid-file = %q", desc.PIDFile)
	}
	if desc.WorkingDir != "/var/lib/probe" {
		t.Errorf("working-dir = %q", desc.WorkingDir)
	}
	if got := strings.Join(desc.ReadWritePaths, " "); got != "/var/log/probe /var/cache/probe /etc/probe" {
		t.Errorf("read-write-paths = %q", got)
	}
	for _, w := range warns {
		if w.Level == "WARN" && strings.Contains(w.Msg, "%r") {
			return
		}
	}
	t.Errorf("an unexpanded %%r was not a WARN: %v", warns)
}

// SupplementaryGroups= was reported "not mapped" although slinit has
// supplementary-groups. (PrivateUsers= is in TestSystemdPrivateUsers.)
func TestSystemdSupplementaryGroups(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
SupplementaryGroups=audio video
SupplementaryGroups=input
`)
	if got := strings.Join(desc.SupplementaryGroups, " "); got != "audio video input" {
		t.Errorf("supplementary-groups = %q; want audio video input", got)
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "SupplementaryGroups") {
			t.Errorf("SupplementaryGroups= still reported: %v", w)
		}
	}

	desc, _ = convertWarns(t, `[Service]
ExecStart=/bin/true
SupplementaryGroups=audio
SupplementaryGroups=
`)
	if len(desc.SupplementaryGroups) != 0 {
		t.Errorf("an empty SupplementaryGroups= did not reset the list: %q", desc.SupplementaryGroups)
	}
}

// Group= without User= runs the service as root with that group. It
// became run-as = :wheel, which process.ResolveRunAs rejects ("no
// user"), so the service never started.
func TestSystemdGroupWithoutUser(t *testing.T) {
	desc, _ := convertWarns(t, `[Service]
ExecStart=/bin/true
Group=wheel
`)
	if desc.RunAs != "root:wheel" {
		t.Errorf("run-as = %q; want root:wheel", desc.RunAs)
	}
}

// systemd expands specifiers in Description=, Environment=, User=,
// Group=, SupplementaryGroups=, LogExtraFields= and the *MountsFor=
// paths too (unit_full_printf, unit_env_printf, unit_path_printf in
// src/core/load-fragment.c). They passed through literally: the
// environment held "%n", run-as named a user "%N", and
// RequiresMountsFor=%t/containers (podman-clean-transient.service) was
// dropped as a path slinit "cannot express".
func TestSystemdSpecifiersInUnitAndIdentity(t *testing.T) {
	desc, warns := convertWarns(t, `[Unit]
Description=Probe %n (%N), 100%%
RequiresMountsFor=%t/containers
WantsMountsFor=%S/%N
[Service]
ExecStart=/bin/true
Environment=UNIT=%n "SOCK=%t/%N.sock" PCT=5%%
User=%N
Group=%p
SupplementaryGroups=%N-extra
LogExtraFields=FROM=%n
`)
	if desc.Description != "Probe probe.service (probe), 100%" {
		t.Errorf("description = %q", desc.Description)
	}
	if got := strings.Join(desc.Environment, "|"); got != "UNIT=probe.service|SOCK=/run/probe.sock|PCT=5%" {
		t.Errorf("environment = %q", got)
	}
	if desc.RunAs != "probe:probe" {
		t.Errorf("run-as = %q; want probe:probe", desc.RunAs)
	}
	if got := strings.Join(desc.SupplementaryGroups, " "); got != "probe-extra" {
		t.Errorf("supplementary-groups = %q", got)
	}
	if got := desc.LogExtraFields["FROM"]; got != "probe.service" {
		t.Errorf("log-extra-fields FROM = %q", got)
	}
	if got := strings.Join(desc.WantsMountsFor, " "); got != "/var/lib/probe" {
		t.Errorf("wants-mounts-for = %q", got)
	}
	var mounts []string
	for _, p := range desc.Predicates {
		if p.Kind == service.PredMountsFor {
			mounts = append(mounts, p.Param)
		}
	}
	if got := strings.Join(mounts, " "); got != "/run/containers" {
		t.Errorf("assert-mounts-for = %q; want /run/containers", got)
	}
	for _, w := range warns {
		if w.Level == "WARN" {
			t.Errorf("unexpected WARN: %v", w)
		}
	}
}
