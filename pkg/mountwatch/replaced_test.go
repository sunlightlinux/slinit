package mountwatch

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// Between two looks at the table a file system can be unmounted and
// another mounted in its place: the path was a mount point at both, and
// the service waiting for the mount was not told. A mount made over
// another one changes no mount point, but is a mount for a service that
// waits for any.
func TestAReplacedMountIsANewOne(t *testing.T) {
	table := filepath.Join(t.TempDir(), "mountinfo")
	old := mountInfoPath
	mountInfoPath = table
	defer func() { mountInfoPath = old }()
	const root = "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n"
	const data = "36 25 8:17 / /data rw - ext4 /dev/sdb1 rw\n"
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(table, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var fired map[string]int
	count := func(id string) func() { return func() { fired[id]++ } }
	w := &Watcher{
		logger: testLogger{}, unchecked: map[string]map[string]bool{},
		regs: map[string]map[string]func(){
			"/data": {"path": count("path")}, AnyMount: {"any": count("any")},
		},
	}
	for _, c := range []struct {
		what, table string
		want        map[string]int
	}{
		{"nothing changed", root + data, map[string]int{}},
		{"remounted read-only", root + "36 25 8:17 / /data ro - ext4 /dev/sdb1 ro\n", map[string]int{}},
		{"another device, the old mount id", root + "36 25 8:33 / /data rw - ext4 /dev/sdc1 rw\n",
			map[string]int{"path": 1, "any": 1}},
		{"the same device, mounted again, another id", root + "41 25 8:17 / /data rw - ext4 /dev/sdb1 rw\n",
			map[string]int{"path": 1, "any": 1}},
		{"another directory of it", root + "36 25 8:17 /sub /data rw - ext4 /dev/sdb1 rw\n",
			map[string]int{"path": 1, "any": 1}},
		{"one more on top", root + data + "41 36 0:40 / /data rw - tmpfs tmpfs rw\n", map[string]int{"any": 1}},
		{"unmounted", root, map[string]int{}},
		{"beside it, a name with a no-break space", root + data + "41 25 0:40 / /data\u00a0x rw - tmpfs t rw\n",
			map[string]int{"any": 1}},
		{"in its place, a name with a no-break space", root + "36 25 0:40 / /data\u00a0x rw - tmpfs t rw\n",
			map[string]int{"any": 1}},
	} {
		write(root + data)
		known, err := w.readMountpoints()
		if err != nil {
			t.Fatal(err)
		}
		w.known = known
		fired = map[string]int{}
		write(c.table)
		w.dispatch()
		if !maps.Equal(fired, c.want) {
			t.Errorf("%s: fired %v, want %v", c.what, fired, c.want)
		}
		w.dispatch()
		if !maps.Equal(fired, c.want) {
			t.Errorf("%s: fired again with nothing new: %v", c.what, fired)
		}
	}
}
