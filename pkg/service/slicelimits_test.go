package service

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// sliceRig has slices in a directory in place of the cgroup hierarchy, and
// starts that only collect what they would write there.
type sliceRig struct {
	t    *testing.T
	set  *ServiceSet
	root string
}

func newSliceRig(t *testing.T) *sliceRig {
	set, _ := newTestSet()
	g := &sliceRig{t, set, t.TempDir()}
	set.SetSliceRoot(g.root)
	g.mkdir("a.slice/a-b.slice")
	set.queueMu.Lock()
	t.Cleanup(set.queueMu.Unlock)
	return g
}

func (g *sliceRig) mkdir(slice string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Join(g.root, slice), 0o755); err != nil {
		g.t.Fatal(err)
	}
}

func (g *sliceRig) file(name, text string) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.root, name), []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

// sliceSets reads "SLICE FILE=VALUE" words.
func sliceSets(words ...string) (out []SliceSetting) {
	for _, w := range words {
		slice, kv, _ := strings.Cut(w, " ")
		k, v, _ := strings.Cut(kv, "=")
		out = append(out, SliceSetting{Slice: slice, CgroupSetting: process.CgroupSetting{File: k, Value: v}})
	}
	return out
}

func (g *sliceRig) service(name string, settings ...string) *ServiceRecord {
	s := NewProcessService(g.set, name)
	g.set.AddService(s)
	s.Record().SetSlice("a.slice/a-b.slice")
	s.Record().SetSliceSettings(sliceSets(settings...))
	return s.Record()
}

// start starts r and wants these writes, "SLICE FILE=VALUE"; those of a file
// in refuse fail.
func (g *sliceRig) start(what string, r *ServiceRecord, refuse string, want ...string) {
	g.t.Helper()
	var p process.ExecParams
	r.ApplyStartCgroups(&p)
	var got []string
	for _, s := range p.SliceSettings {
		var err error
		for _, v := range s.Settings {
			got = append(got, strings.TrimPrefix(s.Path, g.root+"/")+" "+v.File+"="+v.Value)
			if v.File == refuse {
				err = errors.New("refused")
			}
		}
		s.Written(err)
	}
	if !slices.Equal(got, want) {
		g.t.Errorf("%s: wrote %q, want %q", what, got, want)
	}
}

// settle lets go of the lock until no write is under way.
func (g *sliceRig) settle() {
	g.t.Helper()
	busy := func() bool {
		for _, st := range g.set.sliceStates {
			for _, v := range st.values {
				if v.writing {
					return true
				}
			}
		}
		return false
	}
	for end := time.Now().Add(10 * time.Second); busy(); {
		if time.Now().After(end) {
			g.t.Fatal("a write does not end")
		}
		g.set.queueMu.Unlock()
		time.Sleep(time.Millisecond)
		g.set.queueMu.Lock()
	}
}

const (
	sliceTop = "a.slice "
	sliceIn  = "a.slice/a-b.slice "
)

// The values of a slice are written by the first start of a service in it,
// the outer slice's first, and not again by a later one.
func TestSliceSettingsWrittenOnce(t *testing.T) {
	g := newSliceRig(t)
	limits := []string{sliceIn + "cpu.weight=50", sliceTop + "memory.max=1G", sliceTop + "pids.max=9"}
	one, two := g.service("one", limits...), g.service("two", limits...)
	g.start("the first start", one, "", limits[1], limits[2], limits[0])
	g.start("again", one, "")
	g.start("another service of the slice", two, "")

	// Another cgroup of that name has none of the values. The old one is
	// moved, for the new one not to get its inode number.
	if err := os.Rename(g.root+"/a.slice/a-b.slice", g.root+"/old"); err != nil {
		t.Fatal(err)
	}
	g.start("a slice whose cgroup is gone", two, "", limits[0])
	g.mkdir("a.slice/a-b.slice")
	g.start("a slice made again by someone else", two, "", limits[0])
	g.start("after that", one, "")

	two.SetCgroupPath("/sys/fs/cgroup/elsewhere")
	two.SetSliceSettings(sliceSets(sliceTop + "pids.max=10"))
	g.start("a service with a cgroup of its own", two, "")
}

