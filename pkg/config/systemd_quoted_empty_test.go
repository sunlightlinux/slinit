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
		"SystemCallErrorNumber=EPERM", "SystemCallLog=mount", "IOUringFilter=read", "RestrictAddressFamilies=AF_UNIX", "RestrictAddressFamilies=~AF_PACKET",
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
		if key == "IOUringFilter" {
			// Alone it allows no operation; a later line may.
			for after, want := range map[string]bool{"": false, key + "=~read\n": false, key + "=\n": true, key + "=read\n": true} {
				if got, ok := convertServiceLines(t, key+"=\"\"\n"+after); ok != want {
					t.Errorf("%s=\"\", then %q: taken %v, want %v\n%s", key, after, ok, want, got)
				}
			}
			continue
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

// systemd stops reading the unit at such a line, so no later one undoes it:
// taken back by an empty User=, the service ran as root.
func TestSystemdFatalLineStays(t *testing.T) {
	for _, l := range []string{`User=""`, "User=a:b", `Group=""`, "Group=a:b", `RootDirectory=""`, "RootDirectory=srv", `SupplementaryGroups=""`, `WorkingDirectory=""`} {
		key, _, _ := strings.Cut(l, "=")
		if got, ok := convertServiceLines(t, l+"\n"+key+"=\n"); ok {
			t.Errorf("%s, then %s=: taken\n%s", l, key, got)
		}
		if got, ok := convertServiceLines(t, key+"=\n"+l+"\n"+key+"=/x\n"); ok {
			t.Errorf("%s, then %s=/x: taken\n%s", l, key, got)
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

// Where systemd splits a value into words and takes their quotes off, a
// line with every word in quotes is the one without. The outermost quotes
// alone were trimmed, and the names at the ends were unknown ones.
func TestSystemdQuotedWords(t *testing.T) {
	for plain, quoted := range map[string]string{
		"RestrictAddressFamilies=AF_UNIX AF_INET":     `RestrictAddressFamilies="AF_UNIX" 'AF_INET'`,
		"RestrictAddressFamilies=~AF_PACKET AF_INET6": `RestrictAddressFamilies=~"AF_PACKET","AF_INET6"`,
		"CapabilityBoundingSet=CAP_CHOWN CAP_KILL":    `CapabilityBoundingSet="CAP_CHOWN" "CAP_KILL"`,
		"AmbientCapabilities=CAP_CHOWN CAP_KILL":      `AmbientCapabilities="CAP_CHOWN" "CAP_KILL"`,
		"SystemCallArchitectures=x86-64 x86":          `SystemCallArchitectures="x86-64" "x86"`,
		"IOUringFilter=read write":                    `IOUringFilter="read" "write"`,
		"SecureBits=noroot keep-caps":                 `SecureBits="noroot" "keep-caps"`,
		"Delegate=cpu io":                             `Delegate="cpu" "io"`,
		"PassEnvironment=A B":                         `PassEnvironment="A" "B"`,
		"UnsetEnvironment=A B":                        `UnsetEnvironment="A" "B"`,
		"DeviceAllow=/dev/null rw":                    `DeviceAllow="/dev/null" rw`,
		"IOReadBandwidthMax=/dev/sda 5M":              `IOReadBandwidthMax="/dev/sda" 5M`,
		"IODeviceWeight=/dev/sda 100":                 `IODeviceWeight="/dev/sda" 100`,
		// One pair of quotes round it all: taken as before.
		"RestrictAddressFamilies=AF_UNIX AF_NETLINK": `RestrictAddressFamilies="AF_UNIX AF_NETLINK"`,
		"DeviceAllow=/dev/zero rw":                   `DeviceAllow="/dev/zero rw"`,
	} {
		want, ok := convertServiceLines(t, plain+"\n")
		if !ok {
			t.Fatalf("%s: refused", plain)
		}
		if got, _ := convertServiceLines(t, quoted+"\n"); got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", quoted, got, want)
		}
	}
	// "~" makes a deny-list only as the first character of the value: in
	// the first word's quotes it would allow what systemd denies.
	for _, key := range []string{"RestrictAddressFamilies", "CapabilityBoundingSet", "AmbientCapabilities", "SystemCallFilter", "IOUringFilter", "RestrictNetworkInterfaces"} {
		w := map[string][2]string{
			"RestrictAddressFamilies": {"AF_UNIX", "AF_INET"}, "SystemCallFilter": {"mount", "swapon"},
			"IOUringFilter":             {"read", "write"},
			"RestrictNetworkInterfaces": {"eth0", "eth1"},
		}[key]
		if w[0] == "" {
			w = [2]string{"CAP_CHOWN", "CAP_KILL"}
		}
		for _, v := range []string{`"~A" "B"`, `'~A' B`, `"~"A B`, `"~"A`, `"~A B" B`, `"~A" "B`, `\~A "B"`, `,~A`} {
			if v == `,~A` && strings.Contains(key, "Capabilit") {
				continue // a comma does not separate those: one name nobody knows
			}
			line := key + "=" + strings.NewReplacer("A", w[0], "B", w[1]).Replace(v)
			if got, ok := convertServiceLines(t, line+"\n"); ok {
				t.Errorf("%s is taken:\n%s", line, got)
			}
		}
		for _, v := range []string{"~A B", `"~A B"`} {
			line := key + "=" + strings.NewReplacer("A", w[0], "B", w[1]).Replace(v)
			if _, ok := convertServiceLines(t, line+"\n"); !ok {
				t.Errorf("%s is refused", line)
			}
		}
	}
	// RestrictNamespaces= never refuses the unit: systemd ignores a line it
	// cannot read, and here it allows no type.
	for _, v := range []string{`"~net" "mnt"`, `"" ~net`, `'"~net"'`, `\~net`} {
		if got, ok := convertServiceLines(t, "RestrictNamespaces="+v+"\n"); !ok || !strings.Contains(got, "restrict-namespaces = yes\n") {
			t.Errorf("RestrictNamespaces=%s: %v\n%s", v, ok, got)
		}
	}
	// Quotes in data are data (config_parse_exec_input_text).
	_, _, d := lcConvert(t, `StandardInputText="two words"`)
	if string(d.StandardInput) != "\"two words\"\n" {
		t.Errorf("standard input %q", d.StandardInput)
	}
}
