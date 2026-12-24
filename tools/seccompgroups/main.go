// tools/seccompgroups — regenerates slinit's seccomp syscall tables and
// groups from their upstream sources, so neither is hand-kept.
//
//	go run ./tools/seccompgroups -systemd ../systemd
//
// It writes two files in pkg/seccomp:
//
//   - zsyscalls.go: for x86-64, arm64 and riscv64, every syscall as name
//     and number, and the names one of the others has and it has not. The
//     numbers come from two sources, which must agree on every name both
//     have: golang.org/x/sys/unix (zsysnum_linux_*.go, made from the
//     kernel's headers) and systemd's src/include/override/sys/
//     syscalls-*.txt (the syscalls-table project's, made from the kernel's
//     tables). Either may name a call before the other does.
//   - zgroups.go: systemd's SystemCallFilter= groups, read from
//     src/shared/seccomp-util.c, with nested @groups expanded and each
//     list cut to the syscalls one of the three architectures has. @known
//     is every syscall in the tables, which is what systemd builds it from.
//
// Both used to be hand-written. The table lacked 93 syscalls (flock,
// the xattr family, io_uring_*), so a filter naming one was refused, and
// the groups had drifted from systemd's — @system-service allowed 207
// syscalls where systemd allows 313 — so a unit ported from systemd
// could be killed by a call systemd lets through.
//
// Where the kernel's headers are installed, the tables are checked
// against them too, and a group member they list and the table lacks fails
// the run: cut from the groups, it would pass every deny-list that names
// its group.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

var (
	setRe   = regexp.MustCompile(`(?s)\[SYSCALL_FILTER_SET_[A-Z_]+\] = \{\s*(?:/\*.*?\*/\s*)?\.name = "(@[a-z-]+)",\s*\.help = "([^"]*)",\s*\.value =(.*?)\n        \},`)
	entryRe = regexp.MustCompile(`"([^"]+)\\0"`)
	sysRe   = regexp.MustCompile(`(?m)^\s*SYS_([A-Z0-9_]+)\s*=\s*(\d+)$`)
	tblRe   = regexp.MustCompile(`(?m)^([a-z0-9_]+)\t(\d+)$`)
	nrRe    = regexp.MustCompile(`(?m)^#define __NR(3264)?_([a-z0-9_]+) (\d+)$`)
	aliasRe = regexp.MustCompile(`(?m)^#define __NR_([a-z0-9_]+) __NR3264_([a-z0-9_]+)$`)
)

// arch is one architecture to make a table for.
type arch struct {
	ident  string // suffix of the Go identifiers
	title  string // name in comments
	goarch string // x/sys's zsysnum_linux_<goarch>.go
	table  string // systemd's syscalls-<table>.txt
	header string // the kernel's list of its syscalls, where installed
}

var arches = []arch{
	{"X86_64", "x86-64", "amd64", "x86_64", "/usr/include/asm/unistd_64.h"},
	{"ARM64", "arm64", "arm64", "arm64", "/usr/include/asm-generic/unistd.h"},
	{"RISCV64", "riscv64", "riscv64", "riscv64", "/usr/include/asm-generic/unistd.h"},
}

// notSyscalls are SYS_ constants of x/sys that number no system call:
// arch_specific_syscall is where an architecture's own calls start
// (riscv_hwprobe is 244+14).
var notSyscalls = map[string]bool{"arch_specific_syscall": true}

// headerNumbers returns the syscalls a kernel header numbers. In
// asm-generic/unistd.h a call that differs by word size is numbered as
// __NR3264_x and named after, the 64-bit names first.
func headerNumbers(hdr []byte) map[string]int {
	nrs, wide := map[string]int{}, map[string]int{}
	for _, m := range nrRe.FindAllSubmatch(hdr, -1) {
		n, _ := strconv.Atoi(string(m[3]))
		if len(m[1]) > 0 {
			wide[string(m[2])] = n
		} else {
			nrs[string(m[2])] = n
		}
	}
	for _, m := range aliasRe.FindAllSubmatch(hdr, -1) {
		if n, ok := wide[string(m[2])]; ok {
			nrs[string(m[1])] = n
		}
	}
	return nrs
}

