package journal

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// The SYSLOG_FACILITY maps are shared by every /dev/log and kernel
// event of a facility (FacilityFields), so nothing that handles such an
// event may write to its Fields. This drives the /dev/log reader, the
// kmsg reader, the ring, a subscriber, the events socket encoder and a
// match query while another goroutine reads the maps: under -race a
// writer on any of those paths is a reported race, and without -race
// the maps are checked to be intact afterwards.
func TestFacilityFieldsStayShared(t *testing.T) {
	InitIDs("testhost")
	dir := t.TempDir()
	evSock := filepath.Join(dir, "events.sock")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: evSock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // drain what the emitter publishes
		b := make([]byte, MaxEventSize)
		for {
			if _, err := ln.Read(b); err != nil {
				return
			}
		}
	}()
	buf := NewEventBuffer(256)
	em := NewEmitter(buf, evSock)
	defer em.Close()
	sub, unsub := em.Subscribe(1024)
	defer unsub()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // a reader of the shared maps
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, f := range []int{0, 1, 4, 10} {
				_ = FacilityFields(f)["SYSLOG_FACILITY"]
			}
		}
	}()
	go func() { // a subscriber that renders what it gets
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case e := <-sub:
				e.EachExportField(func(string, string) {})
			}
		}
	}()

	sr, err := NewSyslogReader(em, filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	sr.self = -1 // the messages come from this process; take them
	go sr.Run(context.Background())
	defer sr.Stop()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	kr := &KmsgReader{emitter: em, file: pr, stop: make(chan struct{}), done: make(chan struct{})}
	go kr.Run(context.Background())
	defer kr.Stop()

	c, err := net.Dial("unixgram", filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 50; i++ {
		_, _ = c.Write([]byte("<38>sshd[1]: auth " + strconv.Itoa(i)))
		_, _ = c.Write([]byte("<86>sudo: authpriv"))
		_, _ = io.WriteString(pw, "6,"+strconv.Itoa(i)+",1,-;kernel\n")
	}
	deadline := time.Now().Add(3 * time.Second)
	for buf.Len() < 150 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	q := QueryFilter{MinPriority: -1, Matches: [][]string{{"SYSLOG_FACILITY=4", "SYSLOG_FACILITY=0"}}}
	if err := q.CompileMatches(); err != nil {
		t.Fatal(err)
	}
	if evs, _ := buf.Query(q, 0); len(evs) != 100 {
		t.Errorf("%d auth and kern entries, want 100 (ring holds %d)", len(evs), buf.Len())
	}
	close(stop)
	wg.Wait()

	for i := range facilityFields {
		m := facilityFields[i]
		if len(m) != 1 || m["SYSLOG_FACILITY"] != strconv.Itoa(i) {
			t.Fatalf("shared Fields map of facility %d was written to: %v", i, m)
		}
	}
}
