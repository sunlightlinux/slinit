package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
)

type sessionRow struct {
	ID   string
	UID  uint32
	User string
	Seat string
	Path dbus.ObjectPath
}

type userRow struct {
	UID  uint32
	Name string
	Path dbus.ObjectPath
}

type seatRow struct {
	ID   string
	Path dbus.ObjectPath
}

// now is a variable so the tests can fix "5min ago".
var now = time.Now

// procRoot and cgroupRoot let the tests supply process names and a
// session's cgroup.
var (
	procRoot   = "/proc"
	cgroupRoot = "/sys/fs/cgroup"
)

// table collects rows and prints them in columns one space apart, the
// columns named in right right-aligned, as loginctl aligns its numbers.
type table struct {
	right map[int]bool
	rows  [][]string
}

// add takes a row. What a session's owner or a remote host chose is in
// some cells: control characters are escaped, so that none acts on the
// terminal of whoever lists.
func (t *table) add(cells ...string) {
	for i, c := range cells {
		cells[i] = util.EscapeLine(c)
	}
	t.rows = append(t.rows, cells)
}

func (t *table) print(w io.Writer) {
	var width []int
	for _, r := range t.rows {
		for i, c := range r {
			if i >= len(width) {
				width = append(width, 0)
			}
			width[i] = max(width[i], len([]rune(c)))
		}
	}
	for _, r := range t.rows {
		var b strings.Builder
		for i, c := range r {
			pad := strings.Repeat(" ", width[i]-len([]rune(c)))
			if i > 0 {
				b.WriteByte(' ')
			}
			if t.right[i] {
				b.WriteString(pad + c)
			} else if i < len(r)-1 {
				b.WriteString(c + pad)
			} else {
				b.WriteString(c)
			}
		}
		fmt.Fprintln(w, b.String())
	}
}

// legend prints loginctl's footer, which always uses the plural ("1
// sessions listed.").
func legend(w io.Writer, o options, n int, what string) {
	if o.noLegend {
		return
	}
	fmt.Fprintf(w, "\n%d %ss listed.\n", n, what)
}

// hasEnded says why a session or user is left out of a list, unless it
// ended since the list was made: that is no news.
func hasEnded(kind, name string, err error) {
	var e dbus.Error
	if errors.As(err, &e) {
		switch e.Name {
		case "org.freedesktop.DBus.Error.UnknownObject", // systemd-logind
			"org.freedesktop.DBus.Error.UnknownInterface", // slinit-logind before 4.24.0
			"org.freedesktop.DBus.Error.NoSuchObject":
			return
		}
	}
	fmt.Fprintf(os.Stderr, "loginctl: failed to get the properties of %s %s, left out: %s\n", kind, name, errText(err))
}

func listSessions(w io.Writer, b login1, o options) error {
	body, err := b.Call(login1Path, managerIface, "ListSessions")
	if err != nil {
		return err
	}
	var rows []sessionRow
	if err := dbus.Store(body, &rows); err != nil {
		return err
	}
	// loginctl sorts by id as a string, so c10 comes before c2.
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	t := &table{right: map[int]bool{0: true, 1: true}}
	if !o.noLegend {
		t.add("SESSION", "UID", "USER", "SEAT", "LEADER", "CLASS", "TTY", "IDLE", "SINCE")
	}
	var js []map[string]any
	listed := 0
	for _, r := range rows {
		props, err := b.GetAll(r.Path, sessionIface)
		if err != nil {
			hasEnded("session", r.ID, err)
			continue
		}
		listed++
		leaderPID, _ := props["Leader"].Value().(uint32)
		leader := "-"
		if leaderPID != 0 {
			leader = strconv.FormatUint(uint64(leaderPID), 10)
		}
		idleHint, _ := props["IdleHint"].Value().(bool)
		sinceUS, _ := props["IdleSinceHint"].Value().(uint64)
		idle, since := "no", "-"
		if idleHint {
			idle = "yes"
			if sinceUS != 0 {
				since = formatTimestamp(sinceUS)
			}
		}
		t.add(r.ID, strconv.FormatUint(uint64(r.UID), 10), r.User,
			dash(r.Seat), leader, dash(str(props, "Class")), dash(str(props, "TTY")), idle, since)
		js = append(js, map[string]any{
			"session": r.ID, "uid": r.UID, "user": r.User, "seat": orNull(r.Seat),
			"leader": numOrNull(leaderPID), "class": orNull(str(props, "Class")),
			"tty": orNull(str(props, "TTY")), "idle": idleHint, "since": sinceOrNull(idleHint, sinceUS),
		})
	}
	if o.json != "" {
		return writeJSON(w, o.json, js)
	}
	t.print(w)
	legend(w, o, listed, "session")
	return nil
}

