// Device access for the user at the seat — the "uaccess" half of logind.
//
// udev tags the devices a person at the screen should be able to use
// (the GPU's card node, sound, cameras, game controllers) with "uaccess".
// systemd-logind and elogind then give the user of the seat's active
// session read/write on them with a POSIX ACL, and move it whenever the
// active session changes (seat_apply_acls). slinit-logind did neither,
// which X11 never shows — the X server runs as root — but a Wayland
// compositor does: KWin opens /dev/dri/card0 itself for its allocator,
// was refused, and Plasma's Wayland session fell back to the login
// screen unless the user was put in the video group, which gives the
// card to that user even when someone else is at the screen.
//
// A session can also ask for "extra device access" (ExtraDeviceAccess
// over Varlink, from XDG_SESSION_EXTRA_DEVICE_ACCESS): a list of IDs,
// each naming the devices an administrator's udev rules tag
// "xaccess-<ID>". Its user gets read/write on those for as long as the
// session lasts, active or not — a headless test session, say, given the
// render nodes. A node's named users are therefore a set, as systemd's
// uaccess builtin computes it (deviceUsers): the seat's active user when
// the node is tagged uaccess, and the user of every session whose
// ExtraDeviceAccess names one of the node's xaccess tags.
//
// The daemon writes the ACLs itself whenever that set can have changed:
// the seat's active user (a VT switch, a login, a logout) or the
// sessions' ExtraDeviceAccess (a session with some opening or closing).
// systemd triggers a udev "change" event for the xaccess devices and
// lets its builtin recompute; here the same computation runs in the
// daemon, before CreateSession answers, so the session's first process
// finds its devices, and no other rule is re-run for the device. A
// device that appears later is handled by udev, which runs
// `slinit-logind uaccess-device` for it (uaccessDevice, below; the rules
// are in data/udev/rules.d) and reads the seat's active user and the
// sessions' ExtraDeviceAccess from the /run/systemd records this daemon
// writes.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sunlightlinux/slinit/pkg/envfile"
	"golang.org/x/sys/unix"
)

var (
	// uaccessEnabled is set by main for the system instance only, so a
	// user instance and the tests never touch device nodes.
	uaccessEnabled bool
	// udevRunDir is udev's runtime database: tags/<tag> lists the
	// tagged devices and data/<id> their properties (ID_SEAT) and tags.
	udevRunDir = "/run/udev"

	// uaccessMu guards what the ACLs were last computed from. It is
	// taken under sessionMu (rewriteCompatAggregates), never the other
	// way round, and nothing under it waits on the bus.
	uaccessMu sync.Mutex
	// uaccessUser is each seat's active user as last applied, -1 for
	// none (root counts as none).
	uaccessUser = map[string]int64{}
	// uaccessGrants are the sessions' ExtraDeviceAccess as last applied;
	// uaccessGrantsSet is false until they first are.
	uaccessGrants    []xaccessGrant
	uaccessGrantsSet bool

	// Variables so the tests need neither sysfs nor real device nodes.
	devNodePathFunc    = devNodePath
	setDeviceUsersFunc = setDeviceUsers
)

// xaccessGrant is one session's claim: its user, and the xaccess IDs it
// asked for.
type xaccessGrant struct {
	uid uint32
	ids []string
}

// deviceInfo is what decides a device node's ACL.
type deviceInfo struct {
	path    string
	seat    string
	uaccess bool     // tagged "uaccess"
	xaccess []string // the IDs of its current "xaccess-<ID>" tags
}

// deviceUsers is the set of users a node gives read/write to, as
// systemd's uaccess builtin computes it: the seat's active user (active,
// -1 for none) when the node is tagged uaccess, and the user of every
// session in grants that asked for one of the node's xaccess IDs. Root
// needs no entry and gets none. Sorted, without repeats.
func deviceUsers(d deviceInfo, active int64, grants []xaccessGrant) []uint32 {
	set := map[uint32]bool{}
	if d.uaccess && active > 0 {
		set[uint32(active)] = true
	}
	for _, g := range grants {
		if g.uid == 0 || set[g.uid] {
			continue
		}
		for _, id := range g.ids {
			if slices.Contains(d.xaccess, id) {
				set[g.uid] = true
				break
			}
		}
	}
	out := make([]uint32, 0, len(set))
	for uid := range set {
		out = append(out, uid)
	}
	slices.Sort(out)
	return out
}