// Without a slice-setting anywhere a start looks at nothing.
func TestSliceSettingsNone(t *testing.T) {
	g := newSliceRig(t)
	g.start("no limits", g.service("one"), "")
	if g.set.sliceStates != nil {
		t.Errorf("state kept: %v", g.set.sliceStates)
	}
}

// Services that bring different values, read at different times, do not
// write over each other: the description loaded last counts.
func TestSliceSettingsOfSeveralServices(t *testing.T) {
	g := newSliceRig(t)
	a, b := g.service("a", sliceTop+"memory.max=4G"), g.service("b", sliceTop+"memory.max=2G")
	g.start("a", a, "", sliceTop+"memory.max=2G")
	g.start("b", b, "")
	g.start("a again", a, "")
	c := g.service("c", sliceTop+"pids.max=9")
	g.start("c, with another limit", c, "", sliceTop+"pids.max=9")
	g.start("a after c", a, "")
	a.SetSliceSettings(sliceSets(sliceTop + "memory.max=5G"))
	g.start("a loaded again", c, "", sliceTop+"memory.max=5G")
}

// A limit no service names any more is lifted, the last one too, by the
// next start of any service of the slice.
func TestSliceSettingsLifted(t *testing.T) {
	g := newSliceRig(t)
	a, b := g.service("a", sliceTop+"memory.max=4G", sliceTop+"pids.max=9"), g.service("b", sliceTop+"memory.max=4G")
	g.start("a", a, "", sliceTop+"memory.max=4G", sliceTop+"pids.max=9")
	a.SetSliceSettings(nil)
	g.start("b still names memory.max", b, "", sliceTop+"pids.max=max")
	b.SetSliceSettings(nil)
	g.start("nobody does, the lift refused", a, "memory.max", sliceTop+"memory.max=max")
	g.start("a", a, "", sliceTop+"memory.max=max")
	g.start("a again", a, "")
}

// A refused value is tried again by each start, alone.
func TestSliceSettingsRefused(t *testing.T) {
	g := newSliceRig(t)
	a := g.service("a", sliceTop+"memory.max=4G", sliceTop+"io.weight=50")
	g.start("the first", a, "io.weight", sliceTop+"memory.max=4G", sliceTop+"io.weight=50")
	g.start("the second", a, "io.weight", sliceTop+"io.weight=50")
	g.start("the third", a, "", sliceTop+"io.weight=50")
	g.start("the fourth", a, "")
}

// With services running in the slice the writes that work through their
// memory are not the start's, which holds the lock, and a limit below what
// they use is left alone.
func TestSliceSettingsUnderRunningServices(t *testing.T) {
	g := newSliceRig(t)
	wrote := make(chan string, 8)
	old := writeStartupCgroup
	writeStartupCgroup = func(dir string, s process.CgroupSetting) error {
		// The test itself holds the lock now and then: a writer that has it
		// never gets it.
		for end := time.Now().Add(10 * time.Second); !g.set.queueMu.TryLock(); time.Sleep(100 * time.Microsecond) {
			if time.Now().After(end) {
				t.Errorf("%s written under the lock", s.File)
				return nil
			}
		}
		g.set.queueMu.Unlock()
		wrote <- strings.TrimPrefix(dir, g.root+"/") + " " + s.File + "=" + s.Value
		return nil
	}
	defer func() { writeStartupCgroup = old }()
	g.file("a.slice/cgroup.events", "populated 1\nfrozen 0\n")
	g.file("a.slice/memory.current", "314572800\n")
	g.file("a.slice/memory.max", "max\n")

	settle := func() (got []string) {
		t.Helper()
		g.settle()
		for len(wrote) > 0 {
			got = append(got, <-wrote)
		}
		return got
	}
	want := func(what string, want ...string) {
		t.Helper()
		if got := settle(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: written off the lock %q, want %q", what, got, want)
		}
	}

	a := g.service("a", sliceTop+"memory.max=50M", sliceTop+"pids.max=9")
	g.start("below the use", a, "", sliceTop+"pids.max=9")
	want("below the use")
	a.SetSliceSettings(sliceSets(sliceTop+"memory.max=1G", sliceTop+"pids.max=9"))
	g.start("above the use", a, "")
	want("above the use", sliceTop+"memory.max=1G")
	g.start("again", a, "")
	want("again")

	// Without the controller the start hands it down first.
	a.SetSliceSettings(sliceSets(sliceTop+"memory.max=1G", sliceTop+"pids.max=9", sliceTop+"memory.high=900M"))
	g.start("no memory.high there", a, "", sliceTop+"memory.high=max")
	want("no memory.high there", sliceTop+"memory.high=900M")

	// Two starts before the first one's write is through.
	a.SetSliceSettings(sliceSets(sliceTop + "memory.max=2G"))
	g.file("a.slice/memory.high", "943718400\n")
	g.start("the first of two", a, "", sliceTop+"pids.max=max")
	a.SetSliceSettings(sliceSets(sliceTop + "memory.max=3G"))
	g.start("the second", a, "")
	got := settle()
	if last := slices.DeleteFunc(got, func(s string) bool { return !strings.Contains(s, "memory.max") }); len(last) == 0 || last[len(last)-1] != sliceTop+"memory.max=3G" {
		t.Errorf("two starts: %q, want 3G to be the last", got)
	}
}

