package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A pair of quotes with nothing between them is not an empty value to
// systemd, whose parsers test the text as it stands: it empties no list and
// takes back no setting.
func TestSystemdQuotedEmptyResetsNothing(t *testing.T) {
	for _, line := range []string{
		"SystemCallFilter=@system-service", "SystemCallFilter=~@mount", "SystemCallArchitectures=native",
		"SystemCallErrorNumber=EPERM", "SystemCallLog=mount", "RestrictAddressFamilies=AF_UNIX", "RestrictAddressFamilies=~AF_PACKET",
		"RestrictNamespaces=yes", "IPAddressDeny=any", "IPAddressAllow=10.0.0.0/8\nIPAddressDeny=any",
		"SocketBindDeny=tcp", "DeviceAllow=/dev/null rw", "DevicePolicy=closed",
		"ReadOnlyPaths=/etc", "ReadOnlyDirectories=/etc", "ReadWritePaths=/var", "InaccessiblePaths=/srv", "NoExecPaths=/var", "ExecPaths=/usr",
		"BindPaths=/etc:/x", "BindReadOnlyPaths=/etc:/x", "TemporaryFileSystem=/mnt",
		"NetworkNamespacePath=/run/netns/x", "IPCNamespacePath=/run/ipcns/x", "ProtectHostname=yes", "ProtectSystem=strict",
		"PassEnvironment=A", "UnsetEnvironment=A", "EnvironmentFile=/etc/x", "ExecSearchPath=/opt/bin", "PIDFile=/run/x.pid",
		"SuccessExitStatus=3", "RestartPreventExitStatus=3", "RestartForceExitStatus=3", "CPUAffinity=0", "KillMode=process",
		"LoadCredential=a:/etc/hostname", "SetCredential=a:b", "ImportCredential=a.*", "UMask=0077",
	} {
		one, ok := convertServiceLines(t, line+"\n")
		if !ok {
			t.Fatalf("%s: refused", line)
		}
		last := line[strings.LastIndexByte(line, '\n')+1:]
		key, _, _ := strings.Cut(last, "=")
		for _, q := range []string{`""`, `''`, `" "`, `"" ""`} {
			if got, _ := convertServiceLines(t, line+"\n"+key+"="+q+"\n"); got != one {
				t.Errorf("%s, then %s=%s:\n%s\nwant:\n%s", line, key, q, got, one)
			}
		}
		if _, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+key+"=\"\"\n"); !lcWarned(warns, "WARN", key+"=") {
			t.Errorf("%s=\"\": no warning, %v", key, warns)
		}
		// The empty value itself still goes to the directive's own reader.
		if empty, _ := convertServiceLines(t, key+"=\n"); strings.Contains(line, "\n") && empty == one {
			t.Errorf("%s= with nothing is not read", key)
		}
	}
}

// What a line that names nothing does on its own: the first line of an
// allow-list makes the list, a list of capabilities with none in it is the
// empty set, and a name systemd takes for wrong fails the unit.
func TestSystemdQuotedEmptyAlone(t *testing.T) {
	for line, want := range map[string]string{
		`SystemCallFilter=""`:                                            "system-call-filter = @default\n",
		"SystemCallFilter=\"\"\nSystemCallFilter=mount":                  "system-call-filter = @default mount\n",
		`RestrictAddressFamilies=""`:                                     "restrict-address-families = \n",
		"RestrictAddressFamilies=\"\"\nRestrictAddressFamilies=~AF_UNIX": "restrict-address-families = \n",
		`CapabilityBoundingSet=""`:                                       "capability-bounding-set = none\n",
		"CapabilityBoundingSet=CAP_CHOWN\nCapabilityBoundingSet=\"\"":    "capability-bounding-set = none\n",
	} {
		if got, ok := convertServiceLines(t, line+"\n"); !ok || !strings.Contains(got, strings.TrimRight(want, " \n")) {
			t.Errorf("%s: %v\n%s\nwant %q", line, ok, got, want)
		}
	}
	for _, key := range []string{"User", "Group", "SupplementaryGroups", "DynamicUser", "RootDirectory", "WorkingDirectory"} {
		if got, ok := convertServiceLines(t, key+"=\"\"\n"); ok {
			t.Errorf("%s=\"\" is taken:\n%s", key, got)
		}
		if _, ok := convertServiceLines(t, key+"=\n"); !ok {
			t.Errorf("%s= is refused", key)
		}
	}
}

// Conditions: systemd drops one on a path that is not absolute, and takes
// any other as a check of the quotes, which fails. Neither empties the list.
func TestSystemdQuotedEmptyCondition(t *testing.T) {
	for _, line := range []string{`ConditionPathExists=""`, `ConditionHost=""`, `ConditionKernelVersion=""`, `ConditionHost="  "`} {
		desc, warns := convertWarns(t, "[Unit]\nConditionPathExists=/x\n"+line+"\n[Service]\nExecStart=/bin/true\n")
		if len(desc.Predicates) != 1 {
			t.Errorf("%s left the checks %v", line, desc.Predicates)
		}
		if !lcWarned(warns, "WARN", "ignored") {
			t.Errorf("%s: no warning, %v", line, warns)
		}
	}
	p := filepath.Join(t.TempDir(), "a.service")
	for line, ok := range map[string]bool{`AssertPathExists=""`: true, `AssertHost=""`: false} {
		os.WriteFile(p, []byte("[Unit]\n"+line+"\n[Service]\nExecStart=/bin/true\n"), 0o644)
		if _, _, err := ConvertSystemdUnit(p); (err == nil) != ok {
			t.Errorf("%s: %v", line, err)
		}
	}
}

// systemd fails the socket unit: it opens none of its sockets, where the
// service's own unit goes on.
func TestSystemdQuotedEmptySocketOwner(t *testing.T) {
	for _, key := range []string{"SocketUser", "SocketGroup"} {
		for q, open := range map[string]bool{"": true, `""`: false, `"" ""`: false} {
			dir := t.TempDir()
			writeUnit(t, dir, "s.socket", "[Socket]\nListenStream=/run/s\n"+key+"=0\n"+key+"="+q+"\n")
			p := writeUnit(t, dir, "s.service", "[Service]\nExecStart=/bin/true\n")
			cfg, warns, err := ConvertSystemdUnitIn(p, []string{dir})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := cfg.hasMapped("socket-listen"); ok != open {
				t.Errorf("%s=%s: socket opened %v, want %v", key, q, ok, open)
			}
			if !open && !lcWarned(warns, "WARN", key) {
				t.Errorf("%s=%s: no warning, %v", key, q, warns)
			}
		}
	}
}

// The socket and timer units are read the same way.
func TestSystemdQuotedEmptyInTriggerUnits(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "s.socket", "[Socket]\nListenStream=/run/s\nListenStream=\"\"\nSocketMode=0600\nSocketMode=\"\"\n")
	writeUnit(t, dir, "s.timer", "[Unit]\nConditionPathExists=/x\nConditionPathExists=\"\"\n[Timer]\nOnCalendar=daily\nOnCalendar=\"\"\n")
	p := writeUnit(t, dir, "s.service", "[Service]\nExecStart=/bin/true\n")
	cfg, _, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	EmitSlinitFile(&b, cfg)
	for _, want := range []string{"/run/s", "socket-permissions = 0600", "condition-path-exists = /x", "manual = yes"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in\n%s", want, &b)
		}
	}
}
