package shutdown

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRaiseUnixDgramQlen(t *testing.T) {
	for _, tc := range []struct {
		have   string
		old    int
		raised bool
		want   string
	}{
		{"10\n", 10, true, "5540"},
		{"512\n", 512, true, "5540"},
		{"5540\n", 5540, false, "5540"},
		{"100000\n", 100000, false, "100000"},
	} {
		p := filepath.Join(t.TempDir(), "qlen")
		if err := os.WriteFile(p, []byte(tc.have), 0o644); err != nil {
			t.Fatal(err)
		}
		old, raised, err := RaiseUnixDgramQlen(p)
		if err != nil || old != tc.old || raised != tc.raised {
			t.Errorf("%q: got %d, %v, %v; want %d, %v", tc.have, old, raised, err, tc.old, tc.raised)
		}
		if b, _ := os.ReadFile(p); strings.TrimSpace(string(b)) != tc.want {
			t.Errorf("%q: file now %q, want %s", tc.have, b, tc.want)
		}
	}
	p := filepath.Join(t.TempDir(), "qlen")
	os.WriteFile(p, []byte("junk\n"), 0o644)
	if _, raised, err := RaiseUnixDgramQlen(p); err == nil || raised {
		t.Errorf("junk: raised %v, err %v; want an error", raised, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "junk\n" {
		t.Errorf("junk: file rewritten to %q", b)
	}
	if _, _, err := RaiseUnixDgramQlen(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("missing file: no error")
	}
}