// While a write off the lock takes its time, starts go on and do not write
// the key a second time. What they want instead is written after it, also
// the lift of the limit. A write that ends when the slice's cgroup is
// another one by then does not count for the new one.
func TestSliceSettingsDuringAWrite(t *testing.T) {
	g := newSliceRig(t)
	begun, end := make(chan string, 20), make(chan struct{}, 20)
	old := writeStartupCgroup
	writeStartupCgroup = func(_ string, s process.CgroupSetting) error {
		begun <- s.File + "=" + s.Value
		<-end
		return nil
	}
	defer func() { writeStartupCgroup = old }()
	populate := func() {
		g.file("a.slice/cgroup.events", "populated 1\n")
		g.file("a.slice/memory.current", "100\n")
		g.file("a.slice/memory.max", "max\n")
	}
	populate()
	next := func(want string) {
		t.Helper()
		g.set.queueMu.Unlock()
		defer g.set.queueMu.Lock()
		select {
		case got := <-begun:
			if got != want {
				t.Errorf("wrote %s, want %s", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s is not written", want)
		}
	}

	a, b := g.service("a", sliceTop+"memory.max=1G"), g.service("b")
	g.start("a", a, "")
	next("memory.max=1G")
	for range 5 {
		g.start("b meanwhile", b, "")
	}
	a.SetSliceSettings(nil)
	g.start("nobody names the limit any more", b, "")
	if len(begun) != 0 {
		t.Error("a second writer")
	}
	end <- struct{}{}
	next("memory.max=max")
	end <- struct{}{}
	g.settle()
	if v := g.set.sliceStates[g.root+"/a.slice"].values; len(v) != 0 {
		t.Errorf("kept after the lift: %v", v)
	}

	a.SetSliceSettings(sliceSets(sliceTop + "memory.max=2G"))
	g.start("a", a, "")
	next("memory.max=2G")
	if err := os.Rename(g.root+"/a.slice", g.root+"/gone"); err != nil {
		t.Fatal(err)
	}
	g.mkdir("a.slice/a-b.slice")
	populate()
	g.start("a in the new cgroup", a, "")
	next("memory.max=2G")
	end <- struct{}{}
	end <- struct{}{}
	g.settle()
	g.start("a again", a, "")
	if v := g.set.sliceStates[g.root+"/a.slice"].values; len(v) != 1 || len(begun) != 0 {
		t.Errorf("%d values kept, %d more writes", len(v), len(begun))
	}
}

func TestMemoryValue(t *testing.T) {
	for v, want := range map[string]uint64{"0": 0, "4096": 4096, "4k": 4096, "1G": 1 << 30, "max": 1<<64 - 1, "99999999E": 1<<64 - 1} {
		if got, ok := memoryValue(v); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", v, got, ok, want)
		}
	}
	for _, v := range []string{"", "x", "1.5G", "-1"} {
		if _, ok := memoryValue(v); ok {
			t.Errorf("%q taken", v)
		}
	}
}
