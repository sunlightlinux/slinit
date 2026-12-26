package bootmode

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/posixglob"
)

// Credential is one system credential passed in from outside the system.
type Credential struct {
	Name string
	Data []byte
	From string // for the log: "kernel command line", "SMBIOS", "fw_cfg"
}

// pageSize is a var for tests: 64 KiB on some arm64 and ppc64 kernels.
var pageSize = os.Getpagesize()

// CredentialSources says where SystemCredentials looks. An empty path
// leaves that source out.
type CredentialSources struct {
	Cmdline  string // the text of /proc/cmdline
	Initrd   bool   // in an initrd, where rd. options count
	FwCfgDir string // FwCfgCredentials
	DMITable string // DMITablePath
}

const (
	// FwCfgCredentials is where the kernel shows what QEMU was given with
	// -fw_cfg name=opt/io.systemd.credentials/NAME,... . Needs the
	// qemu_fw_cfg driver, built in or loaded before slinit starts.
	FwCfgCredentials = "/sys/firmware/qemu_fw_cfg/by_name/opt/io.systemd.credentials"

	// DMITablePath is the raw SMBIOS table, which the kernel shows
	// without any module (systemd reads /sys/firmware/dmi/entries, which
	// needs dmi-sysfs).
	DMITablePath = "/sys/firmware/dmi/tables/DMI"

	// systemCredentialsMax is systemd's CREDENTIALS_TOTAL_SIZE_MAX.
	systemCredentialsMax = 1 << 20
	// dmiTableMax bounds the read of the SMBIOS table: a credential of the
	// largest size in Base64, with room for the rest of the table.
	dmiTableMax = 4 << 20
)

// SystemCredentials collects the credentials the machine was started with,
// from the places systemd's PID 1 takes them (src/core/import-creds.c) and
// in its order; the first one of a name wins:
//
//   - fw_cfg entries below opt/io.systemd.credentials/;
//   - SMBIOS type 11 strings io.systemd.credential:NAME=VALUE and
//     io.systemd.credential.binary:NAME=BASE64;
//   - systemd.set_credential=NAME:VALUE and
//     systemd.set_credential_binary=NAME:BASE64 on the kernel command line.
//
// With systemd.import_credentials=no there are none, from anywhere.
//
// systemd.import_credentials_filter= takes a comma-separated list of globs,
// as fnmatch(3) reads them, and only what matches one comes in from fw_cfg and SMBIOS. A credential
// that cannot be taken is given to warn, never its value, and left out.
func SystemCredentials(src CredentialSources, warn func(msg string)) []Credential {
	c := &credCollector{warn: warn, seen: map[string]bool{}}
	words := credentialWords(src.Cmdline)
	if !importWanted(words, src.Initrd) {
		return nil
	}
	for _, w := range words {
		if w.key == "systemd.import-credentials-filter" && w.hasValue {
			if w.value == "" {
				c.filter = nil
				continue
			}
			for _, g := range strings.Split(w.value, ",") {
				if _, err := path.Match(posixglob.Pattern(g), ""); err != nil {
					// More than the filter would let pass must not come in.
					warn(fmt.Sprintf("systemd.import_credentials_filter=%s: %v; no credential is taken from fw_cfg or SMBIOS", w.value, err))
					c.refuse = true
				} else if g != "" {
					c.filter = append(c.filter, g)
				}
			}
		}
	}
	if !c.refuse {
		c.fwCfg(src.FwCfgDir)
		c.smbios(src.DMITable)
	}
	for _, w := range words {
		if w.key == "systemd.set-credential" || w.key == "systemd.set-credential-binary" {
			c.assignment(w.value, ":", w.key == "systemd.set-credential-binary", "kernel command line")
		}
	}
	return c.out
}

// importWanted reads systemd.import_credentials=, true when missing or no
// boolean. The last value counts, and the bare option, true on its own, does
// not take back one before it (systemd's proc_cmdline_get_bool). One with rd.
// is for an initrd only.
func importWanted(words []cmdlineWord, initrd bool) bool {
	last := "yes"
	for _, w := range words {
		key, rd := strings.CutPrefix(w.key, "rd.")
		if key != "systemd.import-credentials" || rd && !initrd {
			continue
		}
		if w.hasValue {
			last = w.value
		}
	}
	switch strings.ToLower(last) {
	case "0", "no", "n", "false", "f", "off":
		return false
	}
	return true
}

type cmdlineWord struct {
	key, value string
	hasValue   bool
}

// credentialWords splits a kernel command line, without the double quotes
// and with '_' in a key as '-', which systemd takes as the same.
func credentialWords(cmdline string) []cmdlineWord {
	var out []cmdlineWord
	for _, f := range fields(cmdline) {
		k, v, has := strings.Cut(strings.ReplaceAll(f, `"`, ""), "=")
		out = append(out, cmdlineWord{strings.ReplaceAll(k, "_", "-"), v, has})
	}
	return out
}