// sessionGrants are the xaccess claims of sessions: those with
// ExtraDeviceAccess and a user other than root.
func sessionGrants(recs []SessionRecord) []xaccessGrant {
	var out []xaccessGrant
	for _, r := range recs {
		if len(r.ExtraDeviceAccess) == 0 || r.UserID == 0 {
			continue
		}
		out = append(out, xaccessGrant{r.UserID, slices.Clone(r.ExtraDeviceAccess)})
	}
	return out
}

// applySeatAccess gives uid read/write on the seat's uaccess devices and
// takes it from whoever had it through the seat. has is false when the
// seat has no active session. Root needs no entry, so it counts as none.
// Nothing is done when the seat's user has not changed since the last
// call. Users with ExtraDeviceAccess on a device keep it.
func applySeatAccess(seat string, uid uint32, has bool) {
	applyDeviceAccess(map[string]int64{seat: seatWant(uid, has)}, nil, false)
}

// seatWant is the uid a seat's active user is granted as, -1 for none.
func seatWant(uid uint32, has bool) int64 {
	if has && uid != 0 {
		return int64(uid)
	}
	return -1
}

// applyDeviceAccess brings the ACLs in line with seats (seat -> active
// uid, -1 for none; a seat not named keeps the user it had) and, when
// withGrants, with grants, the sessions' ExtraDeviceAccess. Only the
// nodes whose set of users can have changed are rewritten: the uaccess
// nodes of a seat whose user changed, and the nodes tagged with an
// xaccess ID whose set of users changed. A seat, or the grants, seen for
// the first time count as changed, so every node is set once at startup
// whatever an earlier daemon left on it.
func applyDeviceAccess(seats map[string]int64, grants []xaccessGrant, withGrants bool) {
	if !uaccessEnabled {
		return
	}
	uaccessMu.Lock()
	defer uaccessMu.Unlock()
	changedSeats := map[string]bool{}
	for seat, want := range seats {
		if prev, ok := uaccessUser[seat]; ok && prev == want {
			continue
		}
		uaccessUser[seat] = want
		changedSeats[seat] = true
	}
	var changedIDs map[string]bool
	allIDs := false
	if withGrants {
		if uaccessGrantsSet {
			changedIDs = grantsDiff(uaccessGrants, grants)
		} else {
			allIDs = true
		}
		uaccessGrants, uaccessGrantsSet = grants, true
	}
	if len(changedSeats) == 0 && len(changedIDs) == 0 && !allIDs {
		return
	}
	for _, d := range accessDevices() {
		hit := d.uaccess && changedSeats[d.seat]
		for _, id := range d.xaccess {
			hit = hit || allIDs || changedIDs[id]
		}
		if !hit {
			continue
		}
		active, ok := uaccessUser[d.seat]
		if !ok {
			active = -1
		}
		if err := applyDeviceUsers(d.path, deviceUsers(d, active, uaccessGrants)); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: uaccess %s: %v\n", d.path, err)
		}
	}
	if !changedSeats["seat0"] {
		return
	}
	for _, path := range staticAccessNodes() {
		d := deviceInfo{path: path, seat: "seat0", uaccess: true}
		if err := applyDeviceUsers(path, deviceUsers(d, uaccessUser["seat0"], nil)); err != nil && !errors.Is(err, unix.ENOENT) {
			fmt.Fprintf(os.Stderr, "slinit-logind: uaccess %s: %v\n", path, err)
		}
	}
}

// staticAccessNodes lists the static nodes tagged uaccess that no device
// is behind yet: /dev/snd/seq and /dev/snd/timer, which are there from
// boot so that opening one loads its module. The tag index lists devices,
// so they are not in it before that, and only their group could open
// them. udev links them, by a rule's static_node= option, under
// static_node-tags/<tag>. One whose module is loaded is a device like any
// other, on the seat its entry names, and is left to accessDevices. A
// static node names no seat and goes to seat0's user.
func staticAccessNodes() []string {
	dir := filepath.Join(udevRunDir, "static_node-tags", "uaccess")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		path, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		var st unix.Stat_t
		if unix.Stat(path, &st) != nil {
			continue
		}
		var kind byte
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFCHR:
			kind = 'c'
		case unix.S_IFBLK:
			kind = 'b'
		default:
			continue
		}
		maj, min := unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev))
		_, err = devNodePathFunc(kind, strconv.FormatUint(uint64(maj), 10), strconv.FormatUint(uint64(min), 10))
		if errors.Is(err, os.ErrNotExist) {
			out = append(out, path)
		}
	}
	return out
}

