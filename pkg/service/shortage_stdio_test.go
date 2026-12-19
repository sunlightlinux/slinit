package service

import (
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"testing"
	"time"
)

// A consumer whose producer's pipe cannot be made does not start: it ran
// with nothing to read, beside a producer that later filled its pipe.
func TestConsumerWithoutItsPipe(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	for name, consumer := range map[string]func(*ServiceSet) Service{
		"process": func(set *ServiceSet) Service {
			s := NewProcessService(set, "consumer")
			s.SetCommand([]string{"/bin/sleep", "1000"})
			return s
		},
		"scripted": func(set *ServiceSet) Service {
			s := NewScriptedService(set, "consumer")
			s.SetStartCommand([]string{"/bin/true"})
			return s
		},
		"bgprocess": func(set *ServiceSet) Service {
			s := NewBGProcessService(set, "consumer")
			s.SetCommand([]string{"/bin/true"})
			s.SetPIDFile(filepath.Join(t.TempDir(), "pid"))
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			set, _ := newTestSet()
			producer := NewProcessService(set, "producer")
			producer.SetLogType(LogToPipe)
			set.AddService(producer)
			svc := consumer(set)
			set.AddService(svc)
			producer.Record().SetLogConsumer(svc)
			svc.Record().SetConsumerFor(producer)

			real := newPipe
			swapVar(t, &newPipe, noDescriptors)
			set.StartService(svc)
			if st := svc.State(); st != StateStopped || !svc.Record().DidStartFail() {
				t.Errorf("state = %v, want STOPPED by a failed start", st)
				set.StopService(svc)
				waitState(t, svc, StateStopped, 20*time.Second)
			}
			newPipe = real
			if name != "process" {
				return
			}
			// With a descriptor to be had it starts.
			set.StartService(svc)
			if st := waitState(t, svc, StateStarted, 20*time.Second); st != StateStarted {
				t.Errorf("state = %v, want STARTED", st)
			}
			stopAndWait(t, set, svc)
		})
	}
}

// Nor does a service start without the control connection it was promised,
// and nothing made for the start is left open.
func TestPassCSFDWithoutDescriptors(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	swapVar(t, &newCSPair, func() (net.Conn, *os.File, error) {
		return nil, nil, os.NewSyscallError("socketpair", syscall.EMFILE)
	})
	dir := t.TempDir()
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetCommand([]string{"/bin/sleep", "1000"})
	svc.SetLogType(LogToBuffer)
	svc.SetLogBufMax(4096)
	svc.SetReadyNotification(3, "")
	svc.Record().Flags.PassCSFD = true
	set.AddService(svc)
	before := openPipesAndFiles(t, dir)
	set.StartService(svc)
	if st := svc.State(); st != StateStopped {
		t.Errorf("state = %v, want STOPPED", st)
		stopAndWait(t, set, svc)
	}
	waitUntil(t, "the start's descriptors to be closed", func() bool {
		for l, n := range openPipesAndFiles(t, dir) {
			if n > before[l] {
				return false
			}
		}
		return true
	})
}
