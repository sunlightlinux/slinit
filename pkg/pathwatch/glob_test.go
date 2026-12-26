package pathwatch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// globReg registers one pattern and returns the matches it fires for.
func globReg(t *testing.T, w *Watcher, pattern string) (*Registration, chan string) {
	t.Helper()
	fired := make(chan string, 16)
	r, err := w.Register("test", []Spec{{Path: pattern, Trigger: TriggerExistsGlob}}, func(s Spec) { fired <- s.Path })
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Specs(); len(got) != 1 || got[0].Path != filepath.Clean(pattern) {
		t.Fatalf("Specs() = %v, want the pattern", got)
	}
	return r, fired
}

func wantFire(t *testing.T, fired chan string, want string) {
	t.Helper()
	select {
	case got := <-fired:
		if got != want {
			t.Fatalf("fired for %s, want %s", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("not fired for %s", want)
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// A pattern fires for the first name that matches it, not for others, and
// again for one that is there when the service has stopped.
func TestGlobFiresForAMatch(t *testing.T) {
	d := t.TempDir()
	w := newWatcher(t)
	r, fired := globReg(t, w, d+"/*.req")
	touch(t, d+"/a.tmp")
	touch(t, d+"/.hidden.req")
	// Events come in order: b.req firing first means the two above did not.
	touch(t, d+"/b.req")
	wantFire(t, fired, d+"/b.req")

	os.Remove(d + "/b.req")
	r.Rearm()
	if err := os.Rename(d+"/a.tmp", d+"/c.req"); err != nil {
		t.Fatal(err)
	}
	wantFire(t, fired, d+"/c.req")
	r.Rearm() // c.req still there
	wantFire(t, fired, d+"/c.req")

	// RearmNext waits for something new.
	r.RearmNext()
	select {
	case p := <-fired:
		t.Fatalf("RearmNext fired at once, for %s", p)
	default:
	}
	touch(t, d+"/a.req")
	wantFire(t, fired, d+"/a.req")
}

// The directory of the first wildcard need not be there, may go away and
// come back, and the pattern may go on below what matches.
func TestGlobDirectoryComesLater(t *testing.T) {
	d := t.TempDir()
	w := newWatcher(t)
	r, fired := globReg(t, w, d+"/srv/spool/job-*/ready")
	mkdir(t, d+"/srv/spool")
	stage := d + "/job-1"
	mkdir(t, stage)
	touch(t, stage+"/ready")
	if err := os.Rename(stage, d+"/srv/spool/job-1"); err != nil {
		t.Fatal(err)
	}
	wantFire(t, fired, d+"/srv/spool/job-1/ready")

	if err := os.RemoveAll(d + "/srv"); err != nil {
		t.Fatal(err)
	}
	r.Rearm()
	mkdir(t, d+"/new/spool/job-2")
	touch(t, d+"/new/spool/job-2/ready")
	if err := os.Rename(d+"/new", d+"/srv"); err != nil {
		t.Fatal(err)
	}
	wantFire(t, fired, d+"/srv/spool/job-2/ready")
}

func TestGlobBraces(t *testing.T) {
	d := t.TempDir()
	w := newWatcher(t)
	_, fired := globReg(t, w, d+"/{on,sub/x}")
	touch(t, d+"/off")
	mkdir(t, d+"/stage")
	touch(t, d+"/stage/x")
	if err := os.Rename(d+"/stage", d+"/sub"); err != nil {
		t.Fatal(err)
	}
	wantFire(t, fired, d+"/sub/x")
}

// MakeDirectories makes no directory with a wildcard in its name.
func TestGlobMakesNoDirectory(t *testing.T) {
	d := t.TempDir()
	if errs := MakeDirectories([]Spec{{Path: d + "/a/*", Trigger: TriggerExistsGlob}}, 0o755); errs != nil {
		t.Fatal(errs)
	}
	if _, err := os.Lstat(d + "/a"); err == nil {
		t.Error("made the directory of a pattern")
	}
}
