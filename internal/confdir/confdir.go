// Package confdir holds what the tools that read a NAME.d directory set
// (slinit-tmpfiles, slinit-sysusers) share: standing one file in for
// another (--replace) and printing the configuration in effect
// (--cat-config, --tldr).
package confdir

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Replace is --replace=PATH: all, the configuration files by basename,
// with the one named PATH replaced by what was given, so a package's
// snippet counts at the place of the file it will be installed as. A
// file of that name in a directory of higher precedence (dirs is in
// ascending order), an administrator's in /etc, overrides PATH anyway:
// then the replacement is ignored, as systemd's insert_replacement
// ignores it. The given inputs keep the order of their keys. all is
// changed and returned.
func Replace(all map[string]string, dirs []string, replace string, given map[string]string) map[string]string {
	base := filepath.Base(replace)
	rank := func(dir string) int {
		for i, d := range dirs {
			if filepath.Clean(d) == filepath.Clean(dir) {
				return i
			}
		}
		return -1
	}
	// A PATH outside the directories counts as the lowest of them, where
	// a package's file would go.
	replaceRank := max(rank(filepath.Dir(replace)), 0)
	if cur, ok := all[base]; ok && cur != replace && rank(filepath.Dir(cur)) > replaceRank {
		return all // overridden: the package's snippet does not count
	}
	delete(all, base)
	keys := make([]string, 0, len(given))
	for k := range given {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s~%03d", base, i) // sorts after base, in order
		}
		all[name] = given[k]
	}
	return all
}

// Cat prints files in order as systemd's --cat-config does: each under a
// "# PATH" line, "# LINK -> TARGET" for a symlink, with an empty line
// between two. An empty file or a link to /dev/null only hides a file of
// its name in a lower directory, and is reported as a mask. With tldr,
// comments and empty lines are left out. Every file is tried; the error
// is the first one met.
func Cat(w io.Writer, files []string, tldr bool) error {
	out := bufio.NewWriter(w)
	var first error
	for i, f := range files {
		if i > 0 {
			fmt.Fprintln(out)
		}
		if err := cat(out, f, tldr); err != nil && first == nil {
			first = err
		}
	}
	if err := out.Flush(); err != nil {
		return err
	}
	return first
}

func cat(out *bufio.Writer, path string, tldr bool) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if st, err := os.Stat(target); err != nil {
		return err
	} else if target == os.DevNull || st.Mode().IsRegular() && st.Size() == 0 {
		fmt.Fprintf(out, "# %s is a mask.\n", path)
		return nil
	}
	f, err := os.Open(target)
	if err != nil {
		return err
	}
	defer f.Close()
	if target != filepath.Clean(path) {
		fmt.Fprintf(out, "# %s -> %s\n", path, target)
	} else {
		fmt.Fprintf(out, "# %s\n", path)
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("%s: %w", path, err)
		}
		if s := strings.TrimSpace(line); line != "" && (!tldr || s != "" && s[0] != '#') {
			fmt.Fprintln(out, strings.TrimSuffix(line, "\n"))
		}
		if err == io.EOF {
			return nil
		}
	}
}
