package config

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// plainUnitNames is systemdUnitNames as it was up to 4.22: it goes through
// every name of the unit directories. What it returns is what the lookups
// must.
func plainUnitNames(unitDirs []string, unit string) (id string, aliases []string, err error) {
	ext := filepath.Ext(unit)
	links := map[string]*[2]string{} // name -> the name it leads to, the link's path
	in := unitDirSet{dirs: unitDirs}
	for i, dir := range unitDirs {
		if slices.Contains(unitDirs[:i], dir) {
			continue
		}
		d, err := unitLinksIn(dir)
		if err != nil {
			return "", nil, err
		}
		for name, to := range d.links {
			// The directory of the higher priority decides for a name.
			if _, seen := links[name]; !seen && filepath.Ext(name) == ext {
				links[name] = &[2]string{}
				if in.has(to) {
					*links[name] = [2]string{filepath.Base(to), filepath.Join(dir, name)}
				}
			}
		}
		for f := range d.files {
			if _, seen := links[f]; !seen && filepath.Ext(f) == ext {
				links[f] = &[2]string{}
			}
		}
	}
	// An instance a unit directory has no file for is its template's.
	_, instance, _ := cutInstance(strings.TrimSuffix(unit, ext))
	inst := func(name string) string {
		if p, i, ok := cutInstance(strings.TrimSuffix(name, ext)); ok && i == "" && instance != "" {
			return p + "@" + instance + ext
		}
		return name
	}
	next := func(name string) (to, path string) {
		l, ok := links[name]
		if p, i, isInst := cutInstance(strings.TrimSuffix(name, ext)); !ok && isInst && i != "" {
			l = links[p+"@"+ext]
		}
		if l == nil {
			return "", ""
		}
		return l[0], l[1]
	}
	leadsTo := func(name string) string {
		for range maxAliasHops {
			to, path := next(name)
			// Only to a unit of the same type and instance that the unit
			// directories have, where the link does lead to a file.
			if to == "" || filepath.Ext(to) != ext {
				return name
			}
			if _, known := links[to]; !known {
				if p, _, isInst := cutInstance(strings.TrimSuffix(to, ext)); !isInst || links[p+"@"+ext] == nil {
					return name
				}
			}
			if real, err := filepath.EvalSymlinks(path); err != nil || filepath.Ext(real) != ext {
				return name
			}
			to = inst(to)
			_, i, isInst := cutInstance(strings.TrimSuffix(to, ext))
			if _, was, wasInst := cutInstance(strings.TrimSuffix(name, ext)); to == name || i != was || isInst != wasInst {
				return name
			}
			name = to
		}
		return name
	}
	id = leadsTo(unit)
	// Most links lead elsewhere in one step; the others are followed.
	reach := map[string]bool{id: true}
	for grown := true; grown && len(aliases) < maxAliasNames; {
		grown = false
		for name, l := range links {
			if l[0] == "" {
				continue
			}
			a := inst(name)
			if !reach[a] && reach[inst(l[0])] && leadsTo(a) == id {
				reach[a], grown = true, true
				aliases = append(aliases, a)
			}
		}
	}
	slices.Sort(aliases)
	return id, aliases, nil
}

// The names of every unit of trees of random files, masks and links, to
// each other, to templates and instances, through a second name of a
// directory and out of them, are those the plain walk finds.
func TestSystemdUnitNamesAsThePlainWalk(t *testing.T) {
	var names []string
	for _, p := range []string{"a", "b", "c-d", "e@", "f@", "e@x", "f@x", "g@x", "e@y"} {
		names = append(names, p+".service", p+".socket")
	}
	asked := append(slices.Clone(names), "g@.service", "f@y.service", "none.service", "none@x.service")
	renamed, withOthers := 0, 0
	for seed := range int64(200) {
		rnd := rand.New(rand.NewSource(seed))
		root := t.TempDir()
		dirs := []string{filepath.Join(root, "etc"), filepath.Join(root, "run"), filepath.Join(root, "lib")}
		link(t, "lib", filepath.Join(root, "lib64"))
		pick := func(s []string) string { return s[rnd.Intn(len(s))] }
		for _, dir := range append(slices.Clone(dirs), filepath.Join(root, "opt")) {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				path := filepath.Join(dir, n)
				// Mostly a link to a name of its own kind: others are none.
				to := pick(names)
				for rnd.Intn(8) > 0 && (filepath.Ext(to) != filepath.Ext(n) || strings.Contains(to, "@") != strings.Contains(n, "@")) {
					to = pick(names)
				}
				switch k := rnd.Intn(16); {
				case k < 5:
				case k < 9:
					writeTree(t, path, "[Service]\n")
				case k == 9:
					link(t, "/dev/null", path)
				case k == 10:
					link(t, filepath.Join(root, "opt", to), path)
				case k == 11:
					link(t, "../lib64/"+to, path)
				case k == 12:
					link(t, filepath.Join(pick(dirs), to), path)
				default:
					link(t, to, path)
				}
			}
		}
		search := []string{dirs[0], dirs[1], dirs[2], dirs[0], filepath.Join(root, "missing")}
		for _, unit := range asked {
			id, others, err := systemdUnitNames(search, unit)
			wantID, want, wantErr := plainUnitNames(search, unit)
			if id != wantID || !slices.Equal(others, want) || err != nil || wantErr != nil {
				t.Fatalf("seed %d, %s: %s %q %v, want %s %q %v", seed, unit, id, others, err, wantID, want, wantErr)
			}
			if id != unit {
				renamed++
			}
			if len(others) > 0 {
				withOthers++
			}
		}
	}
	if renamed < 100 || withOthers < 100 {
		t.Errorf("the trees had %d units under another name and %d with other names: too few to tell", renamed, withOthers)
	}
}

// More links to one unit than maxAliasNames, and a chain of them: all that
// lead to it in one step count.
func TestSystemdUnitNamesMany(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, filepath.Join(dir, "a.service"), "[Service]\n")
	for i := range maxAliasNames + 10 {
		link(t, "a.service", filepath.Join(dir, fmt.Sprintf("b%d.service", i)))
	}
	if _, others, err := systemdUnitNames([]string{dir}, "a.service"); err != nil || len(others) != maxAliasNames+10 {
		t.Errorf("%d other names, %v", len(others), err)
	}
}
