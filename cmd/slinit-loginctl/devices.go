package main

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The "Devices:" tree of seat-status, as loginctl's show_sysfs draws it: the
// devices udev tagged "seat" that are on the seat, each under the one it
// hangs off in sysfs. Read from sysfs and udev's database here, as loginctl
// does; the login manager is not asked.

// sysRoot and udevRunDir are sysfs and udev's runtime database. Variables
// for the tests.
var (
	sysRoot    = "/sys"
	udevRunDir = "/run/udev"
)

// seatDevice is a device of a seat.
type seatDevice struct {
	syspath string
	label   string // [MASTER] subsystem:name "what it calls itself"
}

// seatDevices lists the devices of a seat by their path in sysfs, a parent
// before its children.
func seatDevices(seat string) []seatDevice {
	tag := seat
	if seat == "seat0" {
		tag = "seat" // a device with no ID_SEAT is seat0's
	}
	if tag == "" || strings.ContainsRune(tag, '/') {
		return nil
	}
	ents, _ := os.ReadDir(filepath.Join(udevRunDir, "tags", tag))
	var out []seatDevice
	for _, e := range ents {
		on, tags := udevSeat(e.Name())
		if on != seat || !slices.Contains(tags, "seat") {
			continue
		}
		syspath := deviceSyspath(e.Name())
		if syspath == "" {
			continue
		}
		subsystem, err := os.Readlink(filepath.Join(syspath, "subsystem"))
		if err != nil {
			continue
		}
		// The kernel writes a "/" in a name as "!".
		label := filepath.Base(subsystem) + ":" + strings.ReplaceAll(filepath.Base(syspath), "!", "/")
		if slices.Contains(tags, "master-of-seat") {
			label = "[MASTER] " + label
		}
		for _, attr := range []string{"name", "id"} {
			if b, err := os.ReadFile(filepath.Join(syspath, attr)); err == nil {
				label += ` "` + strings.TrimRight(string(b), "\r\n") + `"`
				break
			}
		}
		out = append(out, seatDevice{syspath, label})
	}
	slices.SortFunc(out, func(a, b seatDevice) int { return cmp.Compare(a.syspath, b.syspath) })
	return out
}

// deviceSyspath is where in sysfs the device udev lists as id is: c226:0 and
// b11:0 are device numbers, +input:input3 a subsystem and a name. "" for one
// that has gone, and for any other kind, none of which is on a seat.
func deviceSyspath(id string) string {
	var links []string
	if nr, ok := strings.CutPrefix(id, "c"); ok {
		links = []string{filepath.Join(sysRoot, "dev/char", nr)}
	} else if nr, ok := strings.CutPrefix(id, "b"); ok {
		links = []string{filepath.Join(sysRoot, "dev/block", nr)}
	} else if s, ok := strings.CutPrefix(id, "+"); ok {
		sub, name, _ := strings.Cut(s, ":")
		if sub == "" || name == "" {
			return ""
		}
		links = []string{filepath.Join(sysRoot, "class", sub, name), filepath.Join(sysRoot, "bus", sub, "devices", name)}
	}
	for _, l := range links {
		if p, err := filepath.EvalSymlinks(l); err == nil {
			return p
		}
	}
	return ""
}

// udevSeat reads a device's seat, seat0 when udev set none, and the tags it
// has now from udev's database. systemd-udevd writes those as "Q:" and every
// tag the device ever had as "G:"; eudev writes "G:" only.
func udevSeat(id string) (seat string, tags []string) {
	seat = "seat0"
	b, err := os.ReadFile(filepath.Join(udevRunDir, "data", id))
	if err != nil {
		return seat, nil
	}
	var ever []string
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSuffix(line, "\n")
		if v, ok := strings.CutPrefix(line, "E:ID_SEAT="); ok && v != "" {
			seat = v
		} else if t, ok := strings.CutPrefix(line, "Q:"); ok {
			tags = append(tags, t)
		} else if t, ok := strings.CutPrefix(line, "G:"); ok {
			ever = append(ever, t)
		}
	}
	if tags == nil {
		tags = ever
	}
	return seat, tags
}

// deviceTree draws the devices, sorted as seatDevices sorts them, two lines
// for each: its path and its label.
func deviceTree(devs []seatDevice) []string {
	if len(devs) == 0 {
		return []string{"└─(none)"}
	}
	// What each device hangs off is the nearest path above its own that is
	// a device too, which the sorting has put before it, though not always
	// right before: a name such as "input3-x" may come in between.
	top := len(devs)
	under := make([][]int, len(devs)+1) // what hangs off each, and off none
	at := make(map[string]int, len(devs))
	for i, d := range devs {
		parent := top
		for p := d.syspath; parent == top; {
			cut := strings.LastIndexByte(p, '/')
			if cut < 0 {
				break
			}
			p = p[:cut]
			if j, ok := at[p]; ok {
				parent = j
			}
		}
		under[parent] = append(under[parent], i)
		// Two numbers of one path: the first has what is below.
		if _, ok := at[d.syspath]; !ok {
			at[d.syspath] = i
		}
	}
	out := make([]string, 0, 2*len(devs))
	var draw func(indent string, devices []int)
	draw = func(indent string, devices []int) {
		for n, i := range devices {
			branch, stem := "├─", "│ "
			if n == len(devices)-1 {
				branch, stem = "└─", "  "
			}
			out = append(out, indent+branch+devs[i].syspath, indent+stem+devs[i].label)
			draw(indent+stem, under[i])
		}
	}
	draw("", under[top])
	return out
}
