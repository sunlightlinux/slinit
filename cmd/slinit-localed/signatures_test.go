package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// Every method and property org.freedesktop.locale1 has in systemd, with
// systemd's signatures (testdata from tools/login1sigs -service locale1).
func TestSignaturesMatchSystemd(t *testing.T) {
	props := map[string]string{}
	for _, p := range properties {
		props[p.Name] = p.Sig
	}
	dbustest.CheckSignatures(t, "testdata/locale1-signatures.txt", "locale1", &server{}, props)
}
