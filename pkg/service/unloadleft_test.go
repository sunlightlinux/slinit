package service

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Two services may provide one name: unloading either leaves it with the
// other.
func TestUnloadGivesSharedAliasBack(t *testing.T) {
	set, _ := newTestSet()
	mk := func(n string) Service {
		s := NewInternalService(set, n)
		s.Record().SetProvides("v")
		set.AddService(s)
		return s
	}
	a, b := mk("a"), mk("b")
	if set.FindService("v", false) != b {
		t.Fatal("the last one loaded does not have the name")
	}
	set.UnloadService(b)
	if set.FindService("v", false) != a {
		t.Error("v is not a's once b is unloaded")
	}
	b = mk("b")
	set.UnloadService(a)
	if set.FindService("v", false) != b {
		t.Error("unloading a took v from b")
	}
	set.UnregisterAlias("v", mk("c"))
	if set.FindService("v", false) != b {
		t.Error("v did not go back to b")
	}
	a = set.FindService("c", false)
	x := NewInternalService(set, "x")
	set.AddService(x)
	set.RegisterAlias("v", x) // a link to its description, not provides
	set.UnregisterAlias("v", a)
	if set.FindService("v", false) != x {
		t.Error("c took v from x")
	}
	set.UnloadService(x)
	set.UnloadService(a)
	set.UnloadService(b)
	if set.FindService("v", false) != nil {
		t.Error("v is left behind")
	}
}

// A pinned service unloaded while stopped takes its pin off what it
// depends on, which could not be stopped again otherwise.
func TestUnloadPinnedReleasesDependencyPin(t *testing.T) {
	set, _ := newTestSet()
	a, b := NewInternalService(set, "a"), NewInternalService(set, "b")
	set.AddService(a)
	set.AddService(b)
	a.AddDep(b, DepRegular)
	set.PinStartService(a)
	set.StartService(b)
	if !b.IsStartPinned() {
		t.Fatal("a's pin does not reach b")
	}
	if !set.UnloadServiceIfLone(a, nil) {
		t.Fatal("a was not unloaded")
	}
	if b.IsStartPinned() {
		t.Error("b is still pinned by a, which is gone")
	}
	set.StopService(b)
	if b.State() != StateStopped || set.CountActiveServices() != 0 {
		t.Errorf("b is %v after its stop, %d active", b.State(), set.CountActiveServices())
	}
}

// The mux of a shared logger goes with the last service that needs it.
func TestUnloadDropsSharedLogMux(t *testing.T) {
	for _, lossy := range []bool{false, true} {
		set, _ := newTestSet()
		logger, p1, p2 := NewProcessService(set, "log"), NewProcessService(set, "p1"), NewProcessService(set, "p2")
		for _, s := range []Service{logger, p1, p2} {
			set.AddService(s)
		}
		p1.SetSharedLoggerName("log")
		p2.SetSharedLoggerName("log")
		mux, err := set.GetOrCreateSharedLogMux("log", SharedLogMuxOptions{Lossy: lossy})
		if err != nil {
			t.Fatal(err)
		}
		w, err := mux.AddProducer("p1")
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		set.UnloadService(p1)
		if n := mux.ProducerCount(); n != 0 {
			t.Errorf("lossy %v: %d producers after the unload", lossy, n)
		}
		set.UnloadService(logger)
		if set.GetSharedLogMux("log") != mux {
			t.Errorf("lossy %v: the mux went while p2 still logs to it", lossy)
		}
		set.UnloadService(p2)
		if set.GetSharedLogMux("log") != nil {
			t.Errorf("lossy %v: the mux is still there", lossy)
		}
		if _, err := mux.InputPipe().Stat(); err == nil {
			t.Errorf("lossy %v: its pipe is still open", lossy)
		}
	}
}

// A logger that stopped reading must not hold up the close: its unload
// would wait for good.
func TestSharedLogMuxCloseWithFullPipe(t *testing.T) {
	for _, lossy := range []bool{false, true} {
		mux, err := NewSharedLogMuxWithOptions(SharedLogMuxOptions{Lossy: lossy, QueueSize: 1})
		if err != nil {
			t.Fatal(err)
		}
		w, err := mux.AddProducer("p")
		if err != nil {
			t.Fatal(err)
		}
		// Until nothing takes any more: both pipes are full.
		line := []byte(strings.Repeat("x", 4095) + "\n")
		stuck := func(f *os.File) {
			_ = f.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
			for n := 0; n < 4096; n++ {
				if _, err := f.Write(line); err != nil {
					return
				}
			}
		}
		stuck(w)
		done := make(chan struct{})
		go func() { mux.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("lossy %v: Close waits for the reader that waits for the logger", lossy)
		}
		w.Close()
	}
}