type credCollector struct {
	warn   func(string)
	filter []string
	refuse bool
	seen   map[string]bool
	sum    int
	out    []Credential
}

// validCredentialName is systemd's credential_name_valid.
func validCredentialName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] >= 127 || s[i] == ':' || s[i] == '/' {
			return false
		}
	}
	return true
}

func (c *credCollector) allowed(name string) bool {
	if len(c.filter) == 0 {
		return true
	}
	for _, g := range c.filter {
		if ok, _ := path.Match(posixglob.Pattern(g), name); ok {
			return true
		}
	}
	return false
}

func (c *credCollector) add(name string, data []byte, from string) {
	if c.seen[name] {
		return
	}
	// Counted in pages, as the tmpfs of that size they go to does: one too
	// many must not make the others fail with it.
	size := (len(data) + pageSize - 1) / pageSize * pageSize
	if size > systemCredentialsMax-c.sum {
		c.warn(fmt.Sprintf("credential %q from %s: over the %d bytes all credentials together may have, left out", name, from, systemCredentialsMax))
		return
	}
	c.seen[name] = true
	c.sum += size
	c.out = append(c.out, Credential{Name: name, Data: data, From: from})
}

// assignment takes NAME<sep>VALUE. The value stays out of every message.
func (c *credCollector) assignment(v, sep string, binary bool, from string) {
	name, value, ok := strings.Cut(v, sep)
	if !ok {
		c.warn(fmt.Sprintf("credential from %s: no %q after the name, left out", from, sep))
		return
	}
	if !validCredentialName(name) {
		c.warn(fmt.Sprintf("credential from %s: %q is not a valid credential name, left out", from, name))
		return
	}
	if from == "SMBIOS" && !c.allowed(name) {
		return
	}
	data := []byte(value)
	if binary {
		var err error
		if data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "=")); err != nil {
			c.warn(fmt.Sprintf("credential %q from %s: not Base64, left out", name, from))
			return
		}
	}
	c.add(name, data, from)
}

func (c *credCollector) fwCfg(dir string) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.warn(fmt.Sprintf("credentials from fw_cfg: %v", err))
		}
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !validCredentialName(name) {
			c.warn(fmt.Sprintf("credential from fw_cfg: %q is not a valid credential name, left out", name))
			continue
		}
		if !c.allowed(name) || c.seen[name] {
			continue
		}
		// raw has size 0 to stat(2): size says how long it is.
		szs, err := os.ReadFile(filepath.Join(dir, name, "size"))
		var size int64
		if err == nil {
			size, err = strconv.ParseInt(strings.TrimSpace(string(szs)), 10, 64)
		}
		var data []byte
		if err == nil {
			data, err = readBounded(filepath.Join(dir, name, "raw"), systemCredentialsMax)
		}
		if err == nil && int64(len(data)) != size {
			err = fmt.Errorf("read %d bytes of %d", len(data), size)
		}
		if err != nil {
			c.warn(fmt.Sprintf("credential %q from fw_cfg: %v, left out", name, err))
			continue
		}
		c.add(name, data, "fw_cfg")
	}
}

func readBounded(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("larger than %d bytes", limit)
	}
	return b, err
}

func (c *credCollector) smbios(table string) {
	if table == "" {
		return
	}
	data, err := readBounded(table, dmiTableMax)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			c.warn(fmt.Sprintf("credentials from SMBIOS: %v", err))
		}
		return
	}
	for _, s := range oemStrings(data) {
		if v, ok := strings.CutPrefix(s, "io.systemd.credential:"); ok {
			c.assignment(v, "=", false, "SMBIOS")
		} else if v, ok := strings.CutPrefix(s, "io.systemd.credential.binary:"); ok {
			c.assignment(v, "=", true, "SMBIOS")
		}
	}
}

// oemStrings returns the strings of every type 11 (OEM Strings) structure
// of an SMBIOS table. A structure is a header (type, length, handle), the
// rest of its length bytes, and its strings, each ended by a NUL, with one
// more NUL after the last; one without strings has two NULs.
func oemStrings(t []byte) []string {
	const typeOEM, typeEnd = 11, 127
	var out []string
	for len(t) >= 4 {
		typ, length := t[0], int(t[1])
		if length < 4 || length > len(t) || typ == typeEnd {
			break
		}
		rest := t[length:]
		end := bytes.Index(rest, []byte{0, 0})
		if end < 0 {
			break
		}
		if typ == typeOEM {
			for _, s := range bytes.Split(rest[:end], []byte{0}) {
				if len(s) > 0 {
					out = append(out, string(s))
				}
			}
		}
		t = rest[end+2:]
	}
	return out
}
