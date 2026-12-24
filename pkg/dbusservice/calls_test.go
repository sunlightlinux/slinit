package dbusservice

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// slow has one method that takes until it is released, and one that fails.
type slow struct{ reached, release chan struct{} }

func (s slow) Login() (string, *dbus.Error) { s.reached <- struct{}{}; <-s.release; return "c1", nil }
func (s slow) Fail() *dbus.Error            { return Failed("no") }
func (s slow) Sleep() *dbus.Error           { s.reached <- struct{}{}; <-s.release; return nil }

// A stop waits for the calls it was told to count, until they are
// answered, whichever way, and for no others.
func TestCallTrackerWaitsForAnswers(t *testing.T) {
	calls := TrackCalls("Login", "Fail", "Missing")
	server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
	s := slow{make(chan struct{}), make(chan struct{})}
	if err := Export(server, s, "/s", "s.S"); err != nil {
		t.Fatal(err)
	}
	if !calls.Wait(0) {
		t.Error("waits although nothing was called")
	}
	o := client.Object("s.S", "/s")
	sleep := o.Go("s.S.Sleep", 0, nil)
	<-s.reached
	if !calls.Wait(0) {
		t.Error("waits for a method that is not counted")
	}
	a, b := o.Go("s.S.Login", 0, nil), o.Go("s.S.Login", 0, nil)
	<-s.reached
	<-s.reached
	if calls.Wait(0) {
		t.Error("does not wait for two calls in progress")
	}
	s.release <- struct{}{} // one of the three
	if calls.Wait(0) {
		t.Error("one answer ended the wait for two calls")
	}
	close(s.release)
	if !calls.Wait(20 * time.Second) {
		t.Fatal("the wait goes on after the answers")
	}
	for _, c := range []*dbus.Call{a, b, sleep} {
		if <-c.Done; c.Err != nil {
			t.Error(c.Err)
		}
	}
	for _, m := range []string{"Fail", "Missing"} {
		if o.Call("s.S."+m, 0).Err == nil {
			t.Errorf("%s did not fail", m)
		}
		if !calls.Wait(20 * time.Second) {
			t.Errorf("an error did not count as %s's answer", m)
		}
	}
	// No answer wanted, none waited for.
	o.Go("s.S.Login", dbus.FlagNoReplyExpected, nil)
	<-s.reached
	if !calls.Wait(0) {
		t.Error("waits for a call that wants no answer")
	}
}

// An answer counts when it is written, not when the method has returned:
// the daemon may exit right after the wait.
func TestCallTrackerWaitsForTheWrite(t *testing.T) {
	calls := TrackCalls("Give")
	_, peer, _, _, _ := stalledGive(t, time.Minute, calls.CloseReceivedFDs()...)
	if calls.Wait(100 * time.Millisecond) { // only a wrong one can be seen here
		t.Error("the wait ended with the answer not written")
	}
	peer.Close()
	if !calls.Wait(20 * time.Second) {
		t.Error("the wait goes on for an answer that can no longer be written")
	}
}

// A caller that uses a serial again before it has its answer leaves
// nothing behind that a stop would wait for.
func TestCallTrackerSerialUsedTwice(t *testing.T) {
	calls := TrackCalls("Login")
	conn, peer := dbustest.Peer(t, calls.CloseReceivedFDs()...)
	s := slow{make(chan struct{}), make(chan struct{})}
	if err := Export(conn, s, "/s", "s.S"); err != nil {
		t.Fatal(err)
	}
	call := &dbus.Message{
		Type: dbus.TypeMethodCall,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath("/s")),
			dbus.FieldInterface: dbus.MakeVariant("s.S"),
			dbus.FieldMember:    dbus.MakeVariant("Login"),
		},
	}
	for range 2 {
		if _, err := peer.Write(rawMessage(t, call, 7)); err != nil {
			t.Fatal(err)
		}
		<-s.reached
	}
	s.release <- struct{}{}
	if calls.Wait(50 * time.Millisecond) { // only a wrong one can be seen here
		t.Error("one answer ended the wait for both")
	}
	close(s.release)
	if !calls.Wait(20 * time.Second) {
		t.Error("the wait goes on after both answers")
	}
}
