package main

import (
	"encoding/binary"
	"strconv"
	"testing"
)

func TestCapsText(t *testing.T) {
	c := fileCaps{rootUID: noRootUID}
	if err := applyCapsText(&c, "cap_net_raw+ep"); err != nil {
		t.Fatal(err)
	}
	if c.p != 1<<13 || c.e != 1<<13 || c.i != 0 {
		t.Errorf("cap_net_raw+ep: %+v", c)
	}
	b, err := encodeCaps(c)
	if err != nil {
		t.Fatal(err)
	}
	// vfs_cap_data revision 2, effective flag, permitted low word 0x2000.
	if len(b) != 20 || binary.LittleEndian.Uint32(b) != 0x02000001 || binary.LittleEndian.Uint32(b[4:]) != 0x2000 {
		t.Errorf("encoded %x", b)
	}
	back, err := decodeCaps(b)
	if err != nil || back.p != c.p || back.e != c.e {
		t.Errorf("round trip %+v %v", back, err)
	}

	// k+ semantics: start from what is there.
	c = fileCaps{p: 1<<13 | 1<<10, e: 1<<13 | 1<<10, rootUID: noRootUID}
	if err := applyCapsText(&c, "cap_net_raw-eip"); err != nil {
		t.Fatal(err)
	}
	if c.p != 1<<10 || c.e != 1<<10 {
		t.Errorf("cap_net_raw-eip kept the others? %+v", c)
	}
	// = clears the listed caps first; all= clears everything.
	if err := applyCapsText(&c, "all="); err != nil || c.p|c.i|c.e != 0 {
		t.Errorf("all=: %+v %v", c, err)
	}
	// rootuid gives revision 3.
	c = fileCaps{rootUID: noRootUID}
	applyCapsText(&c, "cap_chown,cap_kill=p rootuid=100000")
	b, _ = encodeCaps(c)
	if len(b) != 24 || binary.LittleEndian.Uint32(b)&0xFF000000 != 0x03000000 || binary.LittleEndian.Uint32(b[20:]) != 100000 {
		t.Errorf("rootuid: %x", b)
	}
	// A partial effective set cannot be stored.
	c = fileCaps{rootUID: noRootUID}
	applyCapsText(&c, "cap_chown+ep cap_kill+p")
	if _, err := encodeCaps(c); err == nil {
		t.Error("a partial effective set was encoded")
	}
	for _, bad := range []string{"", "cap_chown", "cap_bogus+p", "cap_chown+x", "rootuid=-1"} {
		c := fileCaps{rootUID: noRootUID}
		if err := applyCapsText(&c, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Blobs as libcap wrote them on a real system (newuidmap, newgidmap, a
// cap_sys_nice binary): decoded to the capability they carry, and
// re-encoded byte for byte.
func TestCapsRealBlobs(t *testing.T) {
	for hexs, wantCap := range map[string]uint{
		"0100000280000000000000000000000000000000": 7,  // CAP_SETUID
		"0100000240000000000000000000000000000000": 6,  // CAP_SETGID
		"0100000200008000000000000000000000000000": 23, // CAP_SYS_NICE
	} {
		b := make([]byte, len(hexs)/2)
		for i := range b {
			v, _ := strconv.ParseUint(hexs[2*i:2*i+2], 16, 8)
			b[i] = byte(v)
		}
		c, err := decodeCaps(b)
		if err != nil || c.p != 1<<wantCap || c.e != 1<<wantCap || c.i != 0 {
			t.Errorf("%s: %+v %v, want cap %d +ep", hexs, c, err, wantCap)
		}
		out, _ := encodeCaps(c)
		if string(out) != string(b) {
			t.Errorf("%s re-encoded as %x", hexs, out)
		}
	}
}

// "-" is no argument: the line fails instead of stripping capabilities;
// the parser is as strict as systemd's.
func TestCapsStrict(t *testing.T) {
	e, err := parseLine("k /usr/bin/ping - - - - -")
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(e); err == nil {
		t.Error("k with '-' was applied")
	}
	for _, bad := range []string{"cap_chown+", "cap_chown+p=e", "cap_chown+e", "cap_chown,,cap_kill+p"} {
		c := fileCaps{rootUID: noRootUID}
		if err := applyCapsText(&c, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	c := fileCaps{rootUID: noRootUID}
	if err := applyCapsText(&c, "cap_chown,all+p rootuid=3000000000"); err != nil || c.p == 0 || c.rootUID != 3000000000 {
		t.Errorf("all in a list, large rootuid: %+v %v", c, err)
	}
}
