package process

import (
	"os"
	"path/filepath"
)

// The cgroups below a delegated one are its owner's: he decides how many
// there are and how deep they lie, and PID 1 looks at them with every
// other service waiting. So they are read in pieces, up to a limit.

// cgroupPiece is how many entries of a cgroup's directory are read at
// once; a cgroup has some 60 files.
const cgroupPiece = 128

// readCgroupDir reads the next n entries of a cgroup's directory. A
// variable so that a test can count them.
var readCgroupDir = func(f *os.File, n int) ([]os.DirEntry, error) { return f.ReadDir(n) }

// childCgroups lists up to max cgroups directly below dir. more: there
// are, or may be, others.
func childCgroups(dir string, max int) (names []string, more bool, err error) {
	err = WithDescriptorReserve(func() error {
		names, more = nil, false
		f, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer f.Close()
		for {
			entries, err := readCgroupDir(f, cgroupPiece)
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				if len(names) == max {
					more = true
					return nil
				}
				names = append(names, e.Name())
			}
			if err != nil || len(entries) == 0 {
				return nil // io.EOF, or the cgroup was removed
			}
		}
	})
	return names, more, err
}

// cgroupsBelow lists top and the cgroups below it, each after the one it
// is in. all is false, and the list of no use, when there are more than
// max of them or they lie more than depth levels down.
func cgroupsBelow(top string, max, depth int) (dirs []string, all bool) {
	level := []string{top}
	for ; len(level) > 0; depth-- {
		if depth < 0 {
			return nil, false
		}
		dirs = append(dirs, level...)
		var next []string
		for _, d := range level {
			names, more, _ := childCgroups(d, max-len(dirs)-len(next))
			if more {
				return nil, false
			}
			for _, n := range names {
				next = append(next, filepath.Join(d, n))
			}
		}
		level = next
	}
	return dirs, true
}
