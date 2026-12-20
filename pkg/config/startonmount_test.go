package config

import (
	"strings"
	"testing"
)

// The path is compared with what the mount table lists, which has no
// trailing or doubled slashes: written with one it never matched.
func TestStartOnMountPathIsCleaned(t *testing.T) {
	for in, want := range map[string]string{
		"/mnt/data/": "/mnt/data", "//mnt/./data": "/mnt/data", "/mnt/data": "/mnt/data", "/": "/", "yes": "*",
	} {
		desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nstart-on-mount = "+in+"\n"), "svc", "svc")
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if desc.StartOnMount != want {
			t.Errorf("%s: %q, want %q", in, desc.StartOnMount, want)
		}
	}
}
