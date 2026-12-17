package config

import (
	"bytes"
	"strings"
	"testing"
)

// TestParseSimpleUnit covers the happy path: a well-formed
// .service with the common [Unit] + [Service] + [Install]
// directives. Every mapped directive should land in the config
// with the right slinit name.
func TestParseSimpleUnit(t *testing.T) {
	unit := `[Unit]
Description=Example daemon
After=network.target
Requires=other.service
Wants=optional.service
ConditionPathExists=/etc/example.conf

[Service]
Type=simple
ExecStart=/usr/bin/example --config /etc/example.conf
ExecStop=/usr/bin/example --shutdown
User=nobody
Group=nogroup
WorkingDirectory=/var/lib/example
EnvironmentFile=-/etc/default/example
PIDFile=/run/example.pid
Restart=always
RestartSec=5
NoNewPrivileges=yes
UMask=022
KillSignal=SIGHUP
LimitNOFILE=4096
StandardInput=null

[Install]
WantedBy=multi-user.target
`
	cfg := &SystemdConfig{svcType: "process", restart: "no", svcName: "example"}
	warns := parseSystemdUnit(cfg, unit)

	if cfg.command != "/usr/bin/example --config /etc/example.conf" {
		t.Errorf("command = %q", cfg.command)
	}
	if cfg.stopCommand != "/usr/bin/example --shutdown" {
		t.Errorf("stopCommand = %q", cfg.stopCommand)
	}
	if cfg.runAs != "nobody:nogroup" {
		t.Errorf("runAs = %q, want nobody:nogroup", cfg.runAs)
	}
	if cfg.workingDir != "/var/lib/example" {
		t.Errorf("workingDir = %q", cfg.workingDir)
	}
	if len(cfg.envFiles) != 1 || cfg.envFiles[0] != "/etc/default/example" {
		t.Errorf("envFiles = %q — the leading `-` (optional marker) should be stripped", cfg.envFiles)
	}
	if cfg.pidFile != "/run/example.pid" {
		t.Errorf("pidFile = %q", cfg.pidFile)
	}
	if cfg.restart != "yes" {
		t.Errorf("restart = %q, want yes (Restart=always)", cfg.restart)
	}
	if cfg.restartDelay != "5" {
		t.Errorf("restartDelay = %q — the `s` suffix should be trimmed", cfg.restartDelay)
	}
	if !cfg.noNewPrivs {
		t.Errorf("noNewPrivs not set")
	}
	if cfg.umask != "022" {
		t.Errorf("umask = %q", cfg.umask)
	}
	if cfg.termSignal != "SIGHUP" {
		t.Errorf("termSignal = %q", cfg.termSignal)
	}
	if cfg.rlimitNofile != "4096" {
		t.Errorf("rlimitNofile = %q", cfg.rlimitNofile)
	}
	if !cfg.closeStdin {
		t.Errorf("closeStdin should be true (StandardInput=null)")
	}

	// [Unit] mappings
	if len(cfg.depends) != 1 || cfg.depends[0] != "other" {
		t.Errorf("depends = %v, want [other]", cfg.depends)
	}
	// network.target is dropped, not turned into a dependency on a
	// service called "network". A missing dependency is fatal, and
	// After=network.target is in nearly every real unit, so the old
	// suffix-stripping made them unloadable.
	wantWaits := map[string]bool{"optional": true}
	for _, w := range cfg.waitsFor {
		delete(wantWaits, w)
	}
	if len(wantWaits) != 0 {
		t.Errorf("missing waits-for: %v (got %v)", wantWaits, cfg.waitsFor)
	}

	if len(cfg.conditions) != 1 || cfg.conditions[0].name != "condition-path-exists" {
		t.Errorf("expected one condition-path-exists; got %v", cfg.conditions)
	}

	// [Install] should generate a NOTE
	var installNote bool
	for _, w := range warns {
		if strings.Contains(w.Msg, "WantedBy") {
			installNote = true
		}
	}
	if !installNote {
		t.Errorf("expected NOTE about WantedBy from [Install]")
	}
}

