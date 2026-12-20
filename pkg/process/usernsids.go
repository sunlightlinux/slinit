package process

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

// userNSIDs are the IDs of a process slinit starts in a namespace-user.
type userNSIDs struct {
	// uid and gid are its IDs on the host, for what slinit makes for it
	// there. 0, as in RunAsUID, is slinit's own.
	uid, gid uint32
	// become: the map leaves slinit's own user or group out, so the
	// process has to become insideUID:insideGID, its IDs in the
	// namespace. Left alone it would keep slinit's on the host, which the
	// namespace does nothing about: root's files stay open to it.
	become               bool
	insideUID, insideGID uint32
}

// userNSIDs finds them. A process with no credential of its own
// (setsCredential) is slinit's user where the map has it, as without a
// namespace, and the namespace's root where it does not. An ID the map
// does not have fails the start. Without CLONE_NEWUSER the IDs are those
// of run-as; private-users maps every ID to itself.
func (p *ExecParams) userNSIDs() (userNSIDs, error) {
	if p.Cloneflags&syscall.CLONE_NEWUSER == 0 {
		return userNSIDs{uid: p.RunAsUID, gid: p.RunAsGID}, nil
	}
	own := !p.setsCredential()
	uidIn, uid, uidNew, err := hostID("uid", p.UidMappings, os.Geteuid(), p.RunAsUID, own)
	if err != nil {
		return userNSIDs{}, err
	}
	gidIn, gid, gidNew, err := hostID("gid", p.GidMappings, os.Getegid(), p.RunAsGID, own)
	if err != nil {
		return userNSIDs{}, err
	}
	return userNSIDs{uid: uid, gid: gid, become: uidNew || gidNew, insideUID: uidIn, insideGID: gidIn}, nil
}

// hostID looks id up in maps: what it is inside and on the host (0 for
// self, slinit's own), and whether a process that is self has to change to
// it. own: id is not set, and self is kept where the map has it.
func hostID(kind string, maps []syscall.SysProcIDMap, self int, id uint32, own bool) (inside, host uint32, change bool, err error) {
	if len(maps) == 0 { // StartProcess's default map
		maps = []syscall.SysProcIDMap{{ContainerID: 0, HostID: self, Size: 1}}
	}
	if own {
		for _, m := range maps {
			if self >= m.HostID && self-m.HostID < m.Size {
				return uint32(self - m.HostID + m.ContainerID), 0, false, nil
			}
		}
	}
	for _, m := range maps {
		if int(id) >= m.ContainerID && int(id)-m.ContainerID < m.Size {
			h := int(id) - m.ContainerID + m.HostID
			if h == self {
				return id, 0, own, nil
			}
			return id, uint32(h), own, nil
		}
	}
	if own {
		return 0, 0, false, fmt.Errorf("namespace-%s-map maps neither slinit's own %s %d nor %s 0 of the namespace: "+
			"map 0, or set run-as to an ID the map has", kind, kind, self, kind)
	}
	return 0, 0, false, fmt.Errorf("namespace-%s-map does not map %s %d, which the service runs as", kind, kind, id)
}

// HostUID is the UID on the host of a service that runs as uid (not 0) in
// a namespace with these flags and maps; false when it has none.
func HostUID(cloneflags uintptr, maps []syscall.SysProcIDMap, uid uint32) (uint32, bool) {
	if cloneflags&syscall.CLONE_NEWUSER == 0 {
		return uid, true
	}
	_, host, _, err := hostID("uid", maps, os.Geteuid(), uid, false)
	return host, err == nil
}

// setgroupsAllowed reports whether a user namespace made by slinit may
// allow setgroups(2): not below one that denies it.
func setgroupsAllowed() bool {
	if os.Geteuid() != 0 {
		return false
	}
	b, err := os.ReadFile("/proc/self/setgroups")
	return err != nil || strings.TrimSpace(string(b)) != "deny"
}
