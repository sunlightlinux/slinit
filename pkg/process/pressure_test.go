package process

import (
	"io/fs"
	"slices"
	"testing"
	"time"
)

// The trigger systemd encodes: "some <usec> 2000000" and its NUL, in
// base64 (values computed apart from this code).
func TestPressureWrite(t *testing.T) {
	for _, c := range []struct {
		in   time.Duration
		want string
	}{
		{0, "c29tZSAyMDAwMDAgMjAwMDAwMAA="}, // the default, 200ms
		{150 * time.Millisecond, "c29tZSAxNTAwMDAgMjAwMDAwMAA="},
		{time.Microsecond, "c29tZSAxIDIwMDAwMDAA"},
		{time.Nanosecond, "c29tZSAxIDIwMDAwMDAA"},         // clamped up to 1us
		{5 * time.Second, "c29tZSAyMDAwMDAwIDIwMDAwMDAA"}, // clamped to the window
		{2 * time.Second, "c29tZSAyMDAwMDAwIDIwMDAwMDAA"},
	} {
		if got := pressureWrite(c.in); got != c.want {
			t.Errorf("pressureWrite(%v) = %s, want %s", c.in, got, c.want)
		}
	}
}

func fakePressure(t *testing.T, supported bool, chown func(string, int, int) error) *[]string {
	t.Helper()
	savedS, savedC := pressureSupported, chmodChownPressure
	t.Cleanup(func() { pressureSupported, chmodChownPressure = savedS, savedC })
	pressureSupported = func() bool { return supported }
	var calls []string
	chmodChownPressure = func(path string, uid, gid int) error {
		calls = append(calls, path)
		if chown != nil {
			return chown(path, uid, gid)
		}
		return nil
	}
	return &calls
}

func TestPressureEnv(t *testing.T) {
	cg := "/sys/fs/cgroup/system.slice/web"
	p := ExecParams{CgroupPath: cg, RunAsUID: 1000, RunAsGID: 1000, Pressure: []PressureWatch{
		{Resource: "memory"},
		{Resource: "cpu", Threshold: 150 * time.Millisecond},
		{Resource: "io", Off: true},
	}}
	var uids []int
	calls := fakePressure(t, true, func(_ string, uid, gid int) error {
		uids = append(uids, uid, gid)
		return nil
	})
	got := pressureEnv(p, nil)
	want := []string{
		"MEMORY_PRESSURE_WATCH=" + cg + "/memory.pressure",
		"MEMORY_PRESSURE_WRITE=c29tZSAyMDAwMDAgMjAwMDAwMAA=",
		"CPU_PRESSURE_WATCH=" + cg + "/cpu.pressure",
		"CPU_PRESSURE_WRITE=c29tZSAxNTAwMDAgMjAwMDAwMAA=",
		"IO_PRESSURE_WATCH=/dev/null",
	}
	if !slices.Equal(got, want) {
		t.Errorf("env:\n got %q\nwant %q", got, want)
	}
	if !slices.Equal(*calls, []string{cg + "/memory.pressure", cg + "/cpu.pressure"}) {
		t.Errorf("chowned %q", *calls)
	}
	if !slices.Equal(uids, []int{1000, 1000, 1000, 1000}) {
		t.Errorf("owners %v, want the service's user", uids)
	}
}

// Root keeps the files root's: only the mode is set.
func TestPressureEnvRootKeepsOwner(t *testing.T) {
	var uids []int
	fakePressure(t, true, func(_ string, uid, gid int) error {
		uids = append(uids, uid, gid)
		return nil
	})
	pressureEnv(ExecParams{CgroupPath: "/cg", Pressure: []PressureWatch{{Resource: "memory"}}}, nil)
	if !slices.Equal(uids, []int{-1, -1}) {
		t.Errorf("owners %v, want -1 -1", uids)
	}
}

// A file that cannot be handed over is not announced: the service could
// not write its trigger.
func TestPressureEnvDropsAFileItCannotHandOver(t *testing.T) {
	fakePressure(t, true, func(path string, _, _ int) error {
		if path == "/cg/memory.pressure" {
			return fs.ErrNotExist
		}
		return nil
	})
	got := pressureEnv(ExecParams{CgroupPath: "/cg", Pressure: []PressureWatch{
		{Resource: "memory"}, {Resource: "io"},
	}}, nil)
	if len(got) != 2 || got[0] != "IO_PRESSURE_WATCH=/cg/io.pressure" {
		t.Errorf("env %q, want only io's pair", got)
	}
}

// Each variable stands alone, as in systemd: the service's own value
// wins over slinit's (Environment= overrides), and unset-environment
// removes one; the file is handed over all the same.
func TestPressureEnvVariablesStandAlone(t *testing.T) {
	calls := fakePressure(t, true, nil)
	mem := []PressureWatch{{Resource: "memory"}}
	got := pressureEnv(ExecParams{CgroupPath: "/cg", Pressure: mem}, []string{"MEMORY_PRESSURE_WRITE=custom"})
	if !slices.Equal(got, []string{"MEMORY_PRESSURE_WATCH=/cg/memory.pressure"}) {
		t.Errorf("own WRITE: env %q", got)
	}
	got = pressureEnv(ExecParams{CgroupPath: "/cg", Pressure: mem}, []string{"MEMORY_PRESSURE_WATCH=/elsewhere"})
	if !slices.Equal(got, []string{"MEMORY_PRESSURE_WRITE=c29tZSAyMDAwMDAgMjAwMDAwMAA="}) {
		t.Errorf("own WATCH: env %q", got)
	}
	got = pressureEnv(ExecParams{CgroupPath: "/cg", Pressure: append(mem, PressureWatch{Resource: "io", Off: true}),
		PressureUnset: []string{"MEMORY_PRESSURE_WATCH", "IO_PRESSURE_WATCH"}}, nil)
	if !slices.Equal(got, []string{"MEMORY_PRESSURE_WRITE=c29tZSAyMDAwMDAgMjAwMDAwMAA="}) {
		t.Errorf("unset-environment: env %q", got)
	}
	if len(*calls) != 3 {
		t.Errorf("chowned %q, want the file each time", *calls)
	}
}

// Without PSI in the kernel nothing is announced, not even /dev/null.
func TestPressureEnvWithoutPSI(t *testing.T) {
	calls := fakePressure(t, false, nil)
	if got := pressureEnv(ExecParams{CgroupPath: "/cg", Pressure: []PressureWatch{
		{Resource: "memory"}, {Resource: "io", Off: true},
	}}, nil); len(got) != 0 || len(*calls) != 0 {
		t.Errorf("env %q, calls %q", got, *calls)
	}
}

func TestPressureWritable(t *testing.T) {
	p := ExecParams{CgroupPath: "/cg", Pressure: []PressureWatch{{Resource: "memory"}, {Resource: "io", Off: true}}}
	if got := pressureWritable(p); got != nil {
		t.Errorf("without protect-control-groups: %q", got)
	}
	p.ProtectControlGroups = true
	if got := pressureWritable(p); !slices.Equal(got, []string{"/cg/memory.pressure"}) {
		t.Errorf("got %q", got)
	}
	args := wrapWithRunner(p)
	if !slices.Contains(args, "--pressure-path=/cg/memory.pressure") {
		t.Errorf("runner args %q lack the pressure path", args)
	}
}
