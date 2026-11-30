package main

import (
	"bufio"
	"debug/elf"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// checkNoExec warns when no-exec-paths would stop the service's own
// command: the binary, the file its symlink names, or its interpreter —
// the ELF loader (PT_INTERP) or a script's #! program, which the kernel
// refuses on a noexec mount as well — under a no-exec path with no
// deeper exec-paths entry. `no-exec-paths = /` with `exec-paths =
// /usr/bin` alone stops every dynamically linked program at its loader in
// /usr/lib; the start then fails with a bare "permission denied".
func checkNoExec(desc *config.ServiceDescription, name string) int {
	if len(desc.NoExecPaths) == 0 || len(desc.Command) == 0 || !filepath.IsAbs(desc.Command[0]) {
		return 0
	}
	// The kernel judges the mount the file resolves to, and the runner
	// resolves the listed paths, so both sides compare resolved.
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	var noexec, exec []string
	for _, p := range desc.NoExecPaths {
		noexec = append(noexec, resolve(p))
	}
	for _, p := range desc.ExecPaths {
		exec = append(exec, resolve(p))
	}
	warnings := 0
	seen := map[string]bool{}
	var check func(path, what string, depth int)
	check = func(path, what string, depth int) {
		if depth > 4 || seen[path] {
			return
		}
		seen[path] = true
		if blockedByNoExec(resolve(path), noexec, exec) {
			fmt.Fprintf(os.Stderr, "  WARNING [%s]: %s %s is under no-exec-paths with no exec-paths entry "+
				"for it: the service cannot start (add its directory to exec-paths)\n", name, what, path)
			warnings++
			return
		}
		if interp := interpreterOf(path); interp != "" {
			check(interp, "the interpreter of "+path+",", depth+1)
		}
	}
	check(desc.Command[0], "the command", 0)
	return warnings
}

// checkNetnsSockets warns that socket-listen sockets stay in the host's
// network namespace when network-namespace-path moves the service out of
// it (systemd binds a socket unit's sockets in the namespace only when
// the socket unit names it too).
func checkNetnsSockets(desc *config.ServiceDescription, name string) int {
	if desc.NetworkNamespacePath == "" || len(desc.SocketPaths) == 0 {
		return 0
	}
	fmt.Fprintf(os.Stderr, "  WARNING [%s]: socket-listen sockets are opened in the host's network "+
		"namespace, not the one network-namespace-path joins\n", name)
	return 1
}

// blockedByNoExec applies the deeper-path-wins rule the runner applies:
// the longest listed path above p decides, a no-exec one blocking.
func blockedByNoExec(p string, noexec, exec []string) bool {
	best, blocked := -1, false
	for _, list := range []struct {
		paths  []string
		blocks bool
	}{{noexec, true}, {exec, false}} {
		for _, d := range list.paths {
			d = filepath.Clean(d)
			if d == "/" || p == d || strings.HasPrefix(p, d+"/") {
				// Of two entries on one path no-exec wins, as in systemd
				// (and the runner).
				if len(d) > best || (len(d) == best && list.blocks) {
					best, blocked = len(d), list.blocks
				}
			}
		}
	}
	return blocked
}

// interpreterOf is an ELF file's PT_INTERP, or a script's #! program.
func interpreterOf(path string) string {
	if f, err := elf.Open(path); err == nil {
		defer f.Close()
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				b := make([]byte, p.Filesz)
				if _, err := p.ReadAt(b, 0); err == nil {
					return strings.TrimRight(string(b), "\x00")
				}
			}
		}
		return ""
	}
	fh, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer fh.Close()
	line, _ := bufio.NewReader(fh).ReadString('\n')
	if !strings.HasPrefix(line, "#!") {
		return ""
	}
	if f := strings.Fields(line[2:]); len(f) > 0 && filepath.IsAbs(f[0]) {
		return f[0]
	}
	return ""
}