// readTable returns the syscalls of a, from both sources.
func readTable(a arch, xsysDir, sdDir string) (map[string]int, error) {
	calls := map[string]int{}
	add := func(file string, re *regexp.Regexp) error {
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		found := re.FindAllSubmatch(src, -1)
		if len(found) < 300 {
			return fmt.Errorf("%s: read %d syscalls; has its layout changed?", file, len(found))
		}
		for _, m := range found {
			name := strings.ToLower(string(m[1]))
			if notSyscalls[name] {
				continue
			}
			nr, err := strconv.Atoi(string(m[2]))
			if err != nil {
				return fmt.Errorf("%s: %s: %w", file, name, err)
			}
			if have, ok := calls[name]; ok && have != nr {
				return fmt.Errorf("%s: %s is %d on %s, %d in the other source", file, name, nr, a.title, have)
			}
			calls[name] = nr
		}
		return nil
	}
	if err := add(filepath.Join(xsysDir, "unix", "zsysnum_linux_"+a.goarch+".go"), sysRe); err != nil {
		return nil, err
	}
	if err := add(filepath.Join(sdDir, "src", "include", "override", "sys", "syscalls-"+a.table+".txt"), tblRe); err != nil {
		return nil, err
	}
	byNr := map[int]string{}
	for name, nr := range calls {
		if other, ok := byNr[nr]; ok {
			return nil, fmt.Errorf("%s: %s and %s are both %d", a.title, name, other, nr)
		}
		byNr[nr] = name
	}
	return calls, nil
}

func main() {
	sdDir := flag.String("systemd", "../systemd", "systemd source tree")
	out := flag.String("out", "pkg/seccomp", "output directory")
	flag.Parse()
	if err := run(*sdDir, *out); err != nil {
		fmt.Fprintln(os.Stderr, "seccompgroups:", err)
		os.Exit(1)
	}
}

func run(sdDir, out string) error {
	files, summary, err := generate(sdDir)
	if err != nil {
		return err
	}
	for file, src := range files {
		if err := os.WriteFile(filepath.Join(out, file), src, 0o644); err != nil {
			return err
		}
	}
	fmt.Println("seccompgroups:", summary)
	return nil
}