// TestTypeMapping covers each Type= value's slinit svcType.
func TestTypeMapping(t *testing.T) {
	cases := map[string]string{
		"simple":        "process",
		"exec":          "process",
		"forking":       "bgprocess",
		"oneshot":       "scripted",
		"notify":        "process",
		"notify-reload": "process",
	}
	for typeVal, wantSvc := range cases {
		t.Run(typeVal, func(t *testing.T) {
			cfg := &SystemdConfig{svcType: "process", restart: "no"}
			parseSystemdUnit(cfg, "[Service]\nType="+typeVal+"\nExecStart=/x\n")
			if cfg.svcType != wantSvc {
				t.Errorf("Type=%s → %s, want %s", typeVal, cfg.svcType, wantSvc)
			}
		})
	}
	// A oneshot is not restarted: Restart=always on one is refused, as
	// systemd refuses it (lcFinishOneshotRestart has the rest).
	cfg := &SystemdConfig{svcType: "process", restart: "no"}
	parseSystemdUnit(cfg, "[Service]\nType=oneshot\nExecStart=/x\n")
	if cfg.restart != "no" {
		t.Errorf("Type=oneshot: restart %q, want no", cfg.restart)
	}
	cfg = &SystemdConfig{svcType: "process", restart: "no"}
	parseSystemdUnit(cfg, "[Service]\nRestart=always\nType=oneshot\nExecStart=/x\n")
	if len(cfg.errs) == 0 {
		t.Errorf("Restart=always on a oneshot was accepted")
	}
}

// TestRestartMapping — systemd's Restart= values map onto slinit's
// four (yes/no/on-failure/on-success) with warnings on the ambiguous
// cases.
func TestRestartMapping(t *testing.T) {
	cases := map[string]string{
		"no":          "no",
		"always":      "yes",
		"on-failure":  "on-failure",
		"on-abnormal": "on-failure",
		"on-abort":    "on-failure",
		"on-success":  "on-success",
		"on-watchdog": "on-failure",
	}
	for restartVal, wantSlinit := range cases {
		t.Run(restartVal, func(t *testing.T) {
			cfg := &SystemdConfig{svcType: "process", restart: "no"}
			parseSystemdUnit(cfg, "[Service]\nExecStart=/x\nRestart="+restartVal+"\n")
			if cfg.restart != wantSlinit {
				t.Errorf("Restart=%s → %s, want %s", restartVal, cfg.restart, wantSlinit)
			}
		})
	}
}