func listUsers(w io.Writer, b login1, o options) error {
	body, err := b.Call(login1Path, managerIface, "ListUsers")
	if err != nil {
		return err
	}
	var rows []userRow
	if err := dbus.Store(body, &rows); err != nil {
		return err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].UID < rows[j].UID })
	t := &table{right: map[int]bool{0: true}}
	if !o.noLegend {
		t.add("UID", "USER", "LINGER", "STATE")
	}
	var js []map[string]any
	listed := 0
	for _, r := range rows {
		props, err := b.GetAll(r.Path, userIface)
		if err != nil {
			hasEnded("user", r.Name, err)
			continue
		}
		listed++
		linger, _ := props["Linger"].Value().(bool)
		t.add(strconv.FormatUint(uint64(r.UID), 10), r.Name, yesNo(linger), dash(str(props, "State")))
		js = append(js, map[string]any{"uid": r.UID, "user": r.Name, "linger": linger, "state": orNull(str(props, "State"))})
	}
	if o.json != "" {
		return writeJSON(w, o.json, js)
	}
	t.print(w)
	legend(w, o, listed, "user")
	return nil
}

func listSeats(w io.Writer, b login1, o options) error {
	body, err := b.Call(login1Path, managerIface, "ListSeats")
	if err != nil {
		return err
	}
	var rows []seatRow
	if err := dbus.Store(body, &rows); err != nil {
		return err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	if o.json != "" {
		var js []map[string]any
		for _, r := range rows {
			js = append(js, map[string]any{"seat": r.ID})
		}
		return writeJSON(w, o.json, js)
	}
	if !o.noLegend {
		fmt.Fprintln(w, "SEAT")
	}
	for _, r := range rows {
		fmt.Fprintln(w, r.ID)
	}
	legend(w, o, len(rows), "seat")
	return nil
}

func sessionStatus(w io.Writer, b login1, id string) error {
	p, _, err := resolveSession(b, id)
	if err != nil {
		return err
	}
	props, err := b.GetAll(p, sessionIface)
	if err != nil {
		return err
	}
	uid := firstField(props["User"].Value())
	fmt.Fprintf(w, "%s - %s (%s)\n", str(props, "Id"), str(props, "Name"), uid)
	var bl block
	if ts, _ := props["Timestamp"].Value().(uint64); ts != 0 {
		bl.f("Since", formatTimestamp(ts)+"; "+ago(ts))
	}
	bl.f("State", str(props, "State"))
	if leader, _ := props["Leader"].Value().(uint32); leader != 0 {
		bl.f("Leader", fmt.Sprintf("%d (%s)", leader, comm(leader)))
	}
	if seat := firstField(props["Seat"].Value()); seat != "" {
		if vt, _ := props["VTNr"].Value().(uint32); vt != 0 {
			seat += fmt.Sprintf("; vc%d", vt)
		}
		bl.f("Seat", seat)
	}
	bl.f("TTY", str(props, "TTY"))
	bl.f("Display", str(props, "Display"))
	remote := "no"
	if r, _ := props["Remote"].Value().(bool); r {
		remote = "yes"
		if host := str(props, "RemoteHost"); host != "" {
			remote = host
			if u := str(props, "RemoteUser"); u != "" {
				remote = u + "@" + host
			}
		}
	}
	bl.f("Remote", remote)
	bl.f("Service", str(props, "Service"))
	bl.f("Type", str(props, "Type"))
	bl.f("Class", str(props, "Class"))
	bl.f("Desktop", str(props, "Desktop"))
	idle, _ := props["IdleHint"].Value().(bool)
	bl.f("Idle", yesNo(idle))
	if scope := str(props, "Scope"); scope != "" {
		bl.f("Unit", scope)
		bl.f("Limits", scopeLimits(scope))
		bl.tree = processTree(scope)
	}
	bl.print(w)
	return nil
}

func userStatus(w io.Writer, b login1, u string, lines int, output string) error {
	uid, err := resolveUID(u)
	if err != nil {
		return err
	}
	p, err := userPath(b, uid)
	if err != nil {
		return err
	}
	props, err := b.GetAll(p, userIface)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s (%d)\n", str(props, "Name"), uid)
	var bl block
	if ts, _ := props["Timestamp"].Value().(uint64); ts != 0 {
		bl.f("Since", formatTimestamp(ts)+"; "+ago(ts))
	}
	bl.f("State", str(props, "State"))
	bl.f("Sessions", markedSessions(props["Sessions"].Value(), firstField(props["Display"].Value())))
	linger, _ := props["Linger"].Value().(bool)
	bl.f("Linger", yesNo(linger))
	bl.print(w)
	// loginctl shows the journal of the user's slice. slinit's journal
	// records no slice or session, only the sender's _UID, so these are
	// the lines of the user's processes since they logged in. Root's
	// would be those of every system daemon: none are shown.
	if lines > 0 && uid != 0 {
		ts, _ := props["Timestamp"].Value().(uint64)
		if out := userJournal(uid, ts, lines, output); len(out) > 0 {
			fmt.Fprintln(w)
			w.Write(out)
		}
	}
	return nil
}

// userJournal returns the last n journal lines of uid since the
// realtime instant since (microseconds; 0 for no bound), from
// the system journal through slinit-journalctl, as slinitctl status gets
// a service's. Nothing when it is not installed or the query fails: the
// system journal is served to root only, and the status above is the
// answer either way. output is slinit-journalctl's -o, "" for short.
// userJournalTimeout bounds the query. loginctl did not use the control
// socket before -n; a wedged PID 1 must not hang it now.
var userJournalTimeout = 3 * time.Second

var userJournal = func(uid uint32, since uint64, n int, output string) []byte {
	bin, err := exec.LookPath("slinit-journalctl")
	if err != nil {
		return nil
	}
	if output == "" {
		output = "short"
	}
	args := []string{"--system", "-q", "--no-pager", "-o", output, "-n", strconv.Itoa(n)}
	if since != 0 {
		args = append(args, "--since", time.UnixMicro(int64(since)).UTC().Format(time.RFC3339))
	}
	args = append(args, "_UID="+strconv.FormatUint(uint64(uid), 10))
	ctx, cancel := context.WithTimeout(context.Background(), userJournalTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	// Killed, it may leave a child holding its stdout open; stop
	// waiting for that too.
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return out
}

func seatStatus(w io.Writer, b login1, name string) error {
	p, _, err := resolveSeat(b, name)
	if err != nil {
		return err
	}
	props, err := b.GetAll(p, seatIface)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, str(props, "Id"))
	var bl block
	bl.f("Sessions", markedSessions(props["Sessions"].Value(), firstField(props["ActiveSession"].Value())))
	bl.print(w)
	fmt.Fprintf(w, "%8s:\n", "Devices")
	for _, l := range deviceTree(seatDevices(str(props, "Id"))) {
		fmt.Fprintf(w, "%10s%s\n", "", util.EscapeLine(l))
	}
	return nil
}

// markedSessions lists a(so) ids, the one named by mark starred, as
// loginctl marks the active (seat) or display (user) session.
func markedSessions(v any, mark string) string {
	var out []string
	for _, id := range firstFields(v) {
		if id == mark {
			id = "*" + id
		}
		out = append(out, id)
	}
	return strings.Join(out, " ")
}

// block collects "Label: value" lines and prints them with the labels
// right-aligned to the longest, as loginctl's status output does. Empty
// values are left out, and control characters escaped, as in a table.
type block struct {
	labels, values []string
	tree           []string // lines under the last field, e.g. processes
}

func (b *block) f(label, value string) {
	if value == "" {
		return
	}
	b.labels = append(b.labels, label)
	b.values = append(b.values, value)
}

func (b *block) print(w io.Writer) {
	width := 0
	for _, l := range b.labels {
		width = max(width, len(l))
	}
	for i, l := range b.labels {
		fmt.Fprintf(w, "%*s: %s\n", width, l, util.EscapeLine(b.values[i]))
	}
	for _, t := range b.tree {
		fmt.Fprintf(w, "%*s%s\n", width+2, "", util.EscapeLine(t))
	}
}

// processTree lists the processes in a session's cgroup, systemd's
// tree under "Unit:" without the nesting. slinit-logind reports the
// scope as a cgroup directory; only one under cgroupRoot is read, and a
// systemd unit name, which has no such directory, lists nothing.
// scopeLimits reads, from the session's cgroup, the limits that hold on
// it (slinit-logind writes them from CreateSession's properties since
// 4.9.0), as systemctl status shows them on a session scope: what the
// kernel has, not what was asked for. "" when there are none, or the
// scope is not under the cgroup root.
func scopeLimits(scope string) string {
	dir := filepath.Clean(scope)
	if !strings.HasPrefix(dir, "/") {
		dir = filepath.Join(cgroupRoot, dir)
	}
	if rel, err := filepath.Rel(cgroupRoot, dir); err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	return formatLimits(func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	})
}

