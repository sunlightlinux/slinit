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
// command: the binary, its interpreter — the ELF loader (PT_INTERP) or a
// script's #! program, and what env runs — or a library it needs (all
// of which the kernel refuses to map from a noexec mount) — under a no-exec path with no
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
		p = strings.TrimPrefix(p, "-")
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
	libDirs := libSearchDirs()
	var check func(path, what string, depth int)
	check = func(path, what string, depth int) {
		if depth > 6 || seen[path] || len(seen) > 400 {
			return
		}
		seen[path] = true
		if blockedByNoExec(resolve(path), noexec, exec) {
			fmt.Fprintf(stderr, "  WARNING [%s]: %s %s is under no-exec-paths with no exec-paths entry "+
				"for it: the service cannot start (add its directory to exec-paths)\n", name, what, path)
			warnings++
			return
		}
		interp, prog, libs, runpath := execDeps(path)
		if interp != "" {
			check(interp, "the interpreter of "+path+",", depth+1)
		}
		if prog != "" {
			// #!/usr/bin/env prog: env runs prog, found on PATH.
			if p := lookPathDefault(prog); p != "" {
				check(p, "the program "+path+" runs through env,", depth+1)
			}
		}
		for _, lib := range libs {
			// A library is mapped executable, which noexec refuses too.
			if p := findLib(lib, append(runpath, libDirs...)); p != "" {
				check(p, "the library "+lib+" (needed by "+path+"),", depth+1)
			}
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
	fmt.Fprintf(stderr, "  WARNING [%s]: socket-listen sockets are opened in the host's network "+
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

// execDeps is what executing path needs executable too: an ELF file's
// loader (PT_INTERP), its DT_NEEDED libraries and RUNPATH/RPATH; or a
// script's #! program, and the program it names when that is env.
func execDeps(path string) (interp, envProg string, libs, runpath []string) {
	if f, err := elf.Open(path); err == nil {
		defer f.Close()
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				b := make([]byte, p.Filesz)
				if _, err := p.ReadAt(b, 0); err == nil {
					interp = strings.TrimRight(string(b), "\x00")
				}
			}
		}
		libs, _ = f.ImportedLibraries()
		// ld.so expands $ORIGIN from the file's real location.
		origin := filepath.Dir(path)
		if real, err := filepath.EvalSymlinks(path); err == nil {
			origin = filepath.Dir(real)
		}
		for _, tag := range []elf.DynTag{elf.DT_RUNPATH, elf.DT_RPATH} {
			if vals, err := f.DynString(tag); err == nil {
				for _, v := range vals {
					for _, d := range strings.Split(v, ":") {
						d = strings.ReplaceAll(strings.ReplaceAll(d, "${ORIGIN}", origin), "$ORIGIN", origin)
						if filepath.IsAbs(d) {
							runpath = append(runpath, d)
						}
					}
				}
			}
		}
		return interp, "", libs, runpath
	}
	fh, err := os.Open(path)
	if err != nil {
		return "", "", nil, nil
	}
	defer fh.Close()
	line, _ := bufio.NewReader(fh).ReadString('\n')
	if !strings.HasPrefix(line, "#!") {
		return "", "", nil, nil
	}
	f := strings.Fields(line[2:])
	if len(f) == 0 || !filepath.IsAbs(f[0]) {
		return "", "", nil, nil
	}
	interp = f[0]
	if filepath.Base(interp) == "env" {
		for _, a := range f[1:] {
			if a == "-S" || strings.HasPrefix(a, "-") {
				continue
			}
			if !strings.Contains(a, "=") {
				envProg = a
				break
			}
		}
	}
	return interp, envProg, nil, nil
}

// interpreterOf is execDeps' loader or #! program alone.
func interpreterOf(path string) string {
	interp, _, _, _ := execDeps(path)
	return interp
}

// defaultPath is the PATH a service gets when its description sets none.
const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func lookPathDefault(prog string) string {
	if filepath.IsAbs(prog) {
		return prog
	}
	for _, d := range strings.Split(defaultPath, ":") {
		p := filepath.Join(d, prog)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// libSearchDirs is where the loader looks after RUNPATH: ld.so.conf's
// directories, then the standard ones.
func libSearchDirs() []string {
	var dirs []string
	var read func(path string, depth int)
	read = func(path string, depth int) {
		b, err := os.ReadFile(path)
		if err != nil || depth > 3 {
			return
		}
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(strings.SplitN(l, "#", 2)[0])
			switch {
			case strings.HasPrefix(l, "include "):
				pat := strings.TrimSpace(strings.TrimPrefix(l, "include "))
				if !filepath.IsAbs(pat) {
					pat = filepath.Join(filepath.Dir(path), pat)
				}
				matches, _ := filepath.Glob(pat)
				for _, m := range matches {
					read(m, depth+1)
				}
			case filepath.IsAbs(l):
				dirs = append(dirs, l)
			}
		}
	}
	read("/etc/ld.so.conf", 0)
	return append(dirs, "/lib64", "/usr/lib64", "/lib", "/usr/lib",
		"/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu", "/lib/aarch64-linux-gnu", "/usr/lib/aarch64-linux-gnu")
}

// findLib is the first dir holding the library.
func findLib(lib string, dirs []string) string {
	if strings.Contains(lib, "/") {
		return lib
	}
	for _, d := range dirs {
		p := filepath.Join(d, lib)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}
