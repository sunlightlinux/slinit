package main

import (
	"encoding/binary"
	"testing"
)

// auxv64 builds a 64-bit auxiliary vector from type/value pairs.
func auxv64(pairs ...uint64) []byte {
	var b []byte
	for _, v := range pairs {
		b = binary.NativeEndian.AppendUint64(b, v)
	}
	return b
}

func auxv32(pairs ...uint32) []byte {
	var b []byte
	for _, v := range pairs {
		b = binary.NativeEndian.AppendUint32(b, v)
	}
	return b
}

const plainStatus = "Name:\tcat\nUid:\t1000\t1000\t1000\t1000\nGid:\t100\t100\t100\t100\n"

func TestUserMayRead(t *testing.T) {
	user := crashArgs{UID: 1000, GID: 100, Dumpable: 1}
	clean := procInfo{Status: []byte(plainStatus), Auxv: auxv64(6, 4096, 23, 0, 0, 0), ELFClass: 2}
	if !userMayRead(user, clean) {
		t.Fatal("an ordinary process should be readable by its user")
	}
	p32 := procInfo{Status: []byte(plainStatus), Auxv: auxv32(6, 4096, 23, 0, 0, 0), ELFClass: 1}
	if !userMayRead(user, p32) {
		t.Fatal("a 32-bit process's vector should parse")
	}

	deny := map[string]struct {
		a crashArgs
		p procInfo
	}{
		"root":            {crashArgs{Dumpable: 1}, clean},
		"no %d":           {crashArgs{UID: 1000, GID: 100, Dumpable: -1}, clean},
		"suidsafe":        {crashArgs{UID: 1000, GID: 100, Dumpable: 2}, clean},
		"not dumpable":    {crashArgs{UID: 1000, GID: 100, Dumpable: 0}, clean},
		"AT_SECURE":       {user, procInfo{Status: clean.Status, Auxv: auxv64(23, 1, 0, 0), ELFClass: 2}},
		"no AT_SECURE":    {user, procInfo{Status: clean.Status, Auxv: auxv64(6, 4096, 0, 0), ELFClass: 2}},
		"no AT_NULL":      {user, procInfo{Status: clean.Status, Auxv: auxv64(23, 0), ELFClass: 2}},
		"AT_SECURE twice": {user, procInfo{Status: clean.Status, Auxv: auxv64(23, 0, 23, 0, 0, 0), ELFClass: 2}},
		"unknown class":   {user, procInfo{Status: clean.Status, Auxv: clean.Auxv}},
		"wrong class":     {user, procInfo{Status: clean.Status, Auxv: auxv32(23, 1, 0, 0), ELFClass: 2}},
		"no auxv":         {user, procInfo{Status: clean.Status, ELFClass: 2}},
		"euid differs": {user, procInfo{Status: []byte("Uid:\t1000\t0\t0\t0\nGid:\t100\t100\t100\t100\n"),
			Auxv: clean.Auxv, ELFClass: 2}},
		"fsgid differs": {user, procInfo{Status: []byte("Uid:\t1000\t1000\t1000\t1000\nGid:\t100\t100\t100\t0\n"),
			Auxv: clean.Auxv, ELFClass: 2}},
		"other user": {crashArgs{UID: 1001, GID: 100, Dumpable: 1}, clean},
		"no status":  {user, procInfo{Auxv: clean.Auxv, ELFClass: 2}},
	}
	for name, c := range deny {
		if userMayRead(c.a, c.p) {
			t.Errorf("%s: user granted access", name)
		}
	}
}

func TestCgroupPath(t *testing.T) {
	if got := cgroupPath("0::/system/sshd\n"); got != "/system/sshd" {
		t.Errorf("v2: %q", got)
	}
	if got := cgroupPath("12:pids:/a\n0::/b\n"); got != "/b" {
		t.Errorf("hybrid: %q", got)
	}
	if got := cgroupPath("12:pids:/a\n"); got != "12:pids:/a" {
		t.Errorf("v1: %q", got)
	}
}
