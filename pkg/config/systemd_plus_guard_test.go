package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// plusLifts runs the unit through what a load does - conversion, the
// emitted file, the parser, the settings put on a service - and reports
// which of the service's process settings systemd's "+" would lift:
// the fields process.ExecParams.FullyPrivileged clears, which is what
// slinit itself does for a "+" command. ok is false for a unit that
// does not convert or load.
func plusLifts(t *testing.T, dir, unit string) (cfg *SystemdConfig, lifted []string, ok bool) {
	t.Helper()
	path := filepath.Join(dir, "probe.service")
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := ConvertSystemdUnit(path)
	if err != nil {
		return nil, nil, false
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	desc, err := Parse(bytes.NewReader(buf.Bytes()), "probe", path)
	if err != nil {
		return nil, nil, false
	}
	dl := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), []string{dir})
	svc := dl.createService("probe", desc)
	applyToService(svc, desc, dl.scope)
	var p process.ExecParams
	svc.Record().ApplyProcessAttrs(&p)
	q := p
	q.FullyPrivileged()
	pv, qv := reflect.ValueOf(p), reflect.ValueOf(q)
	for i := 0; i < pv.NumField(); i++ {
		if !pv.Type().Field(i).IsExported() {
			continue // FullyPrivileged clears none of those
		}
		// FullyPrivileged only clears: a field it lifted is set before
		// and zero after.
		if !pv.Field(i).IsZero() && qv.Field(i).IsZero() {
			lifted = append(lifted, pv.Type().Field(i).Name)
		}
	}
	return cfg, lifted, true
}

// A "+" start hook of a oneshot or forking unit is folded into the
// command only when "+" changes nothing; the command runs inside the
// service's sandbox, so in a sandboxed unit the step is dropped
// (foldHooksIntoCommand). sandboxed() decides that from the converted
// settings, and a setting it does not know would run a "+" step
// confined, silently. This walks every systemd directive with every
// sample value below and holds sandboxed() to what slinit lifts for a
// "+" command of its own (FullyPrivileged): a directive that confines
// the service's process must make the unit sandboxed.
func TestSandboxedCoversWhatPlusLifts(t *testing.T) {
	values := []string{"yes", "true", "strict", "full", "read-only", "tmpfs", "/tmp", "/a:/b", "/var/x", "~@mount",
		"@system-service", "AF_UNIX", "~AF_INET", "CAP_NET_ADMIN", "~CAP_SYS_ADMIN", "native", "x86-64", "invisible",
		"noaccess", "pid", "private", "shared", "unconfined", "system_u:system_r:x_t:s0", "keep-caps", "noroot", "net",
		"~user", "ext4", "1", "foo", "/run/netns/x", "connected", "closed", "self", "identity", "EPERM", "kill",
		"disconnected", "ptraceable", "all", "default", "char-pts rw", "/dev/null rw", "any", "10.0.0.0/8", "tcp:80"}
	dir := t.TempDir()
	covered := map[string]bool{} // directives that lift something
	fields := map[string]bool{}
	var missed []string
	for _, d := range systemdDirectives(t) {
		sec, key := d[0], d[1]
		if sec != "Service" && sec != "Unit" {
			continue
		}
		for _, val := range append([]string{sampleSystemdValue(key)}, values...) {
			unit := "[Service]\nExecStart=/bin/true\n" + key + "=" + val + "\n"
			if sec == "Unit" {
				unit = "[Unit]\n" + key + "=" + val + "\n[Service]\nExecStart=/bin/true\n"
			}
			cfg, lifted, ok := plusLifts(t, dir, unit)
			if !ok || len(lifted) == 0 {
				continue
			}
			covered[key] = true
			for _, f := range lifted {
				fields[f] = true
			}
			if !cfg.sandboxed() {
				missed = append(missed, key+"="+val+" (lifts "+strings.Join(lifted, ", ")+")")
			}
		}
	}
	if len(missed) > 0 {
		t.Errorf("%d settings confine the process, and sandboxed() does not see them: a \"+\" hook would be folded "+
			"into the command and run confined:\n  %s", len(missed), strings.Join(missed, "\n  "))
	}
	// The walk must reach the settings, or it proves nothing.
	for _, f := range []string{"PrivateTmp", "ProtectSystem", "ProtectHome", "ReadOnlyPaths", "InaccessiblePaths",
		"BindPaths", "TemporaryFileSystem", "SeccompFilter", "NoNewPrivs", "BoundingCaps", "AmbientCaps", "Cloneflags",
		"ProtectKernelTunables", "RestrictAFEnabled", "MemoryDenyWriteExecute", "LockPersonality", "PrivateDevices"} {
		if !fields[f] {
			t.Errorf("no directive of the walk set %s: the sample values no longer reach it", f)
		}
	}
	names := make([]string, 0, len(covered))
	for k := range covered {
		names = append(names, k)
	}
	sort.Strings(names)
	t.Logf("%d directives confine the process: %s", len(names), strings.Join(names, " "))
	var fs []string
	for f := range fields {
		fs = append(fs, f)
	}
	sort.Strings(fs)
	t.Logf("fields lifted: %s", strings.Join(fs, " "))
}