// formatLimits renders the limits read through read (a cgroup file's
// trimmed contents, "" when absent), leaving out the kernel's defaults.
func formatLimits(read func(string) string) string {
	var out []string
	if v := read("memory.max"); v != "" && v != "max" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			v = formatBytes(n)
		}
		out = append(out, "memory "+v)
	}
	if v := read("pids.max"); v != "" && v != "max" {
		out = append(out, "tasks "+v)
	}
	if read("cpu.idle") == "1" {
		out = append(out, "cpu idle")
	} else if v := read("cpu.weight"); v != "" && v != "100" {
		out = append(out, "cpu weight "+v)
	}
	if line, _, _ := strings.Cut(read("io.weight"), "\n"); strings.HasPrefix(line, "default ") && line != "default 100" {
		out = append(out, "io weight "+strings.TrimPrefix(line, "default "))
	}
	return strings.Join(out, ", ")
}

// formatBytes is n in the largest binary unit that divides it, as
// systemd prints a MemoryMax= (200M, 1.5G stays bytes-exact as 1536M).
func formatBytes(n uint64) string {
	for _, u := range []struct {
		shift  uint
		suffix string
	}{{40, "T"}, {30, "G"}, {20, "M"}, {10, "K"}} {
		if n >= 1<<u.shift && n%(1<<u.shift) == 0 {
			return strconv.FormatUint(n>>u.shift, 10) + u.suffix
		}
	}
	return strconv.FormatUint(n, 10)
}

