package secscore

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// base is a root process service with no hardening at all.
const base = "type = process\ncommand = /bin/true\n"

func parse(t *testing.T, body string) *config.ServiceDescription {
	t.Helper()
	d, err := config.Parse(strings.NewReader(base+body), "fixture", "/fixture")
	if err != nil {
		t.Fatalf("parse %q: %v", body, err)
	}
	return d
}

func find(t *testing.T, a Assessment, id string) Result {
	t.Helper()
	for _, r := range a.Checks {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no check %q", id)
	return Result{}
}

func TestTableIDsUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range table {
		if seen[c.id] {
			t.Errorf("check %q listed twice", c.id)
		}
		seen[c.id] = true
	}
}

// Every setting the table names is one the parser takes, so a renamed
// directive breaks this test rather than silently zeroing a check.
func TestTableSettingsAreDirectives(t *testing.T) {
	for _, c := range table {
		if len(c.settings) == 0 {
			t.Errorf("check %q names no slinit setting", c.id)
		}
		for _, s := range c.settings {
			name, _, _ := strings.Cut(s, "=")
			if !config.IsKnownSetting(name) {
				t.Errorf("check %q cites %q, which is no slinit setting", c.id, s)
			}
		}
	}
}

// systemd 257's table, as SYSTEMD_ANALYZE_DEBUG=1 systemd-analyze
// security prints it: 81 checks, weighing 56460 together.
func TestTableIsSystemds(t *testing.T) {
	var sum uint64
	for _, c := range table {
		sum += c.weight
	}
	if len(table) != 81 || sum != 56460 {
		t.Errorf("%d checks weighing %d, want 81 weighing 56460", len(table), sum)
	}
}

// A root service with nothing set. By hand: SupplementaryGroups= and
// RemoveIPC= do not apply to root (weight 300 out); NotifyAccess=,
// Delegate= and AmbientCapabilities= are fine (1600); UMask= 022 is
// half bad (50 of 100); everything else is fully bad. 54510 of 56160
// is 97.06, rounded up: 9.8. systemd says 9.4 for the same unit: it
// also credits KeyringMode= (private by default) and PrivateMounts=.
func TestMinimalService(t *testing.T) {
	a := Assess(parse(t, ""), false)
	if a.Exposure != 98 || a.Level != "UNSAFE" {
		t.Errorf("exposure %d %s, want 98 UNSAFE", a.Exposure, a.Level)
	}
	for _, id := range []string{"SupplementaryGroups=", "RemoveIPC="} {
		if !find(t, a, id).NA {
			t.Errorf("%s applies to a root service", id)
		}
	}
	// systemd's per-check rounding: 2500*100/56160 = 4.45, up: 0.5.
	if r := find(t, a, "PrivateNetwork="); r.Exposure != 5 {
		t.Errorf("PrivateNetwork= exposure %d, want 5", r.Exposure)
	}
	if r := find(t, a, "User=/DynamicUser="); r.Exposure != 4 {
		t.Errorf("User= exposure %d, want 4", r.Exposure)
	}
	if r := find(t, a, "NotifyAccess="); r.Badness != 0 || r.Exposure != 0 {
		t.Errorf("NotifyAccess= %+v, want good", r)
	}
}

func TestLevels(t *testing.T) {
	for e, want := range map[uint64]string{
		100: "DANGEROUS", 99: "UNSAFE", 90: "UNSAFE", 89: "EXPOSED", 75: "EXPOSED",
		74: "MEDIUM", 50: "MEDIUM", 49: "OK", 10: "OK", 9: "SAFE", 1: "SAFE", 0: "PERFECT",
	} {
		if got := Level(e); got != want {
			t.Errorf("Level(%d) = %s, want %s", e, got, want)
		}
	}
}

