package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/persist"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A pin recorded under NAME.service, from when that was a service of
// its own, is the service NAME's: replayed on it and moved to its name,
// where unpin clears it. It used to be skipped as an unknown service
// and stay in the store for good.
func TestReplayPinsFollowsTheServiceSuffix(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "sd")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"web":         "type = internal\n",
		"db":          "type = internal\n",
		"odd.service": "type = internal\n", // a description of that very name
	} {
		if err := os.WriteFile(filepath.Join(sd, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	loader := config.NewDirLoader(set, []string{sd})
	set.SetLoader(loader)
	for _, n := range []string{"web", "db", "odd.service"} {
		if _, err := loader.LoadService(n); err != nil {
			t.Fatal(err)
		}
	}
	store := persist.NewPinStore(filepath.Join(root, "pins"))
	for name, intent := range map[string]string{
		"web.service": persist.IntentPinnedStopped, // only under the old name
		"db.service":  persist.IntentPinnedStarted, // under both: the service's own decides
		"db":          persist.IntentPinnedStopped,
		"odd.service": persist.IntentPinnedStopped, // its own name: stays
		"gone":        persist.IntentPinnedStopped,
	} {
		if err := store.Set(name, intent); err != nil {
			t.Fatal(err)
		}
	}
	intents, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	replayPins(intents, nil, set, loader.ServiceSuffixTarget, store, logger)

	for _, n := range []string{"web", "db", "odd.service"} {
		rec := set.FindService(n, false).Record()
		if !rec.IsStopPinned() || rec.IsStartPinned() {
			t.Errorf("%s: stop-pinned %v, start-pinned %v; want pinned stopped", n, rec.IsStopPinned(), rec.IsStartPinned())
		}
	}
	after, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"web": persist.IntentPinnedStopped, "db": persist.IntentPinnedStopped,
		"odd.service": persist.IntentPinnedStopped, "gone": persist.IntentPinnedStopped}
	if len(after) != len(want) {
		t.Errorf("store after the replay: %v, want %v", after, want)
	}
	for k, v := range want {
		if after[k] != v {
			t.Errorf("store[%s] = %q, want %q (store %v)", k, after[k], v, after)
		}
	}
}

// Where /var is a file system of its own the boot mounts it, after the pins
// were looked for: they are looked for again when the boot is over.
func TestRestorePinsFromAMountedStore(t *testing.T) {
	for _, rescue := range []bool{false, true} {
		root := t.TempDir()
		logger := logging.New(logging.LevelInfo)
		log := &syncBuffer{}
		logger.SetOutput(log)
		set := service.NewServiceSet(logger)
		boot := service.NewInternalService(set, "boot")
		db := service.NewInternalService(set, "db")
		web := service.NewInternalService(set, "web")
		for _, s := range []service.Service{boot, db, web} {
			set.AddService(s)
		}
		set.SetBootServiceName("boot")
		noSuffix := func(string) (string, bool) { return "", false }
		// What lies under the mount point: a pin the disk has the other
		// way round, and a damaged one.
		under := persist.NewPinStore(filepath.Join(root, "var/intent"))
		if err := under.Set("web", persist.IntentPinnedStopped); err != nil {
			t.Fatal(err)
		}
		restorePins(persist.NewPinStore(filepath.Join(root, "var/intent")), set, noSuffix, rescue, logger)

		if err := os.WriteFile(filepath.Join(root, "var/intent/mail"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		// The same damage on the disk.
		if err := os.MkdirAll(filepath.Join(root, "disk/intent"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "disk/intent/mail"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		// The mount.
		if err := os.Rename(filepath.Join(root, "var"), filepath.Join(root, "covered")); err != nil {
			t.Fatal(err)
		}
		disk := persist.NewPinStore(filepath.Join(root, "disk/intent"))
		if err := disk.Set("db", persist.IntentPinnedStopped); err != nil {
			t.Fatal(err)
		}
		if err := disk.Set("web", persist.IntentPinnedStarted); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(root, "disk"), filepath.Join(root, "var")); err != nil {
			t.Fatal(err)
		}
		set.StartService(boot)
		// Run after what the end of the boot has to do was started.
		over := make(chan struct{})
		set.WhenBooted(func() { close(over) })
		<-over

		pinned := func() (stopped, started bool) {
			set.WithGraphLock(func() {
				stopped = db.Record().IsStopPinned()
				started = web.Record().IsStartPinned() && web.State() == service.StateStarted
			})
			return
		}
		if rescue {
			if a, b := pinned(); a || b {
				t.Errorf("rescue mode: db stop-pinned %v, web started and pinned %v", a, b)
			}
			continue
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			a, b := pinned()
			if a && b {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("db stop-pinned %v, web started and pinned %v, want both", a, b)
			}
			time.Sleep(time.Millisecond)
		}
		if n := strings.Count(log.String(), `the pin of "mail" is lost`); n != 1 {
			t.Errorf("the damaged pin is logged %d times, want once:\n%s", n, log.String())
		}
	}
}

// A pin replayed once the shutdown has begun would hold it up.
func TestReplayPinsStartsNothingInAShutdown(t *testing.T) {
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	web := service.NewInternalService(set, "web")
	set.AddService(web)
	set.StopAllServices(service.ShutdownReboot)
	replayPins(map[string]string{"web": persist.IntentPinnedStarted}, nil, set,
		func(string) (string, bool) { return "", false }, persist.NewPinStore(""), logger)
	if web.State() != service.StateStopped || web.Record().IsStartPinned() {
		t.Errorf("web is %v, start-pinned %v", web.State(), web.Record().IsStartPinned())
	}
}

// syncBuffer is a log that is read while it is written.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
