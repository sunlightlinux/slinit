package bootmode

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// dmiStruct builds one SMBIOS structure with body after its header.
func dmiStruct(typ byte, body []byte, strs ...string) []byte {
	b := append([]byte{typ, byte(4 + len(body)), 0x34, 0x12}, body...)
	for _, s := range strs {
		b = append(append(b, s...), 0)
	}
	if len(strs) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}

func dmiTable(t *testing.T, structs ...[]byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "DMI")
	if err := os.WriteFile(p, bytes.Join(structs, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func fwCfg(t *testing.T, creds map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for n, v := range creds {
		if err := os.Mkdir(filepath.Join(dir, n), 0o755); err != nil {
			t.Fatal(err)
		}
		for f, c := range map[string]string{"raw": v, "size": strconv.Itoa(len(v)) + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, n, f), []byte(c), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// collected is name=value@from of each credential, and the warnings.
func collected(src CredentialSources) (got, warns string) {
	var g, w []string
	for _, c := range SystemCredentials(src, func(m string) { w = append(w, m) }) {
		g = append(g, c.Name+"="+string(c.Data)+"@"+c.From)
	}
	return strings.Join(g, " "), strings.Join(w, "\n")
}

func TestSystemCredentialsCmdline(t *testing.T) {
	for _, c := range []struct{ name, cmdline, want, warn string }{
		{"none", "root=/dev/sda1 quiet", "", ""},
		{"text", "systemd.set_credential=a:b:c=d quiet", "a=b:c=d@kernel command line", ""},
		{"dashes and quotes", `systemd.set-credential="a:two words" x`, "a=two words@kernel command line", ""},
		{"base64", "systemd.set_credential_binary=a:aGk= systemd.set_credential_binary=b:aGk", "a=hi@kernel command line b=hi@kernel command line", ""},
		{"empty value", "systemd.set_credential=a:", "a=@kernel command line", ""},
		{"first of a name", "systemd.set_credential=a:1 systemd.set_credential=a:2", "a=1@kernel command line", ""},
		{"no colon", "systemd.set_credential=s3cret", "", `no ":"`},
		{"no value", "systemd.set_credential", "", `no ":"`},
		{"bad name", "systemd.set_credential=../x:s3cret", "", "not a valid credential name"},
		{"bad base64", "systemd.set_credential_binary=a:s3cret!", "", "not Base64"},
		{"in another word", `x="systemd.set_credential=a:b"`, "", ""},
	} {
		got, warn := collected(CredentialSources{Cmdline: c.cmdline})
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if (warn == "") != (c.warn == "") || !strings.Contains(warn, c.warn) {
			t.Errorf("%s: warned %q, want %q", c.name, warn, c.warn)
		}
		if strings.Contains(warn, "s3cret") {
			t.Errorf("%s: the value is in the warning: %q", c.name, warn)
		}
	}
}

func TestSystemCredentialsSMBIOS(t *testing.T) {
	bios := dmiStruct(0, []byte{1, 2, 0, 0}, "io.systemd.credential:notoem=x")
	oem := dmiStruct(11, []byte{4}, "vendor", "io.systemd.credential:a=b=c", "io.systemd.credential.binary:bin=AAE=", "io.systemd.credential:bad")
	oem2 := dmiStruct(11, []byte{1}, "io.systemd.credential:z=last")
	end := dmiStruct(127, nil)
	late := dmiStruct(11, []byte{1}, "io.systemd.credential:late=x")

	got, warn := collected(CredentialSources{DMITable: dmiTable(t, bios, dmiStruct(32, []byte{0}), oem, oem2, end, late)})
	if want := "a=b=c@SMBIOS bin=\x00\x01@SMBIOS z=last@SMBIOS"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if !strings.Contains(warn, `no "="`) {
		t.Errorf("warnings: %q", warn)
	}
	// Cut short anywhere, it is read as far as it goes, and no further.
	whole := bytes.Join([][]byte{bios, oem, oem2, end}, nil)
	for n := range whole {
		oemStrings(whole[:n])
	}
	if got, warn := collected(CredentialSources{DMITable: "/nonexistent/DMI", FwCfgDir: "/nonexistent"}); got != "" || warn != "" {
		t.Errorf("no firmware tables: %q, %q", got, warn)
	}
}

// fw_cfg, SMBIOS, command line, the first of a name wins; the filter is
// for the first two only.
func TestSystemCredentialsOrderAndFilter(t *testing.T) {
	fw := fwCfg(t, map[string]string{"a": "fw", "net.x": "fw"})
	dmi := dmiTable(t, dmiStruct(11, []byte{1}, "io.systemd.credential:a=smb", "io.systemd.credential:b=smb", "io.systemd.credential:net.y=smb"))
	const set = "systemd.set_credential=a:cmd systemd.set_credential=c:cmd"
	for _, c := range []struct{ filter, want string }{
		{"", "a=fw@fw_cfg net.x=fw@fw_cfg b=smb@SMBIOS net.y=smb@SMBIOS c=cmd@kernel command line"},
		{" systemd.import_credentials_filter=net.*", "net.x=fw@fw_cfg net.y=smb@SMBIOS a=cmd@kernel command line c=cmd@kernel command line"},
		{" systemd.import_credentials_filter=b systemd.import_credentials_filter=a", "a=fw@fw_cfg b=smb@SMBIOS c=cmd@kernel command line"},
		{" systemd.import_credentials_filter=b systemd.import_credentials_filter= systemd.import_credentials_filter=a", "a=fw@fw_cfg c=cmd@kernel command line"},
		{" systemd.import_credentials_filter=[!an]*", "b=smb@SMBIOS a=cmd@kernel command line c=cmd@kernel command line"},
		{" systemd.import_credentials_filter=[[:lower:]]", "a=fw@fw_cfg b=smb@SMBIOS c=cmd@kernel command line"},
		{" systemd.import_credentials_filter=a,\\", "a=cmd@kernel command line c=cmd@kernel command line"}, // no pattern: refused
		{" systemd.import_credentials_filter=[", "a=cmd@kernel command line c=cmd@kernel command line"},
	} {
		if got, _ := collected(CredentialSources{Cmdline: set + c.filter, FwCfgDir: fw, DMITable: dmi}); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.filter, got, c.want)
		}
	}
}

// A size that does not match what raw gives leaves the credential out; one
// too large does not take the others with it.
func TestSystemCredentialsLimits(t *testing.T) {
	fw := fwCfg(t, map[string]string{"big": strings.Repeat("x", systemCredentialsMax), "cut": "abc", "ok": "v"})
	if err := os.WriteFile(filepath.Join(fw, "cut", "size"), []byte("4"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, warn := collected(CredentialSources{FwCfgDir: fw, Cmdline: "systemd.set_credential=more:v"})
	if strings.Contains(got, "cut=") || !strings.HasPrefix(got, "big=") || strings.Contains(got, "ok=") {
		t.Errorf("got %.40q...", got)
	}
	for _, w := range []string{"read 3 bytes of 4", `"ok" from fw_cfg: over`, `"more" from kernel command line: over`} {
		if !strings.Contains(warn, w) {
			t.Errorf("warnings %q lack %q", warn, w)
		}
	}
	// Small ones are counted as the page each takes.
	many := map[string]string{}
	for i := range 300 {
		many["c"+strconv.Itoa(i)] = "v"
	}
	orig := pageSize
	t.Cleanup(func() { pageSize = orig })
	for _, pageSize = range []int{4 << 10, 64 << 10} {
		n := len(SystemCredentials(CredentialSources{FwCfgDir: fwCfg(t, many)}, func(string) {}))
		if want := systemCredentialsMax / pageSize; n != want {
			t.Errorf("%d one-byte credentials taken, want %d (1 MiB of %d-byte pages)", n, want, pageSize)
		}
	}
}

// systemd.import_credentials=no means none, the command line's included.
func TestSystemCredentialsSwitchedOff(t *testing.T) {
	fw := fwCfg(t, map[string]string{"f": "x"})
	dmi := dmiTable(t, dmiStruct(11, []byte{1}, "io.systemd.credential:s=x"))
	const key, all = "systemd.import_credentials", "f=x@fw_cfg s=x@SMBIOS a=b@kernel command line"
	for _, c := range []struct {
		words  string
		initrd bool
		want   string
	}{
		{key + "=no", false, ""},
		{key + "=0", false, ""},
		{key + "=False", false, ""},
		{"systemd.import-credentials=off", false, ""},
		{key + "=yes", false, all},
		{key, false, all},
		{key + "=junk", false, all},
		{key + "=no " + key + "=yes", false, all},
		{key + "=yes " + key + "=no", false, ""},
		{key + "=no " + key, false, ""},
		{"rd." + key + "=no", false, all},
		{"rd." + key + "=no", true, ""},
	} {
		got, _ := collected(CredentialSources{Cmdline: "systemd.set_credential=a:b " + c.words, Initrd: c.initrd, FwCfgDir: fw, DMITable: dmi})
		if got != c.want {
			t.Errorf("%s (initrd %v): got %q, want %q", c.words, c.initrd, got, c.want)
		}
	}
}
