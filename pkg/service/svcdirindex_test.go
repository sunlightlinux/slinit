package service

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The index of service directories answers dirInUse as a look at every
// service does, whatever has changed between two questions: settings, what a
// start opened, stops, services coming, going and replaced.
func TestServiceDirIndexAgreesWithTheScan(t *testing.T) {
	rnd := rand.New(rand.NewSource(5))
	paths := []string{"/l/a", "/l/a/b", "/l/ab", "/l/a/b/c", "/l", "/r/a", "/r/a/b"}
	pick := func() string { return paths[rnd.Intn(len(paths))] }
	yes, no := 0, 0
	for g := range 300 {
		set := NewServiceSet(&testLogger{})
		n := 0
		dirs := func() []process.ServiceDir {
			var out []process.ServiceDir
			for range rnd.Intn(3) {
				out = append(out, process.ServiceDir{Path: pick()})
			}
			return out
		}
		add := func(name string) Service {
			s := NewScriptedService(set, name)
			s.Record().SetServiceDirs(dirs(), 0)
			return s
		}
		for step := range 60 {
			all := set.ListServices()
			var s Service
			if len(all) > 0 {
				s = all[rnd.Intn(len(all))]
			}
			switch op := rnd.Intn(10); {
			case s == nil || op == 0 && len(all) < 6:
				set.AddService(add(fmt.Sprintf("s%d", n)))
				n++
			case op == 1:
				set.RemoveService(s)
			case op == 2:
				set.ReplaceService(s, add(s.Name()))
			case op == 3:
				s.Record().SetServiceDirs(dirs(), 0)
			case op <= 5:
				s.Record().state.Store(StateStarted)
			case op <= 7:
				s.Record().state.Store(StateStarted)
				s.Record().noteServiceDirID(pick(), process.DirID{Dev: 1, Ino: 1})
			case op == 8:
				s.Record().state.Store(StateStopped)
				s.Record().dirIDs = nil
			}
			all = set.ListServices()
			if len(all) == 0 {
				continue
			}
			self, dir := all[rnd.Intn(len(all))].Record(), pick()
			want := false
			for _, s := range all {
				if s.Record() == self || s.State() == StateStopped {
					continue
				}
				for _, p := range s.Record().serviceDirPaths() {
					want = want || p == dir || strings.HasPrefix(p, dir+"/")
				}
			}
			if got := set.dirInUse(dir, self); got != want {
				t.Fatalf("set %d, step %d: %s in use: %v, the scan says %v", g, step, dir, got, want)
			}
			if want {
				yes++
			} else {
				no++
			}
		}
	}
	if yes < 2000 || no < 2000 {
		t.Fatalf("%d yes, %d no: the test looks at one answer only", yes, no)
	}
}

// Each stop of a dynamic-user service asks who else uses its directory.
func BenchmarkServiceDirsInUse(b *testing.B) {
	for _, n := range []int{500, 2000, 8000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			set := NewServiceSet(&testLogger{})
			all := make([]Service, n)
			for i := range all {
				all[i] = NewScriptedService(set, fmt.Sprintf("s%d", i))
				all[i].Record().SetServiceDirs([]process.ServiceDir{{Path: fmt.Sprintf("/var/lib/s%d", i)}}, 0)
				set.AddService(all[i])
				all[i].Record().state.Store(StateStarted)
			}
			b.ResetTimer()
			for range b.N {
				for i, s := range all {
					if set.dirInUse(s.Record().serviceDirs[0].Path, s.Record()) {
						b.Fatal(i)
					}
				}
			}
		})
	}
}