// TestExecStartPrefixStripping — systemd's prefix chars are read off
// the command, not left in its path.
func TestExecStartPrefixStripping(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/usr/bin/foo", "/usr/bin/foo"},
		{"-/usr/bin/foo --arg", "/usr/bin/foo --arg"},
		{"+/usr/bin/foo", "/usr/bin/foo"},
		{"!/usr/bin/foo", "/usr/bin/foo"},
		{"-!/usr/bin/foo", "/usr/bin/foo"},
		{"@/usr/bin/foo argv0", "/usr/bin/foo"},
		{"@/usr/bin/foo argv0 --arg", "/usr/bin/foo --arg"},
	}
	for _, c := range cases {
		cmds, _, err := parseExecLine(&SystemdConfig{svcName: "t"}, "ExecStart", c.in)
		if err != nil || len(cmds) != 1 {
			t.Errorf("parseExecLine(%q) = %v, %v", c.in, cmds, err)
			continue
		}
		got, _ := slinitCommandValue(cmds[0].cmd.argv)
		if got != c.want {
			t.Errorf("parseExecLine(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestMultipleExecStartPre — slinit takes one pre-start-command, so the
// lines run in turn from one shell (foldStartHooks), with a note.
func TestMultipleExecStartPre(t *testing.T) {
	unit := `[Service]
ExecStartPre=/usr/bin/prepare-first
ExecStartPre=/usr/bin/prepare-second
ExecStart=/usr/bin/main
`
	cfg := &SystemdConfig{svcType: "process", restart: "no"}
	warns := parseSystemdUnit(cfg, unit)
	if want := `/bin/sh -c "set -f; '/usr/bin/prepare-first' && '/usr/bin/prepare-second'"`; cfg.preStart != want {
		t.Errorf("preStart = %q, want %q", cfg.preStart, want)
	}
	var noted bool
	for _, w := range warns {
		noted = noted || strings.Contains(w.Msg, "2 ExecStartPre= lines run in turn")
	}
	if !noted {
		t.Errorf("expected a NOTE about the folded ExecStartPre= lines: %v", warns)
	}
}

// TestMultiLineValue — systemd allows `\` line continuation. The
// parser must join those before matching KEY=VALUE.
func TestMultiLineValue(t *testing.T) {
	unit := "[Service]\nExecStart=/usr/bin/foo \\\n  --flag1 \\\n  --flag2 value\n"
	cfg := &SystemdConfig{svcType: "process", restart: "no"}
	parseSystemdUnit(cfg, unit)
	if !strings.Contains(cfg.command, "--flag1") || !strings.Contains(cfg.command, "--flag2 value") {
		t.Errorf("multi-line join failed, command = %q", cfg.command)
	}
}

// TestSplitTargetsStripSuffixes — systemd deps carry .service; slinit
// wants bare names. X.socket activates X.service, so it is the X
// service too. Every other unit type (.target, .mount, ...) is dropped
// rather than becoming a dependency on a service that does not exist,
// or on the wrong one: sysroot.mount is no sysroot service.
func TestSplitTargetsStripSuffixes(t *testing.T) {
	got := splitTargets("network.target syslog.socket dbus.service getty@tty1.service sysroot.mount fstrim.timer")
	want := []string{"syslog", "dbus", "getty@tty1"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestSystemdSeconds — RestartSec / TimeoutStopSec take systemd time
// spans; slinit takes plain decimal seconds. The cases from systemd's
// units that used to be copied through and rejected are here: 6min,
// 5m, 10min. "500ms" used to come out as "500m".
func TestSystemdSeconds(t *testing.T) {
	cases := map[string]string{
		"5":            "5",
		"5s":           "5",
		"5sec":         "5",
		"90":           "90",
		"6min":         "360",
		"5m":           "300",
		"10min":        "600",
		"500ms":        "0.5",
		"1min 30s":     "90",
		"1h":           "3600",
		"1.5":          "1.5",
		"2.5s":         "2.5",
		"100us":        "0.0001",
		".5":           "0.5",
		"1min .25s":    "60.25",
		"+5":           "5",
		"1min +5s":     "65",
		".":            ".",
		"+":            "+",
		"infinity":     "0",
		"not-a-number": "not-a-number",
		"5parsecs":     "5parsecs",
	}
	for in, want := range cases {
		if got := systemdSeconds(in, "0"); got != want {
			t.Errorf("systemdSeconds(%q) = %q, want %q", in, got, want)
		}
	}
	// Without an infinity spelling it is left for the parser to reject.
	if got := systemdSeconds("infinity", ""); got != "infinity" {
		t.Errorf("systemdSeconds(infinity, \"\") = %q", got)
	}
}

// TestEmitSlinitFile checks output contains every directive we
// populated with the exact name slinit's parser accepts.
func TestEmitSlinitFile(t *testing.T) {
	cfg := &SystemdConfig{
		svcName:      "example",
		svcType:      "process",
		command:      "/usr/bin/example",
		stopCommand:  "/usr/bin/example --stop",
		preStart:     "/usr/bin/prep",
		runAs:        "nobody:nogroup",
		envFiles:     []string{"/etc/default/example"},
		workingDir:   "/var/lib/example",
		pidFile:      "/run/example.pid",
		termSignal:   "SIGTERM",
		umask:        "022",
		noNewPrivs:   true,
		closeStdin:   true,
		restart:      "on-failure",
		restartDelay: "5",
		stopTimeout:  "30",
		rlimitNofile: "4096",
		conditions:   []condDir{{"condition-path-exists", "/etc/foo"}},
		depends:      []string{"other"},
		waitsFor:     []string{"network"},
		comments:     []string{"provenance-marker"},
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	out := buf.String()

	want := []string{
		"# provenance-marker",
		"type = process",
		"command = /usr/bin/example",
		"stop-command = /usr/bin/example --stop",
		"pre-start-command = /usr/bin/prep",
		"run-as = nobody:nogroup",
		"env-file = /etc/default/example",
		"working-dir = /var/lib/example",
		"pid-file = /run/example.pid",
		"term-signal = SIGTERM",
		"umask = 022",
		// An options member, not a setting. This expectation used to read
		// "no-new-privs = yes", which is what the code emitted and what the
		// parser rejects — the test agreed with the bug because both came
		// from the same misreading. TestSystemdEmittedFileParses now feeds
		// the output to the real parser so that cannot recur.
		"options = no-new-privs",
		"close-stdin = yes",
		"restart = on-failure",
		"restart-delay = 5",
		"stop-timeout = 30",
		"rlimit-nofile = 4096",
		"condition-path-exists = /etc/foo",
		"depends-on: other",
		"waits-for: network",
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output missing %q\n---\n%s", w, out)
		}
	}
}

// UMask= takes up to 07777 in systemd; umask(2) keeps the 0777 bits,
// which is the range slinit accepts. One above is ignored. A value already in range is kept
// as written.
func TestSystemdUMaskRange(t *testing.T) {
	for in, want := range map[string]string{"7777": "0777", "0022": "0022", "022": "022", "0777": "0777", "17777": ""} {
		cfg := &SystemdConfig{}
		var pre, post int
		applyServiceKey(cfg, "UMask", in, &pre, &post)
		if cfg.umask != want {
			t.Errorf("UMask=%s → umask %q, want %q", in, cfg.umask, want)
		}
	}
}

// An empty Delegate= turns delegation on with no controllers in systemd.
// slinit cannot say that; the unit must still load, undelegated, with a
// warning — not be refused, and not be handed every controller.
func TestSystemdEmptyDelegate(t *testing.T) {
	cfg := &SystemdConfig{}
	var pre, post int
	warns := applyServiceKey(cfg, "Delegate", "", &pre, &post)
	for _, kv := range cfg.mapped {
		if kv.key == "delegate" {
			t.Errorf("empty Delegate= mapped to delegate = %q", kv.value)
		}
	}
	if len(warns) == 0 || warns[0].Level != "WARN" {
		t.Errorf("empty Delegate= gave no WARN: %+v", warns)
	}
}

// Type=idle maps to start-when-idle, end to end through the emitted file,
// and without the note it carried while slinit had no such wait.
func TestSystemdTypeIdle(t *testing.T) {
	cfg := &SystemdConfig{svcType: "process", restart: "no"}
	warns := parseSystemdUnit(cfg, "[Service]\nType=idle\nExecStart=/sbin/agetty tty1\n")
	for _, w := range warns {
		if strings.Contains(w.Msg, "idle") {
			t.Errorf("still warns about Type=idle: %v", w)
		}
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	desc, err := Parse(bytes.NewReader(buf.Bytes()), "x", "x.service")
	if err != nil {
		t.Fatalf("emitted file does not parse: %v\n%s", err, buf.String())
	}
	if !desc.StartWhenIdle {
		t.Errorf("StartWhenIdle not set by:\n%s", buf.String())
	}
}
