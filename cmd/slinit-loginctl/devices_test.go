package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// No test reads the host's devices.
func TestMain(m *testing.M) {
	sysRoot, udevRunDir = "/dev/null/sys", "/dev/null/udev"
	os.Exit(m.Run())
}

// seat-status ends with the seat's devices as loginctl draws them: the ones
// udev tags "seat" now, on this seat, below the device they hang off.
func TestSeatStatusDevices(t *testing.T) {
	origSys, origUdev := sysRoot, udevRunDir
	t.Cleanup(func() { sysRoot, udevRunDir = origSys, origUdev })
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sysRoot, udevRunDir = filepath.Join(dir, "sys"), filepath.Join(dir, "udev")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
	}
	// device makes one: its path below devices/, how udev and sysfs name
	// it, its attributes, and its database entry.
	device := func(path, id, from, subsystem, attr, val, db string, tags ...string) {
		p := filepath.Join(sysRoot, "devices", path)
		write(filepath.Join(p, "uevent"), "")
		link("../class/"+subsystem, filepath.Join(p, "subsystem"))
		link(p, filepath.Join(sysRoot, from))
		if attr != "" {
			write(filepath.Join(p, attr), val+"\n")
		}
		write(filepath.Join(udevRunDir, "data", id), db)
		for _, tag := range tags {
			write(filepath.Join(udevRunDir, "tags", tag, id), "")
		}
	}
	device("pci0/card1", "c226:1", "dev/char/226:1", "drm", "", "", "I:1\nG:seat\nG:master-of-seat\nQ:seat\nQ:master-of-seat\n", "seat")
	device("pci0/card1/card1-DP-1", "+drm:card1-DP-1", "class/drm/card1-DP-1", "drm", "", "", "G:seat\nQ:seat\n", "seat")
	device("pci0/card1-x", "c226:2", "dev/char/226:2", "drm", "", "", "G:seat\n", "seat") // eudev
	device("usb1/input/input3", "+input:input3", "class/input/input3", "input", "name", "A\tKeyboard", "G:seat\nQ:seat\n", "seat")
	device("usb1/sound/card0", "+sound:card0", "bus/sound/devices/card0", "sound", "id", "PCH", "E:ID_SEAT=seat0\nQ:seat\n", "seat")
	device("block/cciss!c0", "b11:0", "dev/block/11:0", "block", "", "", "G:seat\nQ:seat\n", "seat")
	// Not seat0's: no longer tagged, and another seat's.
	device("usb1/old", "c1:1", "dev/char/1:1", "mem", "", "", "G:seat\nQ:uaccess\n", "seat")
	device("usb2/input/input9", "+input:input9", "class/input/input9", "input", "name", "Other", "E:ID_SEAT=seat1\nQ:seat\nQ:seat1\n", "seat", "seat1")
	write(filepath.Join(udevRunDir, "tags/seat/+input:gone"), "")
	write(filepath.Join(udevRunDir, "data/+input:gone"), "Q:seat\n")

	d := sysRoot + "/devices/"
	want := "seat0\nSessions: *c2 c5\n Devices:\n" +
		"          ├─" + d + "block/cciss!c0\n" +
		"          │ block:cciss/c0\n" +
		"          ├─" + d + "pci0/card1\n" +
		"          │ [MASTER] drm:card1\n" +
		"          │ └─" + d + "pci0/card1/card1-DP-1\n" +
		"          │   drm:card1-DP-1\n" +
		"          ├─" + d + "pci0/card1-x\n" +
		"          │ drm:card1-x\n" +
		"          ├─" + d + "usb1/input/input3\n" +
		"          │ input:input3 \"A\\x09Keyboard\"\n" +
		"          └─" + d + "usb1/sound/card0\n" +
		"            sound:card0 \"PCH\"\n"
	if got := run(t, newFakeBus(), "seat-status"); got != want {
		t.Errorf("seat-status:\n%s\nwant:\n%s", got, want)
	}
	if got := seatDevices("seat1"); len(got) != 1 || got[0].label != `input:input9 "Other"` {
		t.Errorf("seat1 has %q", got)
	}
}

