package safepath

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The component walk (the fallback for a kernel without openat2 or one
// that keeps answering EAGAIN) must answer as openat2 does on a tree of
// directories, files and symlinks, whatever path it is given: same file,
// or the same failure.
func TestWalkInRootMatchesOpenat2(t *testing.T) {
	root := t.TempDir()
	rfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(rfd)
	rng := rand.New(rand.NewSource(7))
	names := []string{"a", "b", "c"}
	var mk func(dir string, depth int)
	mk = func(dir string, depth int) {
		for _, n := range names {
			p := filepath.Join(dir, n)
			switch rng.Intn(5) {
			case 0, 1:
				if depth < 3 {
					os.Mkdir(p, 0o755)
					mk(p, depth+1)
				}
			case 2:
				os.WriteFile(p, nil, 0o644)
			case 3: // relative link, maybe dangling or with ..
				parts := []string{"..", "a", "b", "c", "."}
				var tg []string
				for i := 0; i < 1+rng.Intn(3); i++ {
					tg = append(tg, parts[rng.Intn(len(parts))])
				}
				os.Symlink(strings.Join(tg, "/")+[]string{"", "/"}[rng.Intn(2)], p)
			case 4: // absolute link: inside the root it is the root
				os.Symlink("/"+names[rng.Intn(3)], p)
			}
		}
	}
	mk(root, 0)
	id := func(fd int) [2]uint64 {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			t.Fatal(err)
		}
		return [2]uint64{uint64(st.Dev), st.Ino}
	}
	pieces := []string{"a", "b", "c", "..", ".", ""}
	bad := 0
	for i := 0; i < 4000 && bad < 8; i++ {
		var ps []string
		for j := 0; j < 1+rng.Intn(5); j++ {
			ps = append(ps, pieces[rng.Intn(len(pieces))])
		}
		path := strings.Join(ps, "/")
		for _, flags := range []int{unix.O_PATH, unix.O_PATH | unix.O_DIRECTORY} {
			how := &unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC), Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS}
			k, kerr := unix.Openat2(rfd, path, how)
			// A rename or mount anywhere on the system, such as another
			// package's test, races "..": ask again, as OpenInRoot does.
			for n := 0; kerr == unix.EAGAIN && n < 1000; n++ {
				k, kerr = unix.Openat2(rfd, path, how)
			}
			w, werr := walkInRoot(rfd, path, flags)
			switch {
			case kerr != nil && werr != nil:
			case kerr == nil && werr == nil:
				if id(k) != id(w) {
					bad++
					t.Errorf("%q flags %#x: openat2 and walk reach different files", path, flags)
				}
			default:
				bad++
				t.Errorf("%q flags %#x: openat2 err=%v, walk err=%v", path, flags, kerr, werr)
			}
			if k >= 0 {
				unix.Close(k)
			}
			if w >= 0 {
				unix.Close(w)
			}
		}
	}
}
