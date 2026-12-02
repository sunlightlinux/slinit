package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestPathRowsFrom(t *testing.T) {
	body := "Id=cups\nStartOnPath=/var/cache/cups/rss\nStartOnPathTrigger=4\n" +
		"StartOnDirectoryNotEmpty=/var/cache/cups/rss /var/spool/my dir\n" +
		"StartOnPathExists=/etc/pki/trust/.updated\n"
	rows := pathRowsFrom("cups", service.StateStopped, body)
	want := []pathRow{
		{"/etc/pki/trust/.updated", "PathExists", "cups", "stopped"},
		{"/var/cache/cups/rss", "DirectoryNotEmpty", "cups", "stopped"},
		{"/var/spool/my dir", "DirectoryNotEmpty", "cups", "stopped"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows %+v", rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
	var buf bytes.Buffer
	printPaths(&buf, rows)
	if out := buf.String(); !strings.Contains(out, "PATH") || !strings.Contains(out, "3 path(s) listed.") {
		t.Errorf("output:\n%s", out)
	}
	buf.Reset()
	printPaths(&buf, nil)
	if !strings.Contains(buf.String(), "No loaded service watches a path") {
		t.Errorf("empty: %q", buf.String())
	}
}
