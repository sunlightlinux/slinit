package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/hostname"
	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// world is a scratch machine: /etc and DMI files in a temp tree, a fake
// kernel hostname, and a polkit that answers as told and remembers what it
// was asked. Nothing here reads or changes the real hostname.
type world struct {
	t      *testing.T
	root   string
	s      *server
	allow  bool
	asked  []string
	prompt []bool // whether each question allowed a prompt
	kernel string
}

func (w *world) write(path, content string) {
	w.t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, root: t.TempDir(), allow: true, kernel: "boot-name"}
	p := func(rel string) string { return filepath.Join(w.root, rel) }
	for ptr, v := range map[*string]string{
		&hostname.HostnamePath:           p("etc/hostname"),
		&hostname.MachineInfoPath:        p("etc/machine-info"),
		&hostname.OSReleasePath:          p("etc/os-release"),
		&hostname.MachineIDPath:          p("etc/machine-id"),
		&hostname.BootIDPath:             p("proc/boot_id"),
		&hostname.DMISysVendorPath:       p("dmi/sys_vendor"),
		&hostname.DMIProductNamePath:     p("dmi/product_name"),
		&hostname.DMIChassisTypePath:     p("dmi/chassis_type"),
		&hostname.DMIBiosVendorPath:      p("dmi/bios_vendor"),
		&hostname.DMIBiosVersionPath:     p("dmi/bios_version"),
		&hostname.DMIBiosDatePath:        p("dmi/bios_date"),
		&hostname.DMIProductSKUPath:      p("dmi/product_sku"),
		&hostname.DMIProductVersionPath:  p("dmi/product_version"),
		&hostname.DMIChassisAssetTagPath: p("dmi/chassis_asset_tag"),
		&hostname.DMIProductUUIDPath:     p("dmi/product_uuid"),
		&hostname.DMIProductSerialPath:   p("dmi/product_serial"),
		&hostname.DMIBoardSerialPath:     p("dmi/board_serial"),
		&hostname.VSockDevicePath:        p("dev/vsock"),
		&hostname.Proc1EnvironPath:       p("proc/1/environ"),
		&hostname.Proc1CgroupPath:        p("proc/1/cgroup"),
		&hostname.ProcCPUInfoPath:        p("proc/cpuinfo"),
		&hostname.ACPIProfilePath:        p("acpi/pm_profile"),
		&hostname.DTChassisPath:          p("dt/chassis-type"),
	} {
		old := *ptr
		*ptr = v
		t.Cleanup(func() { *ptr = old })
	}
	oldK, oldSet := hostname.KernelHostname, hostname.SetKernelHostname
	hostname.KernelHostname = func() string { return w.kernel }
	hostname.SetKernelHostname = func(n string) (bool, error) {
		if w.kernel == n {
			return false, nil
		}
		w.kernel = n
		return true, nil
	}
	t.Cleanup(func() { hostname.KernelHostname, hostname.SetKernelHostname = oldK, oldSet })

	w.write(p("etc/os-release"), "NAME=\"Sunlight Linux\"\nPRETTY_NAME=\"Sunlight Linux\"\nDEFAULT_HOSTNAME=sunlight\nHOME_URL=\"https://example.org/\"\nSUPPORT_END=2030-01-31\n")
	w.write(p("etc/machine-id"), "0123456789abcdef0123456789abcdef\n")
	w.write(p("dmi/sys_vendor"), "LENOVO\n")
	w.write(p("dmi/product_name"), "21AH\n")
	w.write(p("dmi/bios_version"), "N3MET18W (1.17 )\n")
	w.write(p("dmi/bios_date"), "05/23/2024\n")
	w.write(p("dmi/product_uuid"), "4c4c4544-0042-3510-8048-b7c04f565431\n")
	w.write(p("dmi/product_serial"), "PF3ABCDE\n")

	w.s = newServer(nil, &polkit.Checker{
		UID: func(dbus.Sender) (uint32, error) { return 1000, nil },
		Check: func(_ dbus.Sender, action string, _ map[string]string, i bool) (bool, bool, error) {
			w.asked, w.prompt = append(w.asked, action), append(w.prompt, i)
			return w.allow, !w.allow, nil
		},
	})
	return w
}

func errName(e *dbus.Error) string {
	if e == nil {
		return ""
	}
	return e.Name
}

func prop(t *testing.T, s *server, name string) any {
	t.Helper()
	v, ok := s.property(name)
	if !ok {
		t.Fatalf("no property %s", name)
	}
	return v.Value()
}

