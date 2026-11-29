package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// Every method and property org.freedesktop.hostname1 has in systemd, with
// systemd's signatures (testdata from tools/login1sigs -service hostname1).
func TestSignaturesMatchSystemd(t *testing.T) {
	props := map[string]string{}
	for _, p := range properties {
		props[p.Name] = p.Sig
	}
	dbustest.CheckSignatures(t, "testdata/hostname1-signatures.txt", "hostname1", &server{}, props)
}