// grantsDiff names the xaccess IDs whose set of users differs between
// two sets of grants.
func grantsDiff(a, b []xaccessGrant) map[string]bool {
	users := func(gs []xaccessGrant) map[string][]uint32 {
		m := map[string][]uint32{}
		for _, g := range gs {
			for _, id := range g.ids {
				if !slices.Contains(m[id], g.uid) {
					m[id] = append(m[id], g.uid)
				}
			}
		}
		for _, l := range m {
			slices.Sort(l)
		}
		return m
	}
	ua, ub := users(a), users(b)
	out := map[string]bool{}
	for id, l := range ua {
		if !slices.Equal(l, ub[id]) {
			out[id] = true
		}
	}
	for id := range ub {
		if _, ok := ua[id]; !ok {
			out[id] = true
		}
	}
	return out
}

// applyDeviceUsers sets path's named users to uids. When that fails it
// takes every named user's entry away, as systemd's builtin resets the
// ACL rather than leave a half-applied one, and returns the first error.
func applyDeviceUsers(path string, uids []uint32) error {
	err := setDeviceUsersFunc(path, uids)
	if err != nil && len(uids) > 0 {
		_ = setDeviceUsersFunc(path, nil)
	}
	return err
}

// accessDevices lists the device nodes tagged uaccess or xaccess-<ID>,
// with their seat (ID_SEAT, or seat0 when unset) and tags, in the order
// of their udev ids.
func accessDevices() []deviceInfo {
	tagsDir := filepath.Join(udevRunDir, "tags")
	dirs, err := os.ReadDir(tagsDir)
	if err != nil {
		return nil
	}
	listed := map[string][]string{} // udev id -> the tag dirs listing it
	for _, dir := range dirs {
		tag := dir.Name()
		if tag != "uaccess" && !strings.HasPrefix(tag, "xaccess-") {
			continue
		}
		ents, err := os.ReadDir(filepath.Join(tagsDir, tag))
		if err != nil {
			continue
		}
		for _, e := range ents {
			id := e.Name() // c226:0, b11:0; "+subsys:name" entries have no node
			if len(id) < 2 || (id[0] != 'c' && id[0] != 'b') {
				continue
			}
			listed[id] = append(listed[id], tag)
		}
	}
	ids := make([]string, 0, len(listed))
	for id := range listed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []deviceInfo
	for _, id := range ids {
		maj, min, ok := strings.Cut(id[1:], ":")
		if !ok {
			continue
		}
		path, err := devNodePathFunc(id[0], maj, min)
		if err != nil {
			continue
		}
		db := readDeviceDB(id)
		d := deviceInfo{path: path, seat: db.seat}
		tags, current := db.tags, db.current
		if !db.hasTags {
			// No tag lines in the database: the index is all there is.
			tags, current = listed[id], listed[id]
		}
		d.uaccess = slices.Contains(tags, "uaccess") || slices.Contains(listed[id], "uaccess")
		d.xaccess = xaccessIDs(current)
		out = append(out, d)
	}
	return out
}

// deviceDB is what udev's database says about a device.
type deviceDB struct {
	seat    string   // ID_SEAT, seat0 when unset
	tags    []string // every tag it was given (G:)
	current []string // the tags it has now (Q:; G: when udev has no Q:)
	hasTags bool     // any tag lines at all
	found   bool     // the entry exists
}

// readDeviceDB reads udev's database entry for the device with udev id
// (c226:0). systemd-udevd writes a tag the device ever had as "G:" and
// one it has now as "Q:"; eudev writes only "G:", and then those are the
// current ones too. xaccess matches current tags, as systemd's builtin
// does, so a rule that stopped tagging a device stops granting it.
func readDeviceDB(id string) deviceDB {
	db := deviceDB{seat: "seat0"}
	b, err := os.ReadFile(filepath.Join(udevRunDir, "data", id))
	if err != nil {
		return db
	}
	db.found = true
	hasQ := false
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "E:ID_SEAT="):
			if v := strings.TrimPrefix(line, "E:ID_SEAT="); v != "" {
				db.seat = v
			}
		case strings.HasPrefix(line, "G:"):
			db.tags = append(db.tags, line[2:])
		case strings.HasPrefix(line, "Q:"):
			db.current = append(db.current, line[2:])
			hasQ = true
		}
	}
	if !hasQ {
		db.current = db.tags
	}
	db.hasTags = len(db.tags) > 0 || hasQ
	return db
}

