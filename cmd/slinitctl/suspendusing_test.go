package main

import (
	"errors"
	"net"
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// fakeSuspendDaemon answers each request with replies[i] in turn and
// records the opcodes and payloads it was sent.
func fakeSuspendDaemon(t *testing.T, replies [][]byte) (net.Conn, *[]uint8, *[][]byte) {
	t.Helper()
	client, daemon := net.Pipe()
	var cmds []uint8
	var payloads [][]byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, r := range replies {
			cmd, p, err := control.ReadPacket(daemon)
			if err != nil {
				return
			}
			cmds, payloads = append(cmds, cmd), append(payloads, p)
			if control.WritePacket(daemon, r[0], r[1:]) != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { client.Close(); daemon.Close(); <-done })
	return client, &cmds, &payloads
}

// --using sends CmdSuspendUsing with the programs; a daemon that knows
// it ends the matter.
func TestSuspendUsingSendsPrograms(t *testing.T) {
	conn, cmds, payloads := fakeSuspendDaemon(t, [][]byte{{control.RplyACK}})
	err := cmdSuspend(conn, []string{"--no-coordination", "--using=/sbin/a", "--using=/sbin/b", "freeze"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*cmds, []uint8{control.CmdSuspendUsing}) {
		t.Fatalf("sent %v, want one CmdSuspendUsing", *cmds)
	}
	state, using, err := control.DecodeSuspendUsing((*payloads)[0])
	if err != nil || state != "freeze" || !slices.Equal(using, []string{"/sbin/a", "/sbin/b"}) {
		t.Errorf("payload: %q %q %v", state, using, err)
	}
}

// An older PID 1 answers the unknown command with a bare RplyBadReq:
// the state is written with plain CmdSuspend instead, as elogind writes
// it when no program succeeds. A refusal with text is an error, not a
// fallback.
func TestSuspendUsingOlderDaemon(t *testing.T) {
	conn, cmds, payloads := fakeSuspendDaemon(t, [][]byte{{control.RplyBadReq}, {control.RplyACK}})
	if err := cmdSuspend(conn, []string{"--no-coordination", "--using=/sbin/a", "mem"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*cmds, []uint8{control.CmdSuspendUsing, control.CmdSuspend}) {
		t.Fatalf("sent %v, want CmdSuspendUsing then CmdSuspend", *cmds)
	}
	if string((*payloads)[1]) != "\x03mem" {
		t.Errorf("fallback payload %q", (*payloads)[1])
	}

	conn, cmds, _ = fakeSuspendDaemon(t, [][]byte{append([]byte{control.RplyBadReq}, "no such program"...)})
	if err := cmdSuspend(conn, []string{"--no-coordination", "--using=/sbin/a"}); err == nil {
		t.Error("a refusal with text was not an error")
	}
	if len(*cmds) != 1 {
		t.Errorf("sent %v after a refusal, want nothing more", *cmds)
	}

	// Hibernation is not done through the kernel in the programs' place:
	// they exist where the kernel's own would lose the session.
	for _, st := range []string{"disk", "hybrid"} {
		conn, cmds, _ = fakeSuspendDaemon(t, [][]byte{{control.RplyBadReq}, {control.RplyACK}})
		if err := cmdSuspend(conn, []string{"--no-coordination", "--using=/sbin/a", st}); err == nil {
			t.Errorf("%s: an older PID 1 led to the kernel write", st)
		}
		if len(*cmds) != 1 {
			t.Errorf("%s: sent %v, want only CmdSuspendUsing", st, *cmds)
		}
	}
}

// --using without --no-coordination, and a relative program, are usage
// errors before anything is sent; the arity check counts neither
// --using= nor -i as the state.
func TestSuspendUsingArgs(t *testing.T) {
	conn, cmds, _ := fakeSuspendDaemon(t, nil)
	var ue usageError
	if err := cmdSuspend(conn, []string{"--using=/sbin/a", "mem"}); !errors.As(err, &ue) {
		t.Errorf("--using without --no-coordination: %v, want a usage error", err)
	}
	if err := cmdSuspend(conn, []string{"--no-coordination", "--using=sbin/a"}); err == nil {
		t.Error("a relative program was accepted")
	}
	if len(*cmds) != 0 {
		t.Errorf("sent %v", *cmds)
	}
	for _, args := range [][]string{
		{"--no-coordination", "--using=/a", "--using=/b", "mem"},
		{"-i", "mem"},
		{"--ignore-inhibitors", "hybrid"},
	} {
		if msg := arityError("suspend", args); msg != "" {
			t.Errorf("%q: %s", args, msg)
		}
	}
	if arityError("suspend", []string{"mem", "disk"}) == "" {
		t.Error("two states accepted")
	}
}

// A load error's reason, which a daemon since 4.14.0 sends after the
// opcode, is part of the message; an older daemon's bare reply is not.
func TestLoadErrorReasonShown(t *testing.T) {
	reply := append([]byte{control.RplyServiceLoadErr2}, control.EncodeServiceName("systemd alias loop: a leads back to itself (a -> b -> a)")...)
	conn, _, _ := fakeSuspendDaemon(t, [][]byte{reply})
	_, err := loadServiceHandle(conn, "a")
	if err == nil || err.Error() != "service 'a' could not be loaded: systemd alias loop: a leads back to itself (a -> b -> a)" {
		t.Errorf("got %v", err)
	}
	conn, _, _ = fakeSuspendDaemon(t, [][]byte{{control.RplyServiceDescErr}})
	if _, err := loadServiceHandle(conn, "b"); err == nil || err.Error() != "service 'b' has a description error" {
		t.Errorf("older daemon: %v", err)
	}
}
