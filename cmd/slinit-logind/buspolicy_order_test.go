package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// policyOrderStub answers the one stub method the test calls, the way
// the systemd1 stub does.
type policyOrderStub struct{}

func (policyOrderStub) GetUnitByPID(pid uint32) (dbus.ObjectPath, *dbus.Error) {
	return "/", dbus.NewError("org.freedesktop.systemd1.NoSuchUnit", []any{"no unit"})
}

func (policyOrderStub) StartUnit(name, mode string) (dbus.ObjectPath, *dbus.Error) {
	return "/", nil
}

// policyOrderBus starts a dbus-daemon with the system bus's default
// policy (no method call is allowed unless a file allows it) and the
// two shipped slinit-logind policies included in the order given.
func policyOrderBus(t *testing.T, files ...string) string {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "bus")
	conf := `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>custom</type>
  <listen>unix:path=` + sock + `</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow user="*"/>
    <allow own="*"/>
    <deny send_type="method_call"/>
    <allow send_type="signal"/>
    <allow send_requested_reply="true" send_type="method_return"/>
    <allow send_requested_reply="true" send_type="error"/>
    <allow receive_type="method_call"/>
    <allow receive_type="method_return"/>
    <allow receive_type="error"/>
    <allow receive_type="signal"/>
    <allow send_destination="org.freedesktop.DBus"/>
  </policy>
`
	for _, f := range files {
		abs, err := filepath.Abs(filepath.Join("../../data/dbus-1/system.d", f))
		if err != nil {
			t.Fatal(err)
		}
		conf += "  <include>" + abs + "</include>\n"
	}
	conf += "</busconfig>\n"
	path := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--config-file="+path, "--nofork", "--nopidfile")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGKILL)
		_ = cmd.Wait()
	})
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(sock); err == nil {
			return "unix:path=" + sock
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("dbus-daemon did not listen")
	return ""
}

// TestBusPolicyHoldsInEitherFileOrder runs a real dbus-daemon over the
// two shipped policy files, once in each order. slinit-logind owns
// login1 and systemd1 on one connection, so the login1 file's blanket
// deny covers the systemd1 stub; with the lookups opened only in the
// systemd1 file, the bus refused polkitd's GetUnitByPIDFD whenever it
// read that file first, and it reads the directory in no defined order
// (84 "Rejected send message" in one login on a laptop).
func TestBusPolicyHoldsInEitherFileOrder(t *testing.T) {
	const login1File = "org.freedesktop.login1.slinit-logind.conf"
	const systemd1File = "org.freedesktop.systemd1.slinit-logind.conf"
	for _, order := range [][]string{{login1File, systemd1File}, {systemd1File, login1File}} {
		t.Run(order[0], func(t *testing.T) {
			addr := policyOrderBus(t, order...)
			srv := busConnect(t, addr)
			for _, name := range []string{"org.freedesktop.login1", systemd1BusName} {
				if r, err := srv.RequestName(name, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
					t.Fatalf("own %s: reply %v, err %v", name, r, err)
				}
			}
			if err := srv.Export(policyOrderStub{}, systemd1ObjPath, systemd1Iface); err != nil {
				t.Fatal(err)
			}
			cl := busConnect(t, addr)
			obj := cl.Object(systemd1BusName, systemd1ObjPath)

			err := obj.Call(systemd1Iface+".GetUnitByPID", 0, uint32(1)).Err
			var de dbus.Error
			if !errors.As(err, &de) || de.Name != "org.freedesktop.systemd1.NoSuchUnit" {
				t.Errorf("GetUnitByPID: %v; want the stub's NoSuchUnit, not a refusal by the bus", err)
			}
			if os.Getuid() == 0 {
				return // root's policy reaches the whole stub
			}
			err = obj.Call(systemd1Iface+".StartUnit", 0, "x.service", "replace").Err
			if !errors.As(err, &de) || de.Name != "org.freedesktop.DBus.Error.AccessDenied" {
				t.Errorf("StartUnit by a user: %v; want AccessDenied from the bus", err)
			}
		})
	}
}