// xaccessIDs picks the IDs out of "xaccess-<ID>" tags.
func xaccessIDs(tags []string) []string {
	var out []string
	for _, t := range tags {
		if id, ok := strings.CutPrefix(t, "xaccess-"); ok && id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// devNodePath resolves a char ('c') or block ('b') major:minor to its
// node through sysfs, asking only the right kind: block 11:0 and char
// 11:0 are different devices.
func devNodePath(kind byte, maj, min string) (string, error) {
	if _, err := strconv.ParseUint(maj, 10, 32); err != nil {
		return "", err
	}
	if _, err := strconv.ParseUint(min, 10, 32); err != nil {
		return "", err
	}
	dir := "char"
	if kind == 'b' {
		dir = "block"
	}
	b, err := os.ReadFile(filepath.Join("/sys/dev", dir, maj+":"+min, "uevent"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "DEVNAME="); ok {
			return "/dev/" + v, nil
		}
	}
	return "", errors.New("no DEVNAME")
}

// setDeviceUsers rewrites path's access ACL so uids are its named users,
// each with read/write. An ACL that is already that is left as it is.
func setDeviceUsers(path string, uids []uint32) error {
	var acl []aclEntry
	buf := make([]byte, 4096)
	n, err := unix.Getxattr(path, aclXattr, buf)
	switch {
	case err == nil:
		if acl, err = decodeACL(buf[:n]); err != nil {
			return err
		}
	case errors.Is(err, unix.ENODATA):
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			return err
		}
		acl = aclFromMode(st.Mode)
	default:
		return err
	}
	next, err := grantOnlyUsers(acl, uids)
	if err != nil {
		return err
	}
	if slices.Equal(next, acl) {
		return nil
	}
	return unix.Setxattr(path, aclXattr, encodeACL(next), 0)
}

var (
	// uaccessSeatsDir and uaccessSessionsDir hold the records this
	// daemon writes; variables so the tests can point the hotplug helper
	// elsewhere.
	uaccessSeatsDir    = "/run/systemd/seats"
	uaccessSessionsDir = "/run/systemd/sessions"
	// deviceEnvFunc reads the udev event's environment the helper runs
	// in; a variable for the tests.
	deviceEnvFunc = os.Getenv
)

// uaccessDevice is the hotplug half, run by udev for each device tagged
// uaccess or xaccess-<ID> as it appears (`slinit-logind uaccess-device
// %N $env{ID_SEAT}`, from data/udev/rules.d/73-slinit-seat-late.rules).
// It sets the one node's named users to what deviceUsers says, as
// systemd's uaccess builtin and elogind-uaccess-command do, reading the
// seat's active user and the sessions' ExtraDeviceAccess from the
// records and not from the daemon, which may be busy or not yet running.
//
// The node's tags come from the event's environment (CURRENT_TAGS and
// TAGS, which udev exports to RUN programs), or from udev's database
// when it is run by hand; a node of which neither says anything is taken
// to be tagged uaccess alone, which is what this helper handled before
// xaccess.
//
// When no logind has written the seat records the node is left alone, as
// systemd does: at early boot, before the daemon starts, there is no one
// to grant and no one to take from; the daemon covers every tagged node
// once it runs. A seat with no active session, or an unreadable record,
// takes the seat's user's entry away.
func uaccessDevice(devnode, seat string) error {
	if seat == "" {
		seat = "seat0"
	}
	if !validSeatName(seat) {
		return fmt.Errorf("invalid seat name %q", seat)
	}
	if !strings.HasPrefix(devnode, "/dev/") || filepath.Clean(devnode) != devnode {
		return fmt.Errorf("not a device node path: %q", devnode)
	}
	if _, err := os.Stat(uaccessSeatsDir); err != nil {
		return nil
	}
	d := helperDevice(devnode, seat)
	want := func() []uint32 {
		active := int64(-1)
		if d.uaccess {
			active = seatActiveUID(seat)
		}
		var grants []xaccessGrant
		if len(d.xaccess) > 0 {
			grants = recordGrants(uaccessSessionsDir)
		}
		return deviceUsers(d, active, grants)
	}
	// The daemon rewrites the same ACL when a session opens or closes,
	// and neither side locks the other out: a record that changed while
	// this helper wrote its set would leave a user it has just removed
	// (or miss one it has just added). So read the records again after
	// writing and write again while they moved, a few times at most;
	// the daemon's own write after a change is the one that settles it.
	uids := want()
	for try := 0; ; try++ {
		if err := applyDeviceUsers(devnode, uids); err != nil {
			return err
		}
		again := want()
		if slices.Equal(again, uids) || try == 2 {
			return nil
		}
		uids = again
	}
}

// helperDevice is what the hotplug helper knows of the node's tags.
func helperDevice(devnode, seat string) deviceInfo {
	d := deviceInfo{path: devnode, seat: seat}
	all, current := splitTagList(deviceEnvFunc("TAGS")), splitTagList(deviceEnvFunc("CURRENT_TAGS"))
	if all == nil && current == nil {
		if db, ok := deviceDBForNode(devnode); ok && db.hasTags {
			all, current = db.tags, db.current
		}
	}
	if all == nil && current == nil {
		d.uaccess = true
		return d
	}
	if current == nil {
		current = all // eudev exports TAGS only
	}
	d.uaccess = slices.Contains(all, "uaccess") || slices.Contains(current, "uaccess")
	d.xaccess = xaccessIDs(current)
	return d
}

// splitTagList splits udev's ":a:b:" tag list; nil for an empty one.
func splitTagList(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ":") {
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// deviceDBForNode finds the node's entry in udev's database by its
// device number.
func deviceDBForNode(devnode string) (deviceDB, bool) {
	var st unix.Stat_t
	if err := unix.Stat(devnode, &st); err != nil {
		return deviceDB{}, false
	}
	kind := ""
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFCHR:
		kind = "c"
	case unix.S_IFBLK:
		kind = "b"
	default:
		return deviceDB{}, false
	}
	id := fmt.Sprintf("%s%d:%d", kind, unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)))
	db := readDeviceDB(id)
	return db, db.found
}

