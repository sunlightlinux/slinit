package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// Every method and property org.freedesktop.timedate1 has in systemd, with
// systemd's signatures (testdata from tools/login1sigs -service timedate1).
func TestSignaturesMatchSystemd(t *testing.T) {
	props := map[string]string{}
	for _, p := range properties {
		props[p.Name] = p.Sig
	}
	dbustest.CheckSignatures(t, "testdata/timedate1-signatures.txt", "timedate1", &server{}, props)
}