// deviceTreeByFilter draws the tree the plain way, going through all the
// devices left for each: what deviceTree has to come to.
func deviceTreeByFilter(devs []seatDevice) []string {
	if len(devs) == 0 {
		return []string{"└─(none)"}
	}
	var out []string
	for len(devs) > 0 {
		d := devs[0]
		var under, rest []seatDevice
		for _, o := range devs[1:] {
			if strings.HasPrefix(o.syspath, d.syspath+"/") {
				under = append(under, o)
			} else {
				rest = append(rest, o)
			}
		}
		branch, stem := "├─", "│ "
		if len(rest) == 0 {
			branch, stem = "└─", "  "
		}
		out = append(out, branch+d.syspath, stem+d.label)
		if len(under) > 0 {
			for _, l := range deviceTreeByFilter(under) {
				out = append(out, stem+l)
			}
		}
		devs = rest
	}
	return out
}

// devicesAt makes devices of paths, sorted as seatDevices sorts them.
func devicesAt(paths []string) []seatDevice {
	paths = slices.Sorted(slices.Values(paths))
	devs := make([]seatDevice, len(paths))
	for i, p := range paths {
		devs[i] = seatDevice{p, fmt.Sprint("label ", i)}
	}
	return devs
}

func TestDeviceTreeSameAsByFilter(t *testing.T) {
	check := func(what string, paths []string) {
		t.Helper()
		devs := devicesAt(paths)
		if got, want := deviceTree(devs), deviceTreeByFilter(devs); !slices.Equal(got, want) {
			t.Fatalf("%s: %q:\n%s\nwant:\n%s", what, paths, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	check("none", nil)
	check("names in between", []string{"/s/a/b", "/s/a/b/c", "/s/a/b-c", "/s/a/b-c/d", "/s/a/bc", "/s/a/b.c", "/s/a/b/c/d"})
	// Without their parent "/s/a", "/s/a-x" goes before "/s/a/b".
	check("no parent", []string{"/s/a/b", "/s/a-x", "/s/a/b/c", "/s/a0"})
	check("one path twice", []string{"/s/a", "/s/a", "/s/a/b", "/s/a/b", "/s/a/b/c", "/s/a-b"})

	rnd := rand.New(rand.NewSource(1))
	names := []string{"a", "b", "b-c", "bc", "b.c", "b!c", "b0", "ab"}
	for range 5000 {
		var paths []string
		depth, chance := 1+rnd.Intn(8), rnd.Intn(4)
		for range rnd.Intn(40) {
			p := "/sys"
			for range 1 + rnd.Intn(depth) {
				p += "/" + names[rnd.Intn(len(names))]
				if rnd.Intn(4) < chance {
					paths = append(paths, p) // a parent, more or less often
				}
			}
			paths = append(paths, p)
		}
		check("random", paths)
	}
}

// Every device was compared with all those not drawn yet: 20,000 on one seat
// took 22 seconds.
func TestDeviceTreeCostLinear(t *testing.T) {
	const n = 1000
	cost := func(n int, path func(int) string) time.Duration {
		paths := make([]string, n)
		for i := range paths {
			paths[i] = path(i)
		}
		devs := devicesAt(paths)
		begin := time.Now()
		if got := len(deviceTree(devs)); got != 2*n {
			t.Fatalf("%d lines for %d devices", got, n)
		}
		return time.Since(begin)
	}
	for what, path := range map[string]func(int) string{
		"side by side": func(i int) string { return fmt.Sprintf("/sys/devices/d%06d", i) },
		"four under each": func(i int) string {
			if i%5 == 0 {
				return fmt.Sprintf("/sys/devices/d%06d", i)
			}
			return fmt.Sprintf("/sys/devices/d%06d/input/input%d", i-i%5, i)
		},
	} {
		small, big := time.Duration(1<<62), time.Duration(1<<62)
		for range 7 {
			small = min(small, cost(n, path))
			big = min(big, cost(4*n, path))
		}
		if ratio := float64(big) / float64(small); ratio > 9 {
			t.Errorf("%s: 4 times the devices cost %.1f times the tree, want about 4", what, ratio)
		}
	}
}