func processTree(scope string) []string {
	dir := filepath.Clean(scope)
	if !strings.HasPrefix(dir, "/") {
		dir = filepath.Join(cgroupRoot, dir)
	}
	if rel, err := filepath.Rel(cgroupRoot, dir); err != nil || strings.HasPrefix(rel, "..") {
		return nil
	}
	var pids []int
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "cgroup.procs" {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, f := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(f); err == nil {
				pids = append(pids, n)
			}
		}
		return nil
	})
	sort.Ints(pids)
	var out []string
	for i, pid := range pids {
		branch := "├─"
		if i == len(pids)-1 {
			branch = "└─"
		}
		out = append(out, fmt.Sprintf("%s%d %s", branch, pid, cmdline(pid)))
	}
	return out
}

func comm(pid uint32) string {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.FormatUint(uint64(pid), 10), "comm"))
	if err != nil {
		return "n/a"
	}
	return strings.TrimSpace(string(b))
}

func cmdline(pid int) string {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(b) == 0 {
		return comm(uint32(pid))
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
}

// showObject prints an object's properties as KEY=VALUE, sorted, like
// loginctl show-*: empty values are left out unless --all, -p picks
// names, and --value prints the values alone.
func showObject(w io.Writer, b login1, p dbus.ObjectPath, iface string, o options) error {
	props, err := b.GetAll(p, iface)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		wanted, expected := wantedProperty(o.property, k)
		if !wanted {
			continue
		}
		v := formatValue(k, props[k].Value())
		if expected != nil && !hasValue(props[k].Value(), v, *expected) {
			continue
		}
		// A string of several lines is named as unprintable, a type with
		// no text form is left out, as in systemd.
		_, isText := props[k].Value().(string)
		if (v == "" || (v == unprintable && !isText)) && !o.all && len(o.property) == 0 {
			continue
		}
		if o.value {
			fmt.Fprintln(w, v)
		} else {
			fmt.Fprintf(w, "%s=%s\n", k, v)
		}
	}
	return nil
}