func TestHostnameValidationIsSystemds(t *testing.T) {
	for name, want := range map[string]bool{
		"sunlight": true, "localhost": true, "a.b-c.d": true, "x": true,
		"a.-b": false, "a-.b": false, "-a": false, "a-": false, "a..b": false,
		"a.": false, ".a": false, "a_b": false, "": false, strings.Repeat("a", 65): false,
	} {
		if got := hostname.Valid(name); got != want {
			t.Errorf("Valid(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSetStaticHostname(t *testing.T) {
	w := newWorld(t)
	if got := errName(w.s.SetStaticHostname(":1.9", dbus.Message{}, "a.-b", true)); got != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("invalid name: %q", got)
	}
	w.allow = false
	if errName(w.s.SetStaticHostname(":1.9", dbus.Message{}, "desk", true)) == "" || hostname.ReadStatic() != "" {
		t.Fatal("a refused request wrote /etc/hostname")
	}
	w.allow = true
	if err := w.s.SetStaticHostname(":1.9", dbus.Message{}, "desk", true); err != nil {
		t.Fatal(err)
	}
	if hostname.ReadStatic() != "desk" || w.kernel != "desk" {
		t.Errorf("static=%q kernel=%q, want both desk", hostname.ReadStatic(), w.kernel)
	}
	if prop(t, w.s, "HostnameSource") != "static" || w.asked[len(w.asked)-1] != iface+".set-static-hostname" {
		t.Errorf("source %v, asked %v", prop(t, w.s, "HostnameSource"), w.asked)
	}
	n := len(w.asked)
	if err := w.s.SetStaticHostname(":1.9", dbus.Message{}, "desk", true); err != nil || len(w.asked) != n {
		t.Error("setting the same static name must not ask polkit")
	}
	// An empty name removes /etc/hostname; the kernel falls back to the
	// default, os-release's DEFAULT_HOSTNAME.
	if err := w.s.SetStaticHostname(":1.9", dbus.Message{}, "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hostname.HostnamePath); !os.IsNotExist(err) {
		t.Error("/etc/hostname not removed")
	}
	if w.kernel != "sunlight" || prop(t, w.s, "HostnameSource") != "default" {
		t.Errorf("kernel=%q source=%v, want sunlight/default", w.kernel, prop(t, w.s, "HostnameSource"))
	}
}

// The transient name only takes effect while /etc/hostname names none.
func TestSetHostnameIsTransient(t *testing.T) {
	w := newWorld(t)
	if err := w.s.SetHostname(":1.9", dbus.Message{}, "dhcp-name", true); err != nil {
		t.Fatal(err)
	}
	if w.kernel != "dhcp-name" || prop(t, w.s, "HostnameSource") != "transient" {
		t.Errorf("kernel=%q source=%v", w.kernel, prop(t, w.s, "HostnameSource"))
	}
	w.write(hostname.HostnamePath, "# comment\n\nfixed\n")
	if err := w.s.SetHostname(":1.9", dbus.Message{}, "other", true); err != nil {
		t.Fatal(err)
	}
	if w.kernel != "fixed" || prop(t, w.s, "HostnameSource") != "static" {
		t.Errorf("with a static name the transient one is ignored: kernel=%q", w.kernel)
	}
	if w.asked[0] != iface+".set-hostname" {
		t.Errorf("asked %v", w.asked)
	}
}

func TestMachineInfoSetters(t *testing.T) {
	w := newWorld(t)
	if err := w.s.SetPrettyHostname(":1.9", dbus.Message{}, "Ionut's \"Desk\"", true); err != nil {
		t.Fatal(err)
	}
	if prop(t, w.s, "PrettyHostname") != "Ionut's \"Desk\"" {
		t.Errorf("pretty = %v", prop(t, w.s, "PrettyHostname"))
	}
	if w.asked[0] != iface+".set-static-hostname" {
		t.Errorf("the pretty name uses the static hostname's action, asked %v", w.asked)
	}
	for _, c := range []struct {
		set  func(string) *dbus.Error
		bad  string
		good string
		prop string
	}{
		{func(v string) *dbus.Error { return w.s.SetChassis(":1.9", dbus.Message{}, v, true) }, "spaceship", "laptop", "Chassis"},
		{func(v string) *dbus.Error { return w.s.SetIconName(":1.9", dbus.Message{}, v, true) }, "../etc/x", "computer-desk", "IconName"},
		{func(v string) *dbus.Error { return w.s.SetDeployment(":1.9", dbus.Message{}, v, true) }, "prod env", "production", "Deployment"},
		{func(v string) *dbus.Error { return w.s.SetLocation(":1.9", dbus.Message{}, v, true) }, "line\nbreak", "Rack 4, \"top\"", "Location"},
	} {
		if got := errName(c.set(c.bad)); got != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("%s %q: %q", c.prop, c.bad, got)
		}
		if err := c.set(c.good); err != nil {
			t.Fatalf("%s %q: %v", c.prop, c.good, err)
		}
		if prop(t, w.s, c.prop) != c.good {
			t.Errorf("%s = %v, want %q", c.prop, prop(t, w.s, c.prop), c.good)
		}
	}
	if last := w.asked[len(w.asked)-1]; last != iface+".set-machine-info" {
		t.Errorf("asked %s", last)
	}
	// An empty value removes the field.
	if err := w.s.SetLocation(":1.9", dbus.Message{}, "", true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(hostname.MachineInfoPath); strings.Contains(string(b), "LOCATION") {
		t.Errorf("LOCATION left in machine-info:\n%s", b)
	}
}

func TestProperties(t *testing.T) {
	w := newWorld(t)
	w.write(hostname.MachineInfoPath, "CHASSIS=laptop\nHARDWARE_MODEL=\"ThinkPad X1\"\n")
	for name, want := range map[string]any{
		"IconName":                  "computer-laptop",
		"Chassis":                   "laptop",
		"HardwareVendor":            "LENOVO",
		"HardwareModel":             "ThinkPad X1", // machine-info overrides DMI
		"FirmwareVersion":           "N3MET18W (1.17 )",
		"OperatingSystemPrettyName": "Sunlight Linux",
		"HomeURL":                   "https://example.org/",
		"DefaultHostname":           "sunlight",
		"StaticHostname":            "",
		"Hostname":                  "boot-name",
		"HardwareSKU":               "",
	} {
		if got := prop(t, w.s, name); got != want {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	if prop(t, w.s, "FirmwareDate").(uint64) == math.MaxUint64 || prop(t, w.s, "OperatingSystemSupportEnd").(uint64) == math.MaxUint64 {
		t.Error("known dates reported as unknown")
	}
	os.Remove(hostname.DMIBiosDatePath)
	if prop(t, w.s, "FirmwareDate").(uint64) != math.MaxUint64 {
		t.Error("an unknown firmware date must be UINT64_MAX, as systemd reports it")
	}
	if id := prop(t, w.s, "MachineID").([]byte); len(id) != 16 || id[0] != 0x01 {
		t.Errorf("MachineID = %x", id)
	}
	if b := prop(t, w.s, "BootID").([]byte); len(b) != 0 {
		t.Errorf("a missing boot_id must be an empty array, got %x", b)
	}
	if prop(t, w.s, "VSockCID") != uint32(0xffffffff) {
		t.Error("no vsock: VSockCID must be VMADDR_CID_ANY")
	}
	all, _ := w.s.svc.Properties().GetAll(iface)
	if len(all) != len(properties) {
		t.Errorf("GetAll has %d of %d properties", len(all), len(properties))
	}
}

func TestTags(t *testing.T) {
	w := newWorld(t)
	if got := errName(w.s.SetTags(":1.9", dbus.Message{}, []string{"-bad"})); got != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("invalid tag: %q", got)
	}
	if err := w.s.SetTags(":1.9", dbus.Message{}, []string{"role=web", "gpu", "role=db"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(prop(t, w.s, "Tags").([]string), ","); got != "gpu,role=db" {
		t.Errorf("tags %q: dedup by key, last value wins, sorted", got)
	}
	if err := w.s.AddAndRemoveTags(":1.9", dbus.Message{}, []string{"site=bucharest"}, []string{"ro*"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(prop(t, w.s, "Tags").([]string), ","); got != "gpu,site=bucharest" {
		t.Errorf("tags %q", got)
	}
	if mi, _ := hostname.LoadMachineInfo(); mi.Get("TAGS") != "gpu:site=bucharest" {
		t.Errorf("TAGS in machine-info = %q", mi.Get("TAGS"))
	}
}

func TestPrivilegedReads(t *testing.T) {
	w := newWorld(t)
	w.allow = false
	if _, err := w.s.GetProductUUID(":1.9", dbus.Message{}, false); errName(err) != "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired" {
		t.Errorf("refused UUID: %v", err)
	}
	d, err := w.s.Describe(":1.9", dbus.Message{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d, "PF3ABCDE") || strings.Contains(d, "ProductUUID") {
		t.Errorf("unprivileged Describe leaks the serial or UUID: %s", d)
	}
	w.allow = true
	u, err := w.s.GetProductUUID(":1.9", dbus.Message{}, true)
	if err != nil || len(u) != 16 || u[0] != 0x4c {
		t.Fatalf("UUID %x %v", u, err)
	}
	if v, err := w.s.GetHardwareSerial(":1.9", dbus.Message{}); err != nil || v != "PF3ABCDE" {
		t.Errorf("serial %q %v", v, err)
	}
	d, _ = w.s.Describe(":1.9", dbus.Message{})
	var m map[string]any
	if err := json.Unmarshal([]byte(d), &m); err != nil {
		t.Fatal(err)
	}
	if m["HardwareSerial"] != "PF3ABCDE" || m["MachineID"] != "0123456789abcdef0123456789abcdef" || m["OperatingSystemHomeURL"] != "https://example.org/" {
		t.Errorf("privileged Describe: %v", m)
	}
	os.Remove(hostname.DMIProductUUIDPath)
	if _, err := w.s.GetProductUUID(":1.9", dbus.Message{}, true); errName(err) != iface+".NoProductUUID" {
		t.Errorf("no UUID: %v", err)
	}
	if _, err := w.s.GetMachineInfo("NOPE"); errName(err) != iface+".FieldNotSet" {
		t.Errorf("GetMachineInfo unset: %v", err)
	}
	if _, err := w.s.GetMachineInfo("bad-name"); errName(err) != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("GetMachineInfo bad name: %v", err)
	}
}

// Every action asked must be declared by the shipped policy, and every
// declared one asked.
func TestPolicyDeclaresEveryActionAsked(t *testing.T) {
	b, err := os.ReadFile("../../data/polkit-1/actions/org.freedesktop.hostname1.policy")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`<action id="([^"]+)">`).FindAllStringSubmatch(string(b), -1) {
		declared[m[1]] = true
	}
	w := newWorld(t)
	w.s.SetHostname(":1.9", dbus.Message{}, "a", true)
	w.s.SetStaticHostname(":1.9", dbus.Message{}, "b", true)
	w.s.SetChassis(":1.9", dbus.Message{}, "server", true)
	w.s.GetProductUUID(":1.9", dbus.Message{}, true)
	w.s.GetHardwareSerial(":1.9", dbus.Message{})
	w.s.Describe(":1.9", dbus.Message{})
	asked := map[string]bool{}
	for _, a := range w.asked {
		asked[a] = true
		if !declared[a] {
			t.Errorf("daemon asks %s, which the policy does not declare", a)
		}
	}
	for a := range declared {
		if !asked[a] {
			t.Errorf("policy declares %s, which the daemon never asks", a)
		}
	}
}

// What the firmware and the files hold reaches the bus as systemd's daemon
// reports it. A field that is not UTF-8 cannot be sent at all: it used to
// fail GetAll, so GNOME's About panel showed nothing.
func TestPropertiesFromOddSources(t *testing.T) {
	w := newWorld(t)
	p := func(rel string) string { return filepath.Join(w.root, rel) }
	w.write(p("dmi/sys_vendor"), "Acm\xe9 \xff\n")
	w.write(p("dmi/bios_vendor"), "a\x01b\n")
	w.write(p("dmi/product_sku"), "21AH\n")
	w.write(p("dmi/product_version"), "21AH\n")
	w.write(p("etc/machine-info"), "LOCATION=\"caf\xe9\"\nDEPLOYMENT=prod\n")
	w.write(p("etc/os-release"), "NAME=Sunlight\nANSI_COLOR=\"0;33\"\n")
	for name, want := range map[string]string{
		"HardwareVendor": "", "FirmwareVendor": "", "HardwareModel": "21AH",
		"HardwareSKU": "", "HardwareVersion": "", "Location": "", "Deployment": "prod",
		"OperatingSystemPrettyName": "Sunlight", "OperatingSystemFancyName": "\x1b[0;33mSunlight",
	} {
		if got := prop(t, w.s, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for _, pr := range properties {
		if s, ok := prop(t, w.s, pr.Name).(string); ok && !utf8.ValidString(s) {
			t.Errorf("%s is not UTF-8: %q", pr.Name, s)
		}
	}
	w.write(p("dmi/product_sku"), "SKU1\n")
	w.write(p("dmi/product_version"), "ThinkPad T14\n")
	if prop(t, w.s, "HardwareSKU") != "SKU1" || prop(t, w.s, "HardwareVersion") != "ThinkPad T14" {
		t.Error("a SKU or version of its own was dropped")
	}
}

func TestChassisSources(t *testing.T) {
	for _, c := range []struct{ vendor, product, bios, dmi, acpi, dt, want string }{
		{"LENOVO", "21AH", "", "10", "1", "", "laptop"},
		{"ACME", "Mini", "", "35", "", "", "desktop"},
		{"ACME", "Gate", "", "34", "", "", "embedded"},
		{"ACME", "Other", "", "1", "2", "", "laptop"}, // DMI says "Other"
		{"ACME", "Other", "", "2", "8", "", "tablet"},
		{"", "", "", "", "", "handset\x00", "handset"},
		{"", "", "", "", "", "toaster\x00", ""},
		{"Microsoft Corporation", "Surface Pro 7", "", "9", "", "", "laptop"},
		{"Microsoft Corporation", "Virtual Machine", "", "3", "", "", "vm"},
		{"Acme", "VM", "Hyper-V UEFI Release v4.1", "3", "", "", "vm"},
	} {
		w := newWorld(t)
		for f, v := range map[string]string{"dmi/sys_vendor": c.vendor, "dmi/product_name": c.product,
			"dmi/bios_version": c.bios, "dmi/chassis_type": c.dmi, "acpi/pm_profile": c.acpi, "dt/chassis-type": c.dt} {
			w.write(filepath.Join(w.root, f), v+"\n")
		}
		if got := prop(t, w.s, "Chassis"); got != c.want {
			t.Errorf("%+v: Chassis %q", c, got)
		}
	}
}

// The methods without an "interactive" argument take it from the message's
// own flag, as sd-bus does; they always refused to prompt.
func TestMessageFlagAllowsAPrompt(t *testing.T) {
	w := newWorld(t)
	for _, flags := range []dbus.Flags{0, dbus.FlagAllowInteractiveAuthorization} {
		w.prompt = nil
		m := dbus.Message{Flags: flags}
		_ = w.s.SetTags(":1.9", m, []string{"web", "f=" + string(rune('0'+flags))})
		_ = w.s.AddAndRemoveTags(":1.9", m, []string{"db"}, nil)
		_, _ = w.s.GetHardwareSerial(":1.9", m)
		_, _ = w.s.Describe(":1.9", m)
		_ = w.s.AddAndRemoveTags(":1.9", m, nil, []string{"db"})
		if len(w.prompt) != 5 {
			t.Fatalf("flags %v: polkit asked %d times, want 5", flags, len(w.prompt))
		}
		for i, p := range w.prompt {
			if p != (flags != 0) {
				t.Errorf("flags %v, question %d: prompt allowed %v", flags, i, p)
			}
		}
	}
}

// hostname(1) and slinit-hostnamectl change the kernel's name without this
// daemon, which went on saying where the one it had set came from.
func TestHostnameSourceAfterAnOutsideChange(t *testing.T) {
	w := newWorld(t)
	if err := w.s.SetStaticHostname(":1.9", dbus.Message{}, "desk", true); err != nil {
		t.Fatal(err)
	}
	if got := prop(t, w.s, "HostnameSource"); got != "static" {
		t.Errorf("source %q, want static", got)
	}
	w.kernel = "dhcp-7"
	if got := prop(t, w.s, "HostnameSource"); got != "transient" {
		t.Errorf("source %q after sethostname(2), want transient", got)
	}
}

// The prompt flag of the call itself is enough, with a method's own
// argument at false: busctl sets it.
func TestPromptFlagOfTheMessage(t *testing.T) {
	for _, flags := range []dbus.Flags{0, dbus.FlagAllowInteractiveAuthorization} {
		w, m := newWorld(t), dbus.Message{Flags: flags}
		_ = w.s.SetHostname(":1.9", m, "n1", false)
		_ = w.s.SetStaticHostname(":1.9", m, "n2", false)
		_ = w.s.SetPrettyHostname(":1.9", m, "N 2", false)
		_ = w.s.SetIconName(":1.9", m, "pc", false)
		_ = w.s.SetChassis(":1.9", m, "vm", false)
		_ = w.s.SetDeployment(":1.9", m, "prod", false)
		_ = w.s.SetLocation(":1.9", m, "Rack", false)
		_, _ = w.s.GetProductUUID(":1.9", m, false)
		want := flags != 0
		if len(w.prompt) != 8 {
			t.Fatalf("%d questions for polkit: %v", len(w.prompt), w.asked)
		}
		for i, got := range w.prompt {
			if got != want {
				t.Errorf("flags %d, %s: prompt %v, want %v", flags, w.asked[i], got, want)
			}
		}
	}
}
