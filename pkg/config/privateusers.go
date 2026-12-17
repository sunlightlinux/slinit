package config

import (
	"fmt"
	"os"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// parsePrivateUsers reads a private-users value: a boolean, yes being
// self as in systemd, self or identity. systemd's other modes are
// refused: full differs from identity only in IDs past 65535, and
// managed needs systemd-nsresourced.
func parsePrivateUsers(value string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(value)); v {
	case process.PrivateUsersSelf, process.PrivateUsersIdentity:
		return v, nil
	case "full", "managed":
		return "", fmt.Errorf("%s is not supported: use self or identity", v)
	}
	on, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf("expected yes|no|self|identity, got %q", value)
	}
	if on {
		return process.PrivateUsersSelf, nil
	}
	return "", nil
}

// privateUsersConflict names the setting of desc that private-users
// cannot be combined with and why, or returns "". The user namespace is
// made with the process and owns its other namespaces
// (process.setPrivateUsers), so what slinit-runner sets up in it has no
// privilege over the host: each of these fails the start there, and is
// refused at load, where the reason can be given.
func privateUsersConflict(desc *ServiceDescription) string {
	if desc.PrivateUsers == "" {
		return ""
	}
	const noProc = ": the kernel refuses a new /proc in a user namespace without a PID namespace of its own, " +
		"which the control commands do not have"
	switch {
	case desc.NamespaceUser:
		return "namespace-user: both make the service's user namespace, each with its own ID maps; keep one"
	case len(desc.NamespaceUidMap) > 0 || len(desc.NamespaceGidMap) > 0:
		return "namespace-uid-map or namespace-gid-map: it has its own ID maps; use namespace-user for yours"
	case desc.ProtectProc != "":
		return "protect-proc" + noProc
	case desc.ProcSubset != "":
		return "proc-subset" + noProc
	case desc.MountAPIVFS && desc.Chroot != "":
		return "mount-api-vfs" + noProc
	case desc.NetworkNamespacePath != "":
		return "network-namespace-path: joining a namespace of the host's needs privilege over it"
	case desc.IPCNamespacePath != "":
		return "ipc-namespace-path: joining a namespace of the host's needs privilege over it"
	case desc.MlockallFlags != 0:
		return "mlockall: locking memory past the limit needs CAP_IPC_LOCK on the host"
	case desc.SMACKProcessLabel != "":
		return "smack-process-label: setting it needs CAP_MAC_ADMIN on the host"
	}
	return ""
}

// privateUsersTmpfs names the temporary-filesystem entry of desc whose
// uid= or gid= private-users does not map, or returns "": the kernel
// mounts no tmpfs for an owner it cannot name there. It says nothing
// where the IDs are known only at the start (dynamic-user, a user or
// group that does not exist yet); the start fails then.
func privateUsersTmpfs(desc *ServiceDescription, userInstance bool) string {
	if desc.PrivateUsers == "" {
		return ""
	}
	for _, entry := range desc.TemporaryFileSystem {
		_, opts, _ := strings.Cut(entry, ":")
		for _, o := range strings.Split(opts, ",") {
			kind, val, _ := strings.Cut(o, "=")
			if kind != "uid" && kind != "gid" {
				continue
			}
			// Base 0, as the kernel reads it: 010 is 8. It refuses the
			// mount for any one that is not mapped, one a later uid=
			// overrides included.
			id, err := strconv.ParseUint(strings.TrimPrefix(val, "+"), 0, 32)
			if err != nil {
				continue // refused by the kernel, with or without the namespace
			}
			if mapped, known := privateUsersMaps(desc, userInstance, kind == "gid", uint32(id)); known && !mapped {
				return fmt.Sprintf("temporary-filesystem %s: %s %d is not one that private-users = %s maps",
					entry, kind, id, desc.PrivateUsers)
			}
		}
	}
	return ""
}

// privateUsersMaps reports whether the namespace of desc maps id, a
// group if group is set, as process.setPrivateUsers will make it, and
// whether that can be told now.
func privateUsersMaps(desc *ServiceDescription, userInstance, group bool, id uint32) (mapped, known bool) {
	if desc.PrivateUsers == process.PrivateUsersIdentity {
		return id < 65536, true
	}
	if userInstance {
		if group {
			return int(id) == os.Getgid(), true
		}
		return int(id) == os.Getuid(), true
	}
	if id == 0 {
		return true, true
	}
	if desc.DynamicUser {
		return false, false
	}
	ids := []uint32{}
	if desc.RunAs != "" {
		uid, gid, err := process.ResolveRunAs(desc.RunAs)
		if err != nil {
			return false, false
		}
		if ids = append(ids, uid); group {
			ids[0] = gid
		}
	}
	if group {
		for _, spec := range desc.SupplementaryGroups {
			g, err := user.LookupGroup(strings.TrimSpace(spec))
			if err != nil {
				n, err := strconv.ParseUint(strings.TrimSpace(spec), 10, 32)
				if err != nil {
					return false, false
				}
				ids = append(ids, uint32(n))
				continue
			}
			n, err := strconv.ParseUint(g.Gid, 10, 32)
			if err != nil {
				return false, false
			}
			ids = append(ids, uint32(n))
		}
	}
	return slices.Contains(ids, id), true
}

// tmpfsOwner finds an owner other than root in temporary-filesystem
// entries. Whether private-users maps it depends on the User=, which
// need not exist where the unit is converted.
var tmpfsOwner = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[:,][ug]id=0*[1-9]`) })

// finishPrivateUsers leaves PrivateUsers= out of a unit that also asks
// for what slinit cannot do inside the user namespace, as it was before
// private-users: the loader refuses the pair, and a unit that has always
// loaded would no longer start. Of the two, PrivateUsers= goes, with a
// warning: the others were there first. The settings are those of
// privateUsersConflict that a unit can ask for.
func finishPrivateUsers(cfg *SystemdConfig) []SystemdWarning {
	if _, ok := cfg.hasMapped("private-users"); !ok {
		return nil
	}
	why := ""
	for _, c := range [][2]string{
		{"protect-proc", "ProtectProc"}, {"proc-subset", "ProcSubset"},
		{"network-namespace-path", "NetworkNamespacePath"}, {"ipc-namespace-path", "IPCNamespacePath"},
		{"smack-process-label", "SmackProcessLabel"},
	} {
		if v, _ := secMappedValue(cfg, c[0]); v != "" && v != "default" && v != "all" {
			why = c[1] + "=" + v
			break
		}
	}
	if v, ok := cfg.hasMapped("mount-api-vfs"); ok && v == "yes" && cfg.chroot != "" {
		why = "RootDirectory= and the API file systems slinit mounts in it (MountAPIVFS=)"
	}
	for _, kv := range cfg.mapped {
		if kv.key == "temporary-filesystem" && tmpfsOwner().MatchString(kv.value) {
			why = "TemporaryFileSystem= with a uid= or gid= option"
		}
	}
	if why == "" {
		return nil
	}
	cfg.dropMapped("private-users")
	return []SystemdWarning{{"WARN", fmt.Sprintf("PrivateUsers= is not carried beside %s, the service runs in the "+
		"host's user namespace: slinit cannot set that up inside a private one, where systemd sets it up first", why)}}
}
