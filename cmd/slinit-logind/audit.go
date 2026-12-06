package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// auditSessionInvalid is the kernel's "no audit session" (AUDIT_SESSION_INVALID).
const auditSessionInvalid = 4294967295

// auditInContainer: audit is not virtualised for containers, so inside
// one /proc/PID/sessionid is the host's and is not used, as systemd's
// audit_read_field refuses it there. Asked once; a test replaces it.
var auditInContainer = sync.OnceValue(func() bool { return service.DetectContainer() != "" })

// auditSessionOf is pid's kernel audit session, systemd's
// audit_session_from_pid: /proc/PID/sessionid, a decimal uint32. Unset
// (4294967295), 0, unreadable or not a plain number is 0, the Session
// Audit property's "none". The read is bounded: a proc file larger than
// any uint32 is refused, not read on.
func auditSessionOf(pid uint32) uint32 {
	if pid == 0 || auditInContainer() {
		return 0
	}
	f, err := os.Open(filepath.Join(procDir, strconv.FormatUint(uint64(pid), 10), "sessionid"))
	if err != nil {
		return 0
	}
	defer f.Close()
	buf := make([]byte, 16)
	n, _ := f.Read(buf)
	if n == 0 || n == len(buf) {
		return 0
	}
	s := strings.TrimSuffix(string(buf[:n]), "\n")
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
	}
	u, err := strconv.ParseUint(s, 10, 32)
	if err != nil || u == auditSessionInvalid {
		return 0
	}
	return uint32(u)
}

// auditOrNil is the Varlink runtime's Audit: left out for none, as
// systemd leaves out an invalid one.
func auditOrNil(id uint32) *uint32 {
	if id == 0 {
		return nil
	}
	return &id
}