// generate returns the formatted contents of the generated files.
func generate(sdDir string) (map[string][]byte, string, error) {
	xsys, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "golang.org/x/sys").Output()
	if err != nil {
		return nil, "", fmt.Errorf("locate golang.org/x/sys: %w", err)
	}
	tables := make([]map[string]int, len(arches))
	known := map[string]bool{} // on any of the architectures
	for i, a := range arches {
		if tables[i], err = readTable(a, strings.TrimSpace(string(xsys)), sdDir); err != nil {
			return nil, "", err
		}
		for n := range tables[i] {
			known[n] = true
		}
	}

	sdSrc, err := os.ReadFile(filepath.Join(sdDir, "src", "shared", "seccomp-util.c"))
	if err != nil {
		return nil, "", err
	}
	commit, _ := exec.Command("git", "-C", sdDir, "rev-parse", "--short=10", "HEAD").Output()

	type set struct {
		help    string
		entries []string
	}
	sets := map[string]set{}
	var order []string
	for _, m := range setRe.FindAllSubmatch(sdSrc, -1) {
		name := string(m[1])
		var entries []string
		for _, e := range entryRe.FindAllSubmatch(m[3], -1) {
			entries = append(entries, string(e[1]))
		}
		sets[name] = set{help: string(m[2]), entries: entries}
		order = append(order, name)
	}
	// Every group must be read: one the pattern skips would vanish from
	// slinit without a word, which is how @obsolete was first lost.
	if want := bytes.Count(sdSrc, []byte(`.name = "@`)); len(sets) != want {
		return nil, "", fmt.Errorf("read %d of the %d groups in seccomp-util.c; has its layout changed?", len(sets), want)
	}
	for i, a := range arches {
		if strings.HasPrefix(a.header, "/usr/include/asm/") && a.goarch != runtime.GOARCH {
			continue // the header is this machine's own
		}
		hdr, err := os.ReadFile(a.header)
		if err != nil {
			continue
		}
		nrs := headerNumbers(hdr)
		taken := map[int]bool{}
		for name, nr := range tables[i] {
			if want, ok := nrs[name]; ok && want != nr {
				return nil, "", fmt.Errorf("%s is %d on %s, but %d in %s", name, nr, a.title, want, a.header)
			}
			taken[nr] = true
		}
		var missing []string
		for _, name := range order {
			for _, e := range sets[name].entries {
				// asm-generic also names the calls of 32-bit
				// architectures: at the number of the 64-bit
				// call, or in 403-423 (the _time64 calls).
				nr, listed := nrs[e]
				// A call this table lacks would be taken for one the
				// architecture does not have, also when another one
				// has it. riscv64 left renameat out.
				if e == "renameat" && a.goarch == "riscv64" {
					continue
				}
				_, has := tables[i][e]
				if listed && !has && !taken[nr] && (nr < 403 || nr > 423) {
					missing = append(missing, name+" "+e)
				}
			}
		}
		if len(missing) > 0 {
			return nil, "", fmt.Errorf("syscalls of %s in systemd's groups but not in its table: %s", a.title, strings.Join(missing, ", "))
		}
	}

	var expand func(name string, seen map[string]bool) (map[string]bool, error)
	expand = func(name string, seen map[string]bool) (map[string]bool, error) {
		s, ok := sets[name]
		if !ok {
			return nil, fmt.Errorf("group %s refers to unknown %s", name, name)
		}
		got := map[string]bool{}
		if name == "@known" {
			for n := range known {
				got[n] = true
			}
		}
		for _, e := range s.entries {
			if strings.HasPrefix(e, "@") {
				if seen[e] {
					continue
				}
				seen[e] = true
				sub, err := expand(e, seen)
				if err != nil {
					return nil, err
				}
				for n := range sub {
					got[n] = true
				}
			} else if known[e] {
				got[e] = true
			}
		}
		return got, nil
	}

	var g bytes.Buffer
	fmt.Fprintf(&g, "// Code generated by tools/seccompgroups from systemd %s; DO NOT EDIT.\n\n", strings.TrimSpace(string(commit)))
	g.WriteString("package seccomp\n\n")
	g.WriteString("// syscallGroups is systemd's SystemCallFilter= groups (seccomp-util.c),\n")
	g.WriteString("// nested groups expanded, cut to the syscalls that x86-64, arm64 or\n// riscv64 has.\n")
	g.WriteString("var syscallGroups = map[string][]string{\n")
	for _, name := range order {
		members, err := expand(name, map[string]bool{name: true})
		if err != nil {
			return nil, "", err
		}
		list := make([]string, 0, len(members))
		for n := range members {
			list = append(list, n)
		}
		sort.Strings(list)
		fmt.Fprintf(&g, "\t// %s\n\t%q: {", sets[name].help, name)
		for i, n := range list {
			if i%6 == 0 {
				g.WriteString("\n\t\t")
			} else {
				g.WriteString(" ")
			}
			fmt.Fprintf(&g, "%q,", n)
		}
		g.WriteString("\n\t},\n")
	}
	g.WriteString("}\n")

	var tb bytes.Buffer
	fmt.Fprintf(&tb, "// Code generated by tools/seccompgroups from systemd %s and golang.org/x/sys/unix; DO NOT EDIT.\n\n", strings.TrimSpace(string(commit)))
	tb.WriteString("package seccomp\n")
	var counts []string
	for i, a := range arches {
		names := make([]string, 0, len(tables[i]))
		var absent []string
		for n := range known {
			if _, ok := tables[i][n]; ok {
				names = append(names, n)
			} else {
				absent = append(absent, n)
			}
		}
		sort.Strings(names)
		sort.Strings(absent)
		fmt.Fprintf(&tb, "\n// syscalls%s is every %s syscall, sorted by name.\n", a.ident, a.title)
		fmt.Fprintf(&tb, "var syscalls%s = [...]sysent{\n", a.ident)
		for _, n := range names {
			fmt.Fprintf(&tb, "\t{%q, %d},\n", n, tables[i][n])
		}
		fmt.Fprintf(&tb, "}\n\n// absent%s is the syscalls above and below that %s has not.\n", a.ident, a.title)
		fmt.Fprintf(&tb, "var absent%s = [...]string{\n", a.ident)
		for _, n := range absent {
			fmt.Fprintf(&tb, "\t%q,\n", n)
		}
		tb.WriteString("}\n")
		counts = append(counts, fmt.Sprintf("%d %s", len(names), a.title))
	}

	files := map[string][]byte{}
	for file, buf := range map[string][]byte{"zgroups.go": g.Bytes(), "zsyscalls.go": tb.Bytes()} {
		src, err := format.Source(buf)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", file, err)
		}
		files[file] = src
	}
	return files, fmt.Sprintf("%d groups; syscalls: %s", len(order), strings.Join(counts, ", ")), nil
}
