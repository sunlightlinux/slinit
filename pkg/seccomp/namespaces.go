package seccomp

import (
	"fmt"
	"strings"
)

// namespaceTypes are the names systemd's RestrictNamespaces= takes, with
// their CLONE_NEW* flags, in systemd's order (namespace_info[] in
// src/basic/namespace-util.c).
var namespaceTypes = []struct {
	name string
	flag uint32
}{
	{"cgroup", 0x02000000}, // CLONE_NEWCGROUP
	{"ipc", 0x08000000},    // CLONE_NEWIPC
	{"net", 0x40000000},    // CLONE_NEWNET
	{"mnt", 0x00020000},    // CLONE_NEWNS
	{"pid", 0x20000000},    // CLONE_NEWPID
	{"user", 0x10000000},   // CLONE_NEWUSER
	{"uts", 0x04000000},    // CLONE_NEWUTS
	{"time", 0x00000080},   // CLONE_NEWTIME
}

// NamespaceFlagsAll is every namespace type's flag (systemd's
// NAMESPACE_FLAGS_ALL).
const NamespaceFlagsAll = uint32(0x02000000 | 0x08000000 | 0x40000000 | 0x00020000 |
	0x20000000 | 0x10000000 | 0x04000000 | 0x00000080)

// ParseNamespaceTypes reads a space-separated list of namespace type
// names into their CLONE_NEW* flags. An empty list and an unknown name
// are errors.
func ParseNamespaceTypes(s string) (uint32, error) {
	words := strings.Fields(s)
	if len(words) == 0 {
		return 0, fmt.Errorf("no namespace type")
	}
	var flags uint32
	for _, w := range words {
		f := uint32(0)
		for _, t := range namespaceTypes {
			if w == t.name {
				f = t.flag
				break
			}
		}
		if f == 0 {
			return 0, fmt.Errorf("unknown namespace type %q (cgroup, ipc, net, mnt, pid, user, uts or time)", w)
		}
		flags |= f
	}
	return flags, nil
}

// NamespaceTypeNames is the space-separated names of the types in flags,
// in systemd's order.
func NamespaceTypeNames(flags uint32) string {
	var names []string
	for _, t := range namespaceTypes {
		if flags&t.flag != 0 {
			names = append(names, t.name)
		}
	}
	return strings.Join(names, " ")
}

// cloneFlagsArg is the argument clone(2) takes its flags in: the second
// on s390 and s390x, whose first two arguments are swapped, the first
// everywhere else (systemd's seccomp_restrict_namespaces).
func cloneFlagsArg(arch string) int {
	if arch == "s390" || arch == "s390x" {
		return 1
	}
	return 0
}
