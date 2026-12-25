package process

import (
	"reflect"
	"strings"
	"testing"
)

// Of a field that is in a notify message twice systemd reads the first
// (strv_find_startswith), and a flag counts wherever its "=1" is
// (strv_contains).
func FuzzNotifyRepeatedFields(f *testing.F) {
	for _, s := range []string{
		"STATUS=a\nSTATUS=b", "READY=1\nREADY=0", "MAINPID=x\nMAINPID=5", "WATCHDOG=1\nWATCHDOG=trigger",
		"FDSTORE=0\nFDSTORE=1\nFDNAME=a\nFDNAME=b", "status=x\nSTATUS=y\nstatus=z", "ERRNO=5\nERRNO=\nBUSERROR=\nBUSERROR=x",
	} {
		f.Add(s)
	}
	flags := []string{"READY", "RELOADING", "STOPPING", "RESTART_RESET", "FDSTORE", "FDSTOREREMOVE", "MAINPIDFD"}
	f.Fuzz(func(t *testing.T, msg string) {
		var read []string
		seen := map[string]bool{}
		for line := range strings.SplitSeq(msg, "\n") {
			line = strings.TrimSpace(line)
			spelled, val, ok := strings.Cut(line, "=")
			key := strings.ToUpper(spelled)
			flag := false
			for _, n := range flags {
				flag = flag || n == key
			}
			if !ok || strings.HasPrefix(line, "#") || seen[key] || flag && val != "1" {
				continue
			}
			seen[key] = key == spelled
			read = append(read, line)
		}
		got, want := ParseNotifyMessage([]byte(msg)), ParseNotifyMessage([]byte(strings.Join(read, "\n")))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: %+v, systemd reads %q: %+v", msg, got, read, want)
		}
	})
}