// Each case: a fixture, a check and its badness (na: not applicable),
// derived from the check's definition by hand.
func TestChecks(t *testing.T) {
	const na = ^uint64(0)
	cases := []struct {
		body string
		user bool
		id   string
		want uint64
	}{
		// User=/DynamicUser=
		{"", false, "User=/DynamicUser=", 10},
		{"run-as = nobody\n", false, "User=/DynamicUser=", 9},
		{"run-as = svc:svc\n", false, "User=/DynamicUser=", 0},
		{"run-as = 0\n", false, "User=/DynamicUser=", 10},
		// dynamic-user wins over run-as at runtime.
		{"dynamic-user = yes\nrun-as = root\n", false, "User=/DynamicUser=", 0},
		{"", true, "User=/DynamicUser=", 0},
		// SupplementaryGroups= and RemoveIPC= apply to a non-root service.
		{"run-as = svc\n", false, "SupplementaryGroups=", 0},
		{"run-as = svc\nsupplementary-groups = wheel\n", false, "SupplementaryGroups=", 1},
		{"run-as = svc\n", false, "RemoveIPC=", 1},
		{"run-as = svc\nremove-ipc = yes\n", false, "RemoveIPC=", 0},
		// remove-ipc sweeps for type = process only.
		{"run-as = svc\nremove-ipc = yes\ntype = bgprocess\npid-file = /run/x.pid\n", false, "RemoveIPC=", 1},
		{"", true, "RemoveIPC=", na},
		// The bounding set, and what other settings take out of it.
		{"capability-bounding-set = cap_net_bind_service\n", false, "CapabilityBoundingSet=~CAP_SYS_ADMIN", 0},
		{"capability-bounding-set = cap_net_bind_service\n", false, "CapabilityBoundingSet=~CAP_NET_(BIND_SERVICE|BROADCAST|RAW)", 1},
		// none is the empty set: nothing is left to score.
		{"capability-bounding-set = none\n", false, "CapabilityBoundingSet=~CAP_SYS_ADMIN", 0},
		{"capability-bounding-set = none\n", false, "CapabilityBoundingSet=~CAP_NET_(BIND_SERVICE|BROADCAST|RAW)", 0},
		{"", false, "CapabilityBoundingSet=~CAP_MKNOD", 1},
		{"private-devices = yes\n", false, "CapabilityBoundingSet=~CAP_MKNOD", 0},
		{"private-devices = yes\n", false, "CapabilityBoundingSet=~CAP_SYS_RAWIO", 0},
		{"protect-kernel-modules = yes\n", false, "CapabilityBoundingSet=~CAP_SYS_MODULE", 0},
		{"protect-kernel-logs = yes\n", false, "CapabilityBoundingSet=~CAP_SYSLOG", 0},
		{"protect-clock = yes\n", false, "CapabilityBoundingSet=~CAP_SYS_TIME", 0},
		{"protect-clock = yes\n", false, "CapabilityBoundingSet=~CAP_WAKE_ALARM", 0},
		{"capabilities = cap_net_raw\n", false, "AmbientCapabilities=", 1},
		// private-devices builds no device filter; device-policy does.
		{"private-devices = yes\n", false, "DeviceAllow=", 10},
		{"device-policy = closed\n", false, "DeviceAllow=", 0},
		{"device-policy = strict\ndevice-allow = /dev/fuse rw\n", false, "DeviceAllow=", 5},
		// auto with a list acts as closed, but systemd scores the policy
		// word, and so does the port.
		{"device-allow = /dev/fuse rw\n", false, "DeviceAllow=", 10},
		// no-new-privs: asked for, or set by a seccomp or hardening
		// setting, as slinit always does.
		{"options = no-new-privs\n", false, "NoNewPrivileges=", 0},
		{"protect-control-groups = yes\n", false, "NoNewPrivileges=", 0},
		{"system-call-filter = ~@mount\n", false, "NoNewPrivileges=", 0},
		{"", false, "NoNewPrivileges=", 1},
		// Every slinit seccomp filter kills a foreign-ABI call.
		{"", false, "SystemCallArchitectures=", 10},
		{"protect-control-groups = yes\n", false, "SystemCallArchitectures=", 10}, // a mount, no filter
		{"protect-clock = yes\n", false, "SystemCallArchitectures=", 0},
		{"system-call-architectures = native\n", false, "SystemCallArchitectures=", 0},
		{"system-call-architectures = native x86\n", false, "SystemCallArchitectures=", 8},
		{"system-call-architectures = native x86\nsystem-call-filter = ~@mount\n", false, "SystemCallArchitectures=", 0},
		{"system-call-architectures = native x86\nlock-personality = yes\n", false, "SystemCallArchitectures=", 0},
		// System call groups.
		{"", false, "SystemCallFilter=~@mount", 10},
		{"system-call-filter = ~@mount @swap\n", false, "SystemCallFilter=~@mount", 0},
		{"system-call-filter = ~@mount @swap\n", false, "SystemCallFilter=~@swap", 0},
		{"system-call-filter = ~@mount @swap\n", false, "SystemCallFilter=~@clock", 10},
		{"system-call-filter = ~mount\n", false, "SystemCallFilter=~@mount", 10},
		{"system-call-filter = @system-service\n", false, "SystemCallFilter=~@mount", 0},
		{"system-call-filter = @system-service\n", false, "SystemCallFilter=~@reboot", 0},
		{"system-call-filter = @system-service\n", false, "SystemCallFilter=~@privileged", 9},
		{"system-call-filter = @system-service\n", false, "SystemCallFilter=~@resources", 9},
		// Address families: an allow-list.
		{"", false, "RestrictAddressFamilies=~AF_(INET|INET6)", 1},
		{"restrict-address-families = AF_UNIX\n", false, "RestrictAddressFamilies=~AF_(INET|INET6)", 0},
		{"restrict-address-families = AF_UNIX\n", false, "RestrictAddressFamilies=~AF_UNIX", 1},
		{"restrict-address-families = AF_UNIX\n", false, "RestrictAddressFamilies=~…", 0},
		{"restrict-address-families = inet6 38\n", false, "RestrictAddressFamilies=~AF_(INET|INET6)", 1},
		{"restrict-address-families = inet6 38\n", false, "RestrictAddressFamilies=~…", 1},
		{"restrict-address-families = 16 17\n", false, "RestrictAddressFamilies=~AF_NETLINK", 1},
		{"restrict-address-families = 16 17\n", false, "RestrictAddressFamilies=~AF_PACKET", 1},
		{"restrict-address-families =\n", false, "RestrictAddressFamilies=~AF_UNIX", 0},
		// Namespaces.
		{"", false, "RestrictNamespaces=~user", 1},
		{"restrict-namespaces = yes\n", false, "RestrictNamespaces=~user", 0},
		{"restrict-namespaces = yes\n", false, "RestrictNamespaces=~uts", 0},
		// A list allows the types it names and refuses the rest.
		{"restrict-namespaces = net\n", false, "RestrictNamespaces=~user", 0},
		{"restrict-namespaces = net\n", false, "RestrictNamespaces=~net", 1},
		{"restrict-namespaces = ~net\n", false, "RestrictNamespaces=~net", 0},
		{"restrict-namespaces = ~net\n", false, "RestrictNamespaces=~user", 1},
		// IP address filter.
		{"", false, "IPAddressDeny=", 10},
		{"ip-address-deny = any\n", false, "IPAddressDeny=", 0},
		{"ip-address-deny = any\nip-address-allow = localhost\n", false, "IPAddressDeny=", 2},
		{"ip-address-deny = any\nip-address-allow = localhost 10.0.0.0/8\n", false, "IPAddressDeny=", 5},
		{"ip-address-deny = 0.0.0.0/0\n", false, "IPAddressDeny=", 10},
		// Levels of the multi-valued settings.
		{"umask = 077\n", false, "UMask=", 0},
		{"umask = 027\n", false, "UMask=", 1},
		{"umask = 007\n", false, "UMask=", 2},
		{"umask = 002\n", false, "UMask=", 5},
		{"umask = 000\n", false, "UMask=", 10},
		{"keyring-mode = private\n", false, "KeyringMode=", 0},
		{"keyring-mode = shared\n", false, "KeyringMode=", 1},
		{"protect-proc = noaccess\n", false, "ProtectProc=", 1},
		{"protect-proc = invisible\n", false, "ProtectProc=", 0},
		{"proc-subset = pid\n", false, "ProcSubset=", 0},
		{"protect-home = yes\n", false, "ProtectHome=", 0},
		{"protect-home = read-only\n", false, "ProtectHome=", 5},
		{"protect-home = tmpfs\n", false, "ProtectHome=", 1},
		{"protect-system = yes\n", false, "ProtectSystem=", 5},
		{"protect-system = full\n", false, "ProtectSystem=", 3},
		{"protect-system = strict\n", false, "ProtectSystem=", 0},
		{"chroot = /srv/jail\n", false, "RootDirectory=/RootImage=", 0},
		// slinit's exec is all: the main process's descendants may send.
		{"notify-access = exec\n", false, "NotifyAccess=", 1},
		{"notify-access = all\n", false, "NotifyAccess=", 1},
		{"notify-access = none\n", false, "NotifyAccess=", 0},
		{"delegate = yes\n", false, "Delegate=", 1},
		// A user namespace that maps single IDs only.
		{"namespace-user = yes\nnamespace-uid-map = 0:1000:1\nnamespace-gid-map = 0:1000:1\n", false, "PrivateUsers=", 0},
		{"private-users = yes\n", false, "PrivateUsers=", 0},
		{"private-users = identity\n", false, "PrivateUsers=", 1},
		{"namespace-user = yes\nnamespace-uid-map = 0:100000:65536\n", false, "PrivateUsers=", 1},
		{"namespace-mount = yes\n", false, "PrivateMounts=", 0},
		{"protect-system = strict\n", false, "PrivateMounts=", 1},
		{"namespace-net = yes\n", false, "PrivateNetwork=", 0},
		{"private-tmp = yes\n", false, "PrivateTmp=", 0},
		{"protect-hostname = yes\n", false, "ProtectHostname=", 0},
		{"memory-deny-write-execute = yes\n", false, "MemoryDenyWriteExecute=", 0},
		{"restrict-suidsgid = yes\n", false, "RestrictSUIDSGID=", 0},
	}
	for _, c := range cases {
		r := find(t, Assess(parse(t, c.body), c.user), c.id)
		got := r.Badness
		if r.NA {
			got = na
		}
		if got != c.want {
			t.Errorf("%q (user %v): %s badness %d (%s), want %d", c.body, c.user, c.id, got, r.Description, c.want)
		}
	}
}
