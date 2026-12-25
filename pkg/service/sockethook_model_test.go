package service

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Random starts, stops and restarts: the commands never overlap, are always
// in order, and a service left STARTED has its socket's file though each
// post-stop removes it.
func TestSocketHookModel(t *testing.T) {
	for seed := int64(1); seed <= 8; seed++ {
		t.Run(itoa(uint64(seed)), func(t *testing.T) {
			t.Parallel()
			socketHookModel(t, seed)
		})
	}
}

func socketHookModel(t *testing.T, seed int64) {
	r := rand.New(rand.NewSource(seed))
	set, _ := newTestSet()
	dir := t.TempDir()
	file := filepath.Join(dir, "log")
	type one struct {
		s    *ProcessService
		sock string
		log  string
	}
	var all []one
	for i := 0; i < 4; i++ {
		o := one{sock: filepath.Join(dir, "s"+itoa(uint64(i))), log: file + itoa(uint64(i))}
		say := func(what, extra string) []string {
			return []string{"/bin/sh", "-c", `echo "<$1" >> "$3"; sleep 0.0$4; ` + extra + `; echo "$1>" >> "$3"`, "sh", what, o.sock, o.log, itoa(uint64(r.Intn(9)))}
		}
		o.s = NewProcessService(set, "m"+itoa(uint64(i)))
		set.AddService(o.s)
		o.s.SetCommand([]string{"/bin/sleep", "60"})
		if i == 1 {
			o.s.SetCommand([]string{"/bin/sh", "-c", "sleep 0.03; exit 1"})
			o.s.Record().SetAutoRestart(RestartAlways)
			o.s.SetRestartLimits(0, 0)
		}
		o.s.Record().SetSocketDetails(o.sock, 0600, -1, -1)
		o.s.Record().SetSocketPaths([]string{o.sock})
		opt := SocketOptions{PostStart: say("post", ":"), PostStop: say("stop", `rm -f "$2"`)}
		if i != 2 {
			opt.PreStart = say("pre", `test ! -S "$2" || echo LIVE >> "$3"`)
		}
		o.s.Record().SetSocketOptions(opt)
		all = append(all, o)
	}
	for n := 0; n < 40; n++ {
		o := all[r.Intn(len(all))]
		switch r.Intn(3) {
		case 0:
			set.StopService(o.s)
		case 1:
			set.StartService(o.s)
		case 2:
			set.StopService(o.s)
			set.StartService(o.s)
		}
		time.Sleep(time.Duration(r.Intn(25)) * time.Millisecond)
	}
	for _, o := range all {
		set.StartService(o.s)
	}
	for i, o := range all {
		if st := waitState(t, o.s, StateStarted, 20*time.Second); st != StateStarted {
			t.Errorf("seed %d m%d: %v", seed, i, st)
		}
		for end := time.Now().Add(10 * time.Second); !o.s.socketHook.Load().ended() && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if _, err := os.Lstat(o.sock); err != nil {
			t.Errorf("seed %d m%d: STARTED without its socket: %v", seed, i, err)
		}
		b, _ := os.ReadFile(o.log)
		// A cut command has no end line, so only a finished one's end can
		// follow another's beginning.
		lines, last := strings.Fields(string(b)), ""
		for _, l := range lines {
			if l == "LIVE" {
				t.Errorf("seed %d m%d: pre-start with a live socket", seed, i)
			}
			if e, ok := strings.CutSuffix(l, ">"); ok && last != "<"+e {
				t.Errorf("seed %d m%d: overlap at %s after %s: %v", seed, i, l, last, lines)
				break
			}
			if l == "<post" && last != "pre>" && i != 2 {
				t.Errorf("seed %d m%d: post after %s: %v", seed, i, last, lines)
				break
			}
			last = l
		}
	}
	for _, o := range all {
		set.StopService(o.s)
	}
	for i, o := range all {
		if st := waitState(t, o.s, StateStopped, 20*time.Second); st != StateStopped {
			t.Errorf("seed %d m%d: %v at the end", seed, i, st)
		}
		set.WithGraphLock(func() {}) // STOPPED is published before the sockets are closed
		for end := time.Now().Add(10 * time.Second); !o.s.socketHook.Load().ended(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("seed %d m%d: a command left", seed, i)
			}
		}
		if _, err := os.Lstat(o.sock); err == nil {
			t.Errorf("seed %d m%d: socket left", seed, i)
		}
	}
}
