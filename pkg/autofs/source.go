package autofs

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Seams for the tests.
var (
	diskDir    = "/dev/disk"
	lookupHost = net.DefaultResolver.LookupHost
)

// lookupTimeout bounds the search for a server's address.
const lookupTimeout = 30 * time.Second

// resolveSource returns the device a source like UUID=... names, through the
// links udev makes, and any other source as it is. mount(2) knows nothing of
// these names.
func resolveSource(source string) (string, error) {
	tag, value, _ := strings.Cut(source, "=")
	switch tag {
	case "UUID", "LABEL", "PARTUUID", "PARTLABEL":
	default:
		return source, nil
	}
	if n := len(value); n >= 2 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
		value = value[1 : n-1]
	}
	if value == "" {
		return "", fmt.Errorf("%s names no device", source)
	}
	dir := filepath.Join(diskDir, "by-"+strings.ToLower(tag))
	names := []string{value}
	if tag == "UUID" || tag == "PARTUUID" { // udev's case is the filesystem's
		names = append(names, strings.ToLower(value), strings.ToUpper(value))
	}
	for _, name := range names {
		dev := filepath.Join(dir, udevName(name))
		if _, err := os.Stat(dev); err == nil {
			return dev, nil
		}
	}
	return "", fmt.Errorf("%s: no such device (looked for %s)", source, filepath.Join(dir, udevName(value)))
}

// udevName encodes a label as udev does in the name of a link: \xHH for
// what is neither a letter, a digit, one of #+-.:=@_ nor beyond ASCII.
func udevName(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case n > 1,
			r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r < utf8.RuneSelf && strings.ContainsRune("#+-.:=@_", r):
			b.WriteString(s[i : i+n])
		default:
			fmt.Fprintf(&b, "\\x%02x", s[i])
		}
		i += n
	}
	return b.String()
}

// nfsData returns the options for an NFS mount with addr=, the address of
// the server, among them. The kernel looks up no names and refuses a mount
// without it, with no more than "invalid argument"; mount.nfs(8) adds it
// for mount(8).
func nfsData(source, data string) (string, error) {
	for _, o := range strings.Split(data, ",") {
		if strings.HasPrefix(o, "addr=") {
			return data, nil
		}
	}
	host, _, ok := strings.Cut(source, ":/")
	if h, isV6 := strings.CutPrefix(host, "["); isV6 {
		host = strings.TrimSuffix(h, "]")
	}
	if !ok || host == "" {
		return "", fmt.Errorf("NFS source %q is not SERVER:/PATH", source)
	}
	addr := host
	if net.ParseIP(host) == nil {
		ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
		defer cancel()
		addrs, err := lookupHost(ctx, host)
		if err == nil && len(addrs) == 0 {
			err = fmt.Errorf("no address")
		}
		if err != nil {
			return "", fmt.Errorf("the address of the NFS server %s: %w (options = addr=... gives it)", host, err)
		}
		addr = addrs[0]
	}
	if data != "" {
		data += ","
	}
	return data + "addr=" + addr, nil
}