// seatActiveUID reads the seat's active user from its record, -1 for
// none, for root, or for a record that cannot be read.
func seatActiveUID(seat string) int64 {
	env, err := readEnvRecord(filepath.Join(uaccessSeatsDir, seat))
	if err != nil {
		return -1
	}
	uid, err := strconv.ParseUint(env["ACTIVE_UID"], 10, 32)
	if err != nil || uid == 0 {
		return -1
	}
	return int64(uid)
}

// recordGrants reads the sessions' ExtraDeviceAccess from their records
// in dir, as systemd's builtin reads them through sd-login: a session in
// state "closing" is skipped, and so is one whose record cannot be read
// or names no valid UID. IDs are checked as CreateSession checks them.
func recordGrants(dir string) []xaccessGrant {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []xaccessGrant
	for _, e := range ents {
		name := e.Name()
		// Hidden names are records being written (writeFileAtomic).
		if strings.HasPrefix(name, ".") || !e.Type().IsRegular() {
			continue
		}
		env, err := readEnvRecord(filepath.Join(dir, name))
		if err != nil || env["STATE"] == "closing" {
			continue
		}
		uid, err := strconv.ParseUint(env["UID"], 10, 32)
		if err != nil || uid == 0 {
			continue
		}
		var ids []string
		for _, id := range strings.Fields(env["EXTRA_DEVICE_ACCESS"]) {
			if validExtraDeviceID(id) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			out = append(out, xaccessGrant{uint32(uid), ids})
		}
	}
	return out
}

// maxRecordSize bounds what is read of one record: the daemon's are a
// few hundred bytes.
const maxRecordSize = 64 << 10

// readEnvRecord reads a /run/systemd record into its assignments.
func readEnvRecord(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecordSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxRecordSize {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxRecordSize)
	}
	return envfile.Map(b), nil
}

// validSeatName accepts what systemd's seat_name_is_valid does: "seat"
// followed by letters, digits, '-' and '_'. The name becomes a path
// component, so nothing else may pass.
func validSeatName(s string) bool {
	rest, ok := strings.CutPrefix(s, "seat")
	if !ok || len(s) > 255 {
		return false
	}
	for _, c := range rest {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
