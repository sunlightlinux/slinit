package process

import (
	"os"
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
