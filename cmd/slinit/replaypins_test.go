package main

import (
	"os"
	"path/filepath"
	"testing"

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
	replayPins(intents, set, loader.ServiceSuffixTarget, store, logger)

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
