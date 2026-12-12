package journal

import "testing"

// syslog(3) and /dev/kmsg carry the facility with the priority, and
// systemd-journald records it as SYSLOG_FACILITY= (for /dev/log when it
// is not kern, user when the message has no <PRI>; for /dev/kmsg always),
// which journalctl --facility matches. slinit dropped it.
func TestSyslogFacilityRecorded(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"<38>sshd[1]: Accepted", "4"}, // auth.info
		{"<86>sudo: x", "10"},          // authpriv.info
		{"<13>logger: hi", "1"},        // user.notice
		{"no priority at all", "1"},    // user, as syslog(3)'s default
		{"<6>kern from userspace", ""}, // kern: none, as systemd
		{"<999>odd", "124"},            // three digits, as systemd takes them
	} {
		e := ParseSyslog([]byte(tc.in))
		if e == nil {
			t.Fatalf("%q: nil", tc.in)
		}
		if got := e.Fields["SYSLOG_FACILITY"]; got != tc.want {
			t.Errorf("%q: SYSLOG_FACILITY %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestKmsgFacilityRecorded(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"6,1,1,-;kernel says", "0"},
		{"14,2,1,-;written to /dev/kmsg by a user process", "1"},
		{"30,3,1,-;a daemon", "3"},
	} {
		e := parseKmsgLine(tc.in)
		if e == nil {
			t.Fatalf("%q: nil", tc.in)
		}
		if got := e.Fields["SYSLOG_FACILITY"]; got != tc.want {
			t.Errorf("%q: SYSLOG_FACILITY %q, want %q", tc.in, got, tc.want)
		}
	}
}
