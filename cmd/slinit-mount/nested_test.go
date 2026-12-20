package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/autofs"
)

// The files are read by name, which says nothing of where their mount
// points lie: an outer one set up after an inner one hid it. Two files
// for one mount point were both mounted.
func TestLoadUnitsOrderAndDuplicates(t *testing.T) {
	dir := t.TempDir()
	for name, where := range map[string]string{
		"a-inner": "/srv/media/data", "b-outer": "/srv/media/", "c-old": "/opt/x", "d-new": "/opt//x/",
		"e-other": "/srv/media-2",
	} {
		unit := "what = /" + name + "\nwhere = " + where + "\ntype = none\n"
		if err := os.WriteFile(filepath.Join(dir, name+".mount"), []byte(unit), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var logged bytes.Buffer
	units, err := loadUnits([]string{dir}, log.New(&logged, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range units {
		got = append(got, u.Name+" "+u.Where)
	}
	outer, inner := slices.Index(got, "b-outer /srv/media"), slices.Index(got, "a-inner /srv/media/data")
	if len(got) != 4 || outer < 0 || inner < outer || !slices.Contains(got, "d-new /opt/x") {
		t.Errorf("units: %q", got)
	}
	if n := strings.Count(logged.String(), "WARNING"); n != 1 || !strings.Contains(logged.String(), "both for /opt/x; using d-new") {
		t.Errorf("logged: %s", logged.String())
	}
}

func TestUnitsToTakeDown(t *testing.T) {
	units := func(spec ...string) map[string]*autofs.MountUnit {
		m := map[string]*autofs.MountUnit{}
		for _, s := range spec {
			where, what, _ := strings.Cut(s, "=")
			what, after, _ := strings.Cut(what, "@")
			m[where] = &autofs.MountUnit{Where: where, What: what, After: strings.Fields(after)}
		}
		return m
	}
	active := units("/srv=a", "/srv/data=b", "/srv/data/x=c", "/srv2=d")
	for _, c := range []struct {
		what string
		next map[string]*autofs.MountUnit
		want []string
	}{
		{"nothing changed", units("/srv=a", "/srv/data=b", "/srv/data/x=c", "/srv2=d"), nil},
		{"the outer one changed", units("/srv=NEW", "/srv/data=b", "/srv/data/x=c", "/srv2=d"),
			[]string{"/srv/data/x", "/srv/data", "/srv"}},
		{"the middle one gone", units("/srv=a", "/srv/data/x=c", "/srv2=d"), []string{"/srv/data/x", "/srv/data"}},
		{"the innermost changed", units("/srv=a", "/srv/data=b", "/srv/data/x=NEW", "/srv2=d"), []string{"/srv/data/x"}},
		{"a new one above all", units("/=r", "/srv=a", "/srv/data=b", "/srv/data/x=c", "/srv2=d"),
			[]string{"/srv2", "/srv/data/x", "/srv/data", "/srv"}},
		{"a new one that waits", units("/=r@net", "/srv=a", "/srv/data=b", "/srv/data/x=c", "/srv2=d"), nil},
	} {
		if got := unitsToTakeDown(active, c.next); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// The outer mount point is detached with all below it, so the inner ones
// go first.
func TestCloseAllInnerFirst(t *testing.T) {
	fdMap := map[int]*mountInfo{}
	for i, where := range []string{"/srv", "/srv/data/x", "/opt", "/srv/data"} {
		fdMap[i] = &mountInfo{am: &autofs.AutofsMount{}, unit: &autofs.MountUnit{Where: where}}
	}
	var closed []string
	d := &daemon{logger: quietLogger(), fdMap: fdMap, closeMount: func(am *autofs.AutofsMount) error {
		for _, mi := range fdMap {
			if mi.am == am {
				closed = append(closed, mi.unit.Where)
			}
		}
		return nil
	}}
	d.closeAll()
	if want := []string{"/srv/data/x", "/srv/data", "/srv", "/opt"}; !slices.Equal(closed, want) {
		t.Errorf("closed %q, want %q", closed, want)
	}
}

// An outer mount point that had to wait for its services is set up after
// the inner ones: they are made again on top of it.
func TestLateOuterMountPointDoesNotHideInnerOnes(t *testing.T) {
	var did []string
	fdMap := map[int]*mountInfo{}
	for i, where := range []string{"/srv/data", "/srv/data/x", "/srv2"} {
		// Descriptors nothing has: epoll_ctl just fails on them.
		fdMap[1<<20+i] = &mountInfo{am: &autofs.AutofsMount{}, unit: &autofs.MountUnit{Where: where}}
	}
	wheres := map[*autofs.AutofsMount]string{}
	d := &daemon{
		logger: quietLogger(), epfd: -1, fdMap: fdMap, pending: map[string]*pendingUnit{},
		setup: func(mu *autofs.MountUnit) (*autofs.AutofsMount, error) {
			did = append(did, "set up "+mu.Where)
			return nil, os.ErrPermission
		},
		closeMount: func(am *autofs.AutofsMount) error { did = append(did, "close "+wheres[am]); return nil },
	}
	for _, mi := range fdMap {
		wheres[mi.am] = mi.unit.Where
		d.activeMounts = append(d.activeMounts, mi.am)
	}
	pu := &pendingUnit{unit: &autofs.MountUnit{Where: "/srv", After: []string{"net"}}}
	d.pending["/srv"], d.ready = pu, []*pendingUnit{pu}
	d.takeReady()
	want := []string{"close /srv/data/x", "close /srv/data", "set up /srv", "set up /srv/data", "set up /srv/data/x"}
	if !slices.Equal(did, want) {
		t.Errorf("did %q, want %q", did, want)
	}
	if len(d.fdMap) != 1 || len(d.activeMounts) != 1 {
		t.Errorf("%d pipes and %d mounts left, want the one of /srv2", len(d.fdMap), len(d.activeMounts))
	}
}
