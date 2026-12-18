package control

import (
	"encoding/binary"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// FOO= sets FOO to nothing, which is not the same as no FOO.
func TestSetEnvEmptyValue(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	s := service.NewInternalService(server.services, "svc")
	server.services.AddService(s)
	conn := connectTest(t, sockPath)
	defer conn.Close()
	h := findHandle(t, conn, "svc")

	for _, handle := range []uint32{h, 0} {
		get := func() (string, bool) {
			t.Helper()
			rply, p := request(t, conn, CmdGetAllEnv, EncodeHandle(handle))
			env, err := DecodeEnvList(p)
			if rply != RplyEnvList || err != nil {
				t.Fatalf("getallenv: reply %d, %v", rply, err)
			}
			v, ok := env["SLINIT_T_EMPTY"]
			return v, ok
		}
		set := func(value string, unset bool) {
			t.Helper()
			if rply, _ := request(t, conn, CmdSetEnv, EncodeSetEnv(handle, "SLINIT_T_EMPTY", value, unset)); rply != RplyACK {
				t.Fatalf("setenv: reply %d", rply)
			}
		}
		set("old", false)
		set("", false)
		if v, ok := get(); !ok || v != "" {
			t.Errorf("handle %d: after FOO=: %q, set=%v; want empty and set", handle, v, ok)
		}
		set("", true)
		if _, ok := get(); ok {
			t.Errorf("handle %d: still set after unset", handle)
		}
		// What every client sent for an unset so far: nothing after the
		// zero length.
		set("old", false)
		old := binary.LittleEndian.AppendUint32(nil, handle)
		old = append(old, EncodeServiceName("SLINIT_T_EMPTY")...)
		old = append(old, 0, 0)
		if rply, _ := request(t, conn, CmdSetEnv, old); rply != RplyACK {
			t.Fatalf("setenv: reply %d", rply)
		}
		if _, ok := get(); ok {
			t.Errorf("handle %d: still set after an older client's unset", handle)
		}
	}
}