// wantedProperty says whether -p asks for a property, all of them when it
// was not given, and which value alone it is to be shown with, nil for any:
// NAME goes before NAME=VALUE, and the first NAME=VALUE counts, as in
// systemd's bus_message_print_all_properties.
func wantedProperty(filter []string, name string) (wanted bool, expected *string) {
	if len(filter) == 0 || slices.Contains(filter, name) {
		return true, nil
	}
	for _, f := range filter {
		if v, ok := strings.CutPrefix(f, name+"="); ok {
			return true, &v
		}
	}
	return false, nil
}

// hasValue says whether a property, shown as text, has the value -p asked
// for. As in systemd, a boolean is compared as one, a list is shown whatever
// it holds, and what has no text form has no value.
func hasValue(v any, text, expected string) bool {
	switch v.(type) {
	case string:
		return text == expected
	case bool:
		switch strings.ToLower(expected) {
		case "1", "yes", "y", "true", "t", "on":
			return text == "yes"
		case "0", "no", "n", "false", "f", "off":
			return text == "no"
		}
		return false
	}
	if text == unprintable {
		return false
	}
	if x, ok := v.([]any); ok && len(x) == 2 { // a reference such as (so)
		if _, ok := x[1].(dbus.ObjectPath); ok {
			return text == expected
		}
	}
	return reflect.ValueOf(v).Kind() == reflect.Slice || text == expected
}

// formatValue renders a property as systemd's show does: yes/no for
// booleans, a date for a *Timestamp in microseconds (empty for 0), the
// first member of a struct such as (so) or (uo), and an array of such
// structs as the list of their first members.
func formatValue(name string, v any) string {
	switch x := v.(type) {
	case string:
		// As systemd's show: a value is one line.
		if strings.Contains(x, "\n") {
			return unprintable
		}
		return x
	case dbus.ObjectPath:
		return string(x)
	case bool:
		return yesNo(x)
	case uint64:
		if strings.HasSuffix(name, "Timestamp") {
			if x == 0 {
				return ""
			}
			return formatTimestamp(x)
		}
		if strings.HasSuffix(name, "USec") {
			return formatTimespan(x)
		}
		return strconv.FormatUint(x, 10)
	case []string:
		return strings.Join(x, " ")
	case []any:
		// godbus delivers a D-Bus struct as []any. systemd prints the
		// (so) and (uo) references by their first member and every
		// other struct as unprintable.
		if len(x) == 2 {
			if _, ok := x[1].(dbus.ObjectPath); ok {
				return firstField(x)
			}
		}
		return unprintable
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		return unprintable
	case reflect.Slice:
		if rv.Len() > 0 && isStructLike(rv.Index(0)) {
			return strings.Join(firstFields(v), " ")
		}
		parts := make([]string, rv.Len())
		for i := range parts {
			parts[i] = fmt.Sprint(rv.Index(i).Interface())
		}
		return strings.Join(parts, " ")
	case reflect.Struct:
		return firstField(v)
	}
	return fmt.Sprint(v)
}

