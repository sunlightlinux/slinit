package config

import (
	"strings"
	"testing"
)

// systemd ignores every key in a section it does not know, including the
// X- extension sections (systemd.unit(5): "Sections starting with X- are
// ignored"). A header the section regexp does not match must not leave the
// previous section current.
func TestSystemdUnknownSectionKeysIgnored(t *testing.T) {
	lines, _ := convertService(t, "[X-Vendor]\nRestart=always\nUser=nobody\n[Foo-Bar]\nWorkingDirectory=/tmp\n")
	out := strings.Join(lines, "\n")
	for _, bad := range []string{"restart = yes", "run-as", "working-dir"} {
		if strings.Contains(out, bad) {
			t.Errorf("key from an unknown section was applied (%s):\n%s", bad, out)
		}
	}
}