// unprintable is what systemd's show writes for a value it has no text
// form for; such a property is shown only with --all.
const unprintable = "[unprintable]"

func isStructLike(v reflect.Value) bool {
	for v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	return v.Kind() == reflect.Struct || v.Kind() == reflect.Slice
}

// firstField returns the first member of a D-Bus struct such as (so) or
// (uo), which godbus hands over as []any or as a Go struct.
func firstField(v any) string {
	rv := reflect.ValueOf(v)
	for rv.IsValid() && rv.Kind() == reflect.Interface {
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return ""
	}
	switch rv.Kind() {
	case reflect.Struct:
		if rv.NumField() == 0 {
			return ""
		}
		return fmt.Sprint(rv.Field(0).Interface())
	case reflect.Slice:
		if rv.Len() == 0 {
			return ""
		}
		return fmt.Sprint(rv.Index(0).Interface())
	}
	return ""
}

// firstFields maps firstField over an array of structs.
func firstFields(v any) []string {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]string, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		if s := firstField(rv.Index(i).Interface()); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// formatTimespan writes microseconds the way systemd's show writes a
// *USec property: "30s", "1h 30min", "infinity".
func formatTimespan(us uint64) string {
	if us == ^uint64(0) {
		return "infinity"
	}
	if us == 0 {
		return "0"
	}
	units := []struct {
		name string
		us   uint64
	}{
		{"y", 31557600000000}, {"month", 2629800000000}, {"w", 604800000000},
		{"d", 86400000000}, {"h", 3600000000}, {"min", 60000000},
		{"s", 1000000}, {"ms", 1000}, {"us", 1},
	}
	var parts []string
	for _, u := range units {
		if us >= u.us {
			parts = append(parts, fmt.Sprintf("%d%s", us/u.us, u.name))
			us %= u.us
		}
	}
	return strings.Join(parts, " ")
}

func formatTimestamp(us uint64) string {
	return time.UnixMicro(int64(us)).Format("Mon 2006-01-02 15:04:05 MST")
}

// ago is systemd's relative time: "10s ago", "5min ago", "13h 5min
// ago", "1 day 13h ago".
func ago(us uint64) string {
	d := now().Sub(time.UnixMicro(int64(us)))
	switch {
	case d < 0:
		return "in the future"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dmin ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dmin ago", int(d.Hours()), int(d.Minutes())%60)
	}
	days := int(d.Hours() / 24)
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("%d %s %dh ago", days, unit, int(d.Hours())%24)
}

func str(props map[string]dbus.Variant, k string) string {
	s, _ := props[k].Value().(string)
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// writeJSON prints a list as loginctl --json does: an array of objects
// keyed by the lower-cased column names, a missing value as null.
func writeJSON(w io.Writer, mode string, rows []map[string]any) error {
	if rows == nil {
		rows = []map[string]any{}
	}
	if mode == "auto" {
		mode = "short"
		if isTerminal(w) {
			mode = "pretty"
		}
	}
	var b []byte
	var err error
	if mode == "pretty" {
		b, err = json.MarshalIndent(rows, "", "  ")
	} else {
		b, err = json.Marshal(rows)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}

// isTerminal says whether w is a terminal, for -j.
func isTerminal(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func numOrNull(n uint32) any {
	if n == 0 {
		return nil
	}
	return n
}

func sinceOrNull(idle bool, us uint64) any {
	if !idle || us == 0 {
		return nil
	}
	return us
}
