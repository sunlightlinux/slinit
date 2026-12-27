package config

import (
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A service's .socket unit.
//
// systemd ships many daemons as a pair: foo.socket holds the listening
// sockets, foo.service the daemon that is handed them (LISTEN_FDS). A
// daemon written for that (cups, pcscd, avahi, sshd's socket mode)
// finds no socket of its own to listen on when started without them.
// slinit has the same activation built into the service
// (socket-listen, socket-permissions, socket-uid/gid, socket-reuseport),
// so the loader reads the pair's socket unit with the service and maps
// it there: foo.socket, or the units the service's Sockets= names,
// with the socket unit's drop-ins, from the unit's own directory or the
// unit directories.
//
// The daemon is started with its sockets (socket-activation =
// immediate): systemd starts it on the first connection, but the
// socket unit is the one usually enabled and the daemon then has to
// come up anyway; socket-activation = on-demand gives the lazy start in
// an override. Accept=yes pairs a socket with a template foo@.service,
// one instance per connection, which slinit loads as no service name;
// that socket and the listener kinds slinit cannot open are reported
// and left out, as is everything about the socket slinit does not do.

// sdSocketUnits are the socket units of the service: those its
// Sockets= named, in order, else foo.socket.
func sdSocketUnits(cfg *SystemdConfig) (names []string, explicit bool) {
	if len(cfg.socketUnits) > 0 {
		return cfg.socketUnits, true
	}
	return []string{cfg.svcName + ".socket"}, false
}

// sdSocketPullKeys are the [Unit] settings through which a service names
// a socket unit it needs started: systemd pulls the socket in with it,
// whatever its name.
var sdSocketPullKeys = map[string]bool{
	"Requires": true, "RequiresOverridable": true, "BindsTo": true, "BindTo": true, "Wants": true,
}

// noteSocketPulls records the socket units of a Requires=, BindsTo= or
// Wants= line, which applySystemdSockets reads when they say they are
// for this service (mariadb-extra.socket). After=, Before= and an
// [Install] Also= name a socket without starting it, and are not here; the
// first two and Wants= are in socketRefs, for dropSocketOnlyRefs.
func noteSocketPulls(cfg *SystemdConfig, key, val string) {
	if key == "After" || key == "Before" || key == "Wants" {
		for _, n := range strings.Fields(val) {
			if strings.HasSuffix(n, ".socket") && !slices.Contains(cfg.socketRefs, n) {
				cfg.socketRefs = append(cfg.socketRefs, n)
			}
			if base, ok := strings.CutSuffix(n, ".service"); ok {
				cfg.serviceRefs = append(cfg.serviceRefs, key+"="+base)
			}
		}
	}
	if !sdSocketPullKeys[key] {
		return
	}
	// An empty assignment resets nothing: dependencies cannot be reset in
	// systemd (systemd.unit(5), config_parse_unit_deps).
	for _, n := range strings.Fields(val) {
		if strings.HasSuffix(n, ".socket") && !strings.Contains(n, "@.") && !slices.Contains(cfg.socketPulls, n) {
			cfg.socketPulls = append(cfg.socketPulls, n)
		}
	}
}

// sdSocketIsFor reports whether the socket unit at path names this
// service in its Service=, drop-ins included: a socket of another name
// that does not say so belongs to its namesake.
func sdSocketIsFor(cfg *SystemdConfig, path, name string, unitDirs []string) bool {
	texts, _, _, err := readUnitAndDropins(cfg.sources, cfg.scope, path, unitDirs, name)
	if err != nil {
		return false
	}
	val := ""
	for _, t := range texts {
		for _, v := range unitValues(t, "Socket", "Service") {
			val = v // the last one counts; an empty one resets
		}
	}
	if val == "" {
		return false
	}
	prev := cfg.specUnit
	cfg.specUnit = name
	unit, _ := expandSpecifiers(cfg, "Service", val)
	cfg.specUnit = prev
	return unit == cfg.svcName+".service"
}

// noteSocketOwners records, for the socket units of a Requires= or
// BindsTo= line, the service their Service= names when it is neither their
// namesake nor this service. X.socket stands for the service X elsewhere
// (splitUnitRefs), and Requires=virtlogd-admin.socket, whose Service= is
// virtlogd.service, asked for a service virtlogd-admin that there is none
// of, which failed the load.
//
// Wants=, After= and Before= are not here: a socket that nothing starts is
// no reason to start its service, and systemd has a unit wait for the
// socket, not for the service, so that the two may name each other.
func noteSocketOwners(cfg *SystemdConfig, val string) {
	if !strings.Contains(val, ".socket") {
		return
	}
	dirs := append(slices.Clone(cfg.unitDirs), filepath.Dir(cfg.unitPath))
	for _, n := range strings.Fields(val) {
		base, ok := strings.CutSuffix(n, ".socket")
		if !ok {
			continue
		}
		if owner := socketOwnerOf(cfg, n, dirs); owner != "" && owner != cfg.svcName && owner != base {
			if cfg.socketOwner == nil {
				cfg.socketOwner = map[string]string{}
			}
			cfg.socketOwner[base] = owner
		}
	}
}

// socketOwnerOf is the service the socket unit n names in its Service=,
// or "" when it names none or cannot be read.
func socketOwnerOf(cfg *SystemdConfig, n string, dirs []string) string {
	cfg.sources.ownUnits(n, dirs)
	path := findOwnUnit(n, func(n string) string { return findUnitFile(n, dirs) })
	if path == "" {
		return ""
	}
	texts, _, _, err := readUnitAndDropins(cfg.sources, cfg.scope, path, cfg.unitDirs, n)
	if err != nil {
		return ""
	}
	owner := ""
	// The socket's own %n, %i, %p, not this service's.
	self := &SystemdConfig{svcName: strings.TrimSuffix(n, ".socket"), specUnit: n, scope: cfg.scope, live: cfg.live}
	for _, t := range texts {
		for _, v := range unitValues(t, "Socket", "Service") {
			u, _ := expandSpecifiers(self, "Service", v)
			if v == "" || strings.HasSuffix(u, ".service") { // else systemd ignores it
				owner = u
			}
		}
	}
	if owner == "" {
		return ""
	}
	if id, _, err := systemdUnitNames(dirs, owner); err == nil {
		owner = id
	}
	return strings.TrimSuffix(owner, ".service")
}

// dropSocketOnlyRefs leaves out of a converted file the ordering and
// Wants= references to a socket unit that is installed and has no service
// of its name (exists): systemd-journald.service has
// After=systemd-journald-dev-log.socket, a socket of its own, and
// multipathd.service Wants=systemd-udevd-kernel.socket, one of
// systemd-udevd.service. Each became a dependency on a service that
// nobody has, which slinit does not load. The loader, which reads the unit
// itself, leaves them out in dropMissingSystemdRefs; a Requires= goes to
// the owner in requireSocketOwners. A name with no unit at all stays: it
// can be a service of the system the file is for. A socket of the service
// of its own name (syslog.socket), or of one that is not there, may have a
// slinit description that is not known here: that is a warning. A service
// stays that the line names itself, beside the socket (After=x.service
// x.socket).
func dropSocketOnlyRefs(cfg *SystemdConfig, dirs []string, exists func(string) bool) []SystemdWarning {
	var warns []SystemdWarning
	for _, n := range cfg.socketRefs {
		base := strings.TrimSuffix(n, ".socket")
		var keys []string
		for _, l := range []struct {
			key, from string
			refs      *[]string
		}{{"after:", "After=", &cfg.after}, {"before:", "Before=", &cfg.before}, {"waits-for:", "Wants=", &cfg.waitsFor}, {"wants:", "Wants=", &cfg.wants}} {
			if !slices.Contains(*l.refs, base) || slices.Contains(cfg.serviceRefs, l.from+base) || l.key == "wants:" && (slices.Contains(cfg.stopFrom, base) || slices.Contains(cfg.partOf, base)) { // a Requires=
				continue
			}
			if path, masked := findOwnSocket(n, dirs); path == "" && !masked || exists(base) {
				break
			}
			*l.refs = slices.DeleteFunc(*l.refs, func(d string) bool { return d == base })
			keys = append(keys, l.key)
		}
		if len(keys) == 0 {
			continue
		}
		level, why := "WARN", fmt.Sprintf("there is no %s.service; if slinit has a service %s, name it", base, base)
		switch owner := socketOwnerOf(cfg, n, dirs); {
		case owner == cfg.svcName:
			level, why = "NOTE", "it is a socket of this service"
		case owner != "" && exists(owner):
			level, why = "NOTE", fmt.Sprintf("it is a socket of %s, which opens it; name %s if this service is to wait for it", owner, owner)
		}
		warns = append(warns, SystemdWarning{level, fmt.Sprintf("%s %s left out: %s", strings.Join(keys, " and "), n, why)})
	}
	return warns
}

// requireSocketOwners has depends, the services a unit requires, name the
// owner of a socket where the socket's namesake is no service (exists).
func requireSocketOwners(depends []string, owner map[string]string, exists func(string) bool) []string {
	var out []string
	for _, d := range depends {
		if o := owner[d]; o != "" && !exists(d) && exists(o) {
			d = o
		}
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// findUnitFile returns the first file named name in dirs (in priority
// order), or "".
func findUnitFile(name string, dirs []string) string {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// findOwnSocket is findOwnUnit for a socket unit. A mask (a symlink to
// /dev/null, an empty file) hides the units of its name in the directories
// after it, and an instance's hides the template: the socket stays closed.
func findOwnSocket(name string, dirs []string) (path string, masked bool) {
	path = findOwnUnit(name, func(n string) string {
		for _, d := range dirs {
			p := filepath.Join(d, n)
			st, err := os.Stat(p)
			if err != nil {
				continue
			}
			if masked = unitFileMasks(st); masked || st.Mode().IsRegular() {
				return p
			}
		}
		return ""
	})
	if masked {
		return "", true
	}
	return path, false
}

// applySystemdSockets maps the service's socket units onto its
// socket-* settings.
func applySystemdSockets(cfg *SystemdConfig, unitDirs []string) []SystemdWarning {
	dirs := append(append([]string(nil), unitDirs...), filepath.Dir(cfg.unitPath))
	names, explicit := sdSocketUnits(cfg)
	var warns []SystemdWarning
	// The sockets a Requires=, BindsTo= or Wants= line names that are
	// for this service, when the service has no Sockets= of its own that
	// settles it: only an existing unit that says Service= here counts.
	pulled := map[string]bool{}
	for _, n := range cfg.socketPulls {
		if slices.Contains(names, n) || n == cfg.svcName+".socket" {
			continue
		}
		cfg.sources.ownUnits(n, dirs)
		p, _ := findOwnSocket(n, dirs)
		if p != "" && sdSocketIsFor(cfg, p, n, unitDirs) {
			names = append(slices.Clone(names), n)
			pulled[n] = true
		}
	}
	var listens, fdnames, acceptNames []string
	named := false // a socket unit sets FileDescriptorName=
	var opts sdSocketOpts
	var read []sdReadSocket // the units with listeners, for sdNoteSharedOpts
	for _, name := range names {
		cfg.sources.ownUnits(name, dirs)
		path, masked := findOwnSocket(name, dirs)
		if masked {
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s is masked: the service is started without it", name)})
			continue
		}
		if path == "" {
			if explicit {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("Sockets=%s: no such socket unit — the service is started without it", name)})
			}
			continue
		}
		s, w := readSystemdSocket(cfg, path, name, unitDirs)
		warns = append(warns, w...)
		if s == nil {
			continue
		}
		cfg.socketsRead = append(cfg.socketsRead, name)
		if !explicit && !pulled[name] && cfg.svcType == "process" { // or it is not opened
			warns = append(warns, warnSocketNotEnabled(cfg, name, path, s, dirs)...)
		}
		if cfg.svcType == "process" {
			warns = append(warns, warnSocketGates(cfg, name, s)...)
		}
		// The loader may have a service of a socket's name that no unit
		// describes: a reference to one that Sockets= names stays there.
		if pulled[name] || !cfg.live && name != cfg.svcName+".socket" {
			warns = append(warns, cfg.dropSocketRef(name, dirs)...)
		}
		listens = append(listens, s.listens...)
		// systemd names every fd of a socket unit after the unit
		// unless FileDescriptorName= says otherwise: one name per
		// listener here, so two units keep their own names.
		fdname := s.fdname
		if fdname == "" {
			fdname = name
		}
		// An Accept=yes connection is called "connection" instead
		// (socket_fdname in src/core/socket.c).
		acceptName := s.fdname
		if acceptName == "" {
			acceptName = "connection"
		}
		named = named || s.fdname != ""
		for range s.listens {
			fdnames = append(fdnames, fdname)
			acceptNames = append(acceptNames, acceptName)
		}
		opts.merge(s.opts, name, &warns)
		read = append(read, sdReadSocket{name, s.opts, s.listens})
	}
	if len(listens) == 0 {
		return warns
	}
	warns = append(warns, sdNoteSharedOpts(read)...)
	device, w := sdBindToDevice(read)
	opts.device, warns = device, append(warns, w...)
	if cfg.svcType != "process" {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("the sockets of %s are not opened: slinit hands sockets to a "+
			"service of type = process, and Type=%s is type = %s here; the service starts without them",
			strings.Join(cfg.socketsRead, " "), cfg.unitType, cfg.svcType)})
	}
	for i, l := range listens {
		key := "socket-listen"
		if i > 0 {
			key = "socket-listen+"
		}
		cfg.mapped = append(cfg.mapped, kvPair{key, l})
	}
	// systemd's SocketMode= defaults to 0666, slinit's
	// socket-permissions to 0600: a socket unit that relies on the
	// default (cups.socket, polkit-agent-helper.socket) is for clients
	// that are not root, which 0600 would turn away.
	onFile := func(l string) bool { return service.SymlinkTarget(l) != "" }
	// An abstract socket has no mode or owner either, but what the unit
	// asks for it is what the loader's warning is about.
	owned := func(l string) bool { return onFile(l) || service.SocketListenAbstract(l) }
	mapPerListener(cfg, "socket-permissions", "0666", true, read, owned, func(o *sdSocketOpts) string { return o.mode })
	mapPerListener(cfg, "socket-uid", "-1", false, read, owned, func(o *sdSocketOpts) string { return o.uid })
	mapPerListener(cfg, "socket-gid", "-1", false, read, owned, func(o *sdSocketOpts) string { return o.gid })
	mapPerListener(cfg, "socket-directory-mode", "0755", false, read, onFile, func(o *sdSocketOpts) string { return o.dirMode })
	if opts.reusePort {
		cfg.setMapped("socket-reuseport", "yes")
	}
	if opts.protocol != "" {
		cfg.setMapped("socket-protocol", opts.protocol)
	}
	for _, key := range slices.Sorted(maps.Keys(sdSocketOptKeys)) {
		k := sdSocketOptKeys[key]
		if v := *k.field(&opts); sdSocketOptSet(key, v) || v == "off" {
			cfg.setMapped(k.setting, v)
		}
	}
	// systemd counts the nodes of each socket unit alone: the unit's
	// Symlinks= point at its own one Unix socket or FIFO, and it refuses
	// the unit when it has none or two. Where the service has other nodes,
	// from another unit, each link names its own (CutSocketSymlink).
	var links []string
	total := 0
	for _, l := range listens {
		if service.SymlinkTarget(l) != "" {
			total++
		}
	}
	for _, u := range read {
		if len(u.opts.symlinks) == 0 {
			continue
		}
		var own []string
		for _, l := range u.listens {
			if service.SymlinkTarget(l) != "" {
				own = append(own, service.SymlinkTarget(l))
			}
		}
		list := strings.Join(u.opts.symlinks, " ")
		switch {
		case len(own) != 1:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: Symlinks=%s left out: they need exactly one Unix socket or FIFO in the unit, not %d; systemd refuses such a unit",
				u.name, list, len(own))})
		case total != 1:
			for _, l := range u.opts.symlinks {
				links = append(links, l+"="+own[0])
			}
		default:
			links = append(links, u.opts.symlinks...)
		}
	}
	if len(links) > 0 {
		cfg.setMapped("socket-symlinks", strings.Join(links, " "))
	}
	if len(opts.setEnv) > 0 {
		if opts.accept {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("ExecStartPost=systemctl set-environment %s left out: with Accept=yes slinit-inetd opens the sockets, not slinit",
				strings.Join(opts.setEnv, " "))})
		} else {
			cfg.setMapped("socket-set-environment", strings.Join(opts.setEnv, " "))
		}
	}
	if cfg.svcType == "process" { // or no socket is opened
		for _, setting := range slices.Sorted(maps.Keys(opts.hooks)) {
			cfg.setMapped(setting, opts.hooks[setting])
		}
	}
	if opts.accept {
		cfg.setMapped("socket-accept", "yes")
		if cfg.acceptFDs != "" {
			cfg.setMapped("socket-accept-fds", cfg.acceptFDs)
		}
		// The caps apply to slinit-inetd's accept loop; without
		// Accept=yes they mean nothing to systemd either.
		if opts.maxConn != "" {
			cfg.setMapped("socket-max-connections", opts.maxConn)
		}
		if opts.maxPerSource != "" && opts.maxPerSource != "0" {
			cfg.setMapped("socket-max-connections-per-source", opts.maxPerSource)
		}
		// slinit-inetd names an instance's connection after its
		// listener under socket-accept-fds = listen-fds, "connection"
		// when it has no name, so only a FileDescriptorName= needs
		// writing; on stdio the connection has no name to pass.
		if named && cfg.acceptFDs == "listen-fds" {
			mapFDNames(cfg, acceptNames)
		}
	} else {
		mapFDNames(cfg, fdnames)
	}
	return warns
}

// dropSocketRef leaves out the dependency that Requires=name.socket made
// on a service of that name: the socket is read as this service's own,
// so there is no such service to depend on.
func (cfg *SystemdConfig) dropSocketRef(name string, dirs []string) []SystemdWarning {
	base := strings.TrimSuffix(name, ".socket")
	if findOwnUnit(base+".service", func(n string) string { return findUnitFile(n, dirs) }) != "" {
		return nil
	}
	n := 0
	for _, l := range []*[]string{&cfg.depends, &cfg.waitsFor, &cfg.wants, &cfg.after, &cfg.before} {
		before := len(*l)
		*l = slices.DeleteFunc(*l, func(d string) bool { return d == base })
		n += before - len(*l)
	}
	if n == 0 {
		return nil
	}
	return []SystemdWarning{{"NOTE", fmt.Sprintf("%s is read as a socket of this service (its Service=), so the reference to it is no dependency on a service %s", name, base)}}
}

// sdReadSocket is a socket unit read for the service and its settings.
type sdReadSocket struct {
	name    string
	opts    sdSocketOpts
	listens []string
}

// sdNoteSharedOpts notes each per-listener option that one of several
// socket units sets and another does not: slinit has one set of socket
// options per service, so it reaches the other unit's listeners too
// (systemd-udevd-kernel.socket's ReceiveBuffer= on the control socket).
func sdNoteSharedOpts(units []sdReadSocket) []SystemdWarning {
	if len(units) < 2 {
		return nil
	}
	var notes []SystemdWarning
	for _, key := range slices.Sorted(maps.Keys(sdSocketOptKeys)) {
		if key == "BindToDevice" {
			continue // sdBindToDevice
		}
		k := sdSocketOptKeys[key]
		var without []string
		for _, u := range units {
			if !sdSocketOptSet(key, *k.field(&u.opts)) {
				without = append(without, u.name)
			}
		}
		if len(without) == 0 || len(without) == len(units) {
			continue
		}
		for _, u := range units {
			if v := *k.field(&u.opts); sdSocketOptSet(key, v) {
				notes = append(notes, SystemdWarning{"NOTE", fmt.Sprintf(
					"%s: %s=%s applies to every listener of the service, also those of %s, which do not set it: slinit has one set of socket options per service",
					u.name, key, v, strings.Join(without, " "))})
				break
			}
		}
	}
	return notes
}

// sdBindToDevice is the interface the service's TCP and UDP listeners are
// bound to, the only ones BindToDevice= matters to. slinit has one for all
// of them, so where the socket units do not agree none is written: a port
// left on every interface, with a warning, as before 4.25.0, rather than
// one moved to an interface its unit does not name.
func sdBindToDevice(units []sdReadSocket) (string, []SystemdWarning) {
	var inet []sdReadSocket
	for _, u := range units {
		if slices.ContainsFunc(u.listens, func(l string) bool {
			proto, _, _ := strings.Cut(l, ":")
			return slices.Contains([]string{"tcp", "tcp4", "tcp6", "udp", "udp4", "udp6"}, proto)
		}) {
			inet = append(inet, u)
		}
	}
	if len(inet) == 0 {
		return "", nil
	}
	device := inet[0].opts.device
	if !slices.ContainsFunc(inet, func(u sdReadSocket) bool { return u.opts.device != device }) {
		return device, nil
	}
	var warns []SystemdWarning
	for _, u := range inet {
		if u.opts.device != "" {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: BindToDevice=%s not carried: slinit binds all the network "+
				"listeners of a service to one interface, and its socket units do not name the same; the port is open on every interface",
				u.name, u.opts.device)})
		}
	}
	return "", warns
}

// mapPerListener writes a setting each socket unit has for its own
// listeners: one value when all the listeners it matters to have the same,
// else one per socket-listen, in order. def is the value of a unit without
// the setting; always writes it out, and otherwise nothing is written when no
// unit sets it.
func mapPerListener(cfg *SystemdConfig, setting, def string, always bool, units []sdReadSocket, matters func(string) bool, field func(*sdSocketOpts) string) {
	var vals, all []string // of the listeners it matters to, and of all
	set, setAny := always, false
	for i := range units {
		v := field(&units[i].opts)
		given := v != ""
		if !given {
			v = def
		}
		setAny = setAny || given
		for _, l := range units[i].listens {
			all = append(all, v)
			if matters(l) {
				vals = append(vals, v)
				set = set || given
			}
		}
	}
	if len(vals) == 0 {
		vals, set = all[:1], set || setAny
	}
	if !set {
		return
	}
	if len(slices.Compact(slices.Clone(vals))) == 1 {
		cfg.setMapped(setting, vals[0])
		return
	}
	for i, v := range all {
		key := setting
		if i > 0 {
			key += "+"
		}
		cfg.mapped = append(cfg.mapped, kvPair{key, v})
	}
}

// mapFDNames writes the listeners' names as socket-fdname: one value
// when every listener has the same name, else one per socket-listen.
func mapFDNames(cfg *SystemdConfig, names []string) {
	same := true
	for _, n := range names[1:] {
		same = same && n == names[0]
	}
	if same {
		cfg.setMapped("socket-fdname", names[0])
		return
	}
	for i, n := range names {
		key := "socket-fdname"
		if i > 0 {
			key = "socket-fdname+"
		}
		cfg.mapped = append(cfg.mapped, kvPair{key, n})
	}
}

// SystemdAcceptTemplate returns foo@.service when foo.socket in dirs has
// Accept=yes and the template exists beside it: what systemd starts per
// connection on that socket, and what loading the name foo means when
// there is no foo.service. An error is one that says nothing about whether
// there is such a pair (unitReadFails): foo is then not "not found".
func SystemdAcceptTemplate(scope *ManagerScope, dirs []string, name string) (string, bool, error) {
	// The first entry of each in priority order, as systemd takes it: a
	// mask (a symlink to /dev/null, an empty file) in /etc hides the
	// copy in /usr/lib rather than being stepped over.
	sock := firstUnitEntry(name+".socket", dirs)
	tmpl := firstUnitEntry(name+"@.service", dirs)
	if sock == "" || tmpl == "" || systemdUnitMasked(sock) || systemdUnitMasked(tmpl) {
		return "", false, nil
	}
	// Accept= as the socket unit and its drop-ins leave it.
	accept := false
	texts, _, _, err := readUnitAndDropins(nil, scope, sock, dirs, name+".socket")
	if err != nil {
		if unitReadFails(err) {
			return "", false, fmt.Errorf("%s.socket: %w", name, err)
		}
		return "", false, nil
	}
	for _, text := range texts {
		section := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				section = m[1]
				continue
			}
			if m := kvRe().FindStringSubmatch(line); m != nil && section == "Socket" && m[1] == "Accept" {
				setBool(&accept, name, m[1], trimQuotes(strings.TrimSpace(m[2])))
			}
		}
	}
	return tmpl, accept, nil
}

// SocketAccept reports whether the converted service has socket-accept:
// a template read for its socket's Accept=yes has it only when that
// socket has a listener slinit can open.
func (cfg *SystemdConfig) SocketAccept() bool {
	v, ok := cfg.hasMapped("socket-accept")
	return ok && v == "yes"
}

// firstUnitEntry returns the first name in dirs that exists at all, a
// symlink to /dev/null included, or "".
func firstUnitEntry(name string, dirs []string) string {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if _, err := os.Lstat(p); err == nil {
			return p
		}
	}
	return ""
}

// sdSocketOpts are the [Socket] settings of a socket unit. mode, uid, gid and
// dirMode stay its own listeners'; the others apply to every listener of the
// service.
type sdSocketOpts struct {
	mode, uid, gid string
	dirMode        string
	reusePort      bool
	accept         bool
	protocol       string
	// The per-listener options with a socket-* form, as the values of
	// those settings ("" = not set).
	passCred, passSec, passPktInfo, keepAlive string
	rcvbuf, sndbuf, backlog                   string
	priority, timestamping                    string
	device                                    string // BindToDevice=
	freeBind, transparent, broadcast, noDelay string
	passPIDFD, acceptFDs                      string // acceptFDs: "no" or ""
	keepAliveTime, keepAliveIntvl             string
	keepAliveProbes, deferAccept              string
	ipTOS, ipTTL, mark, congestion, pipeSize  string
	symlinks                                  []string          // Symlinks=, from every unit
	maxConn, maxPerSource                     string            // for Accept=yes only
	setEnv                                    []string          // ExecStartPost=systemctl set-environment, from every unit
	hooks                                     map[string]string // the unit's Exec lines, by setting (sdSocketHooks)
}

// sdSocketOptKeys maps the [Socket] settings that become a per-listener
// socket option to that option, and says where their value is kept.
var sdSocketOptKeys = map[string]struct {
	setting string
	field   func(*sdSocketOpts) *string
}{
	"PassCredentials":       {"socket-pass-credentials", func(o *sdSocketOpts) *string { return &o.passCred }},
	"PassSecurity":          {"socket-pass-security", func(o *sdSocketOpts) *string { return &o.passSec }},
	"PassPacketInfo":        {"socket-pass-packet-info", func(o *sdSocketOpts) *string { return &o.passPktInfo }},
	"KeepAlive":             {"socket-keepalive", func(o *sdSocketOpts) *string { return &o.keepAlive }},
	"ReceiveBuffer":         {"socket-receive-buffer", func(o *sdSocketOpts) *string { return &o.rcvbuf }},
	"SendBuffer":            {"socket-send-buffer", func(o *sdSocketOpts) *string { return &o.sndbuf }},
	"Backlog":               {"socket-backlog", func(o *sdSocketOpts) *string { return &o.backlog }},
	"Priority":              {"socket-priority", func(o *sdSocketOpts) *string { return &o.priority }},
	"Timestamping":          {"socket-timestamping", func(o *sdSocketOpts) *string { return &o.timestamping }},
	"BindToDevice":          {"socket-bind-to-device", func(o *sdSocketOpts) *string { return &o.device }},
	"FreeBind":              {"socket-free-bind", func(o *sdSocketOpts) *string { return &o.freeBind }},
	"Transparent":           {"socket-transparent", func(o *sdSocketOpts) *string { return &o.transparent }},
	"Broadcast":             {"socket-broadcast", func(o *sdSocketOpts) *string { return &o.broadcast }},
	"NoDelay":               {"socket-no-delay", func(o *sdSocketOpts) *string { return &o.noDelay }},
	"PassPIDFD":             {"socket-pass-pidfd", func(o *sdSocketOpts) *string { return &o.passPIDFD }},
	"AcceptFileDescriptors": {"socket-accept-file-descriptors", func(o *sdSocketOpts) *string { return &o.acceptFDs }},
	"KeepAliveTimeSec":      {"socket-keepalive-time", func(o *sdSocketOpts) *string { return &o.keepAliveTime }},
	"KeepAliveIntervalSec":  {"socket-keepalive-interval", func(o *sdSocketOpts) *string { return &o.keepAliveIntvl }},
	"KeepAliveProbes":       {"socket-keepalive-probes", func(o *sdSocketOpts) *string { return &o.keepAliveProbes }},
	"DeferAcceptSec":        {"socket-defer-accept", func(o *sdSocketOpts) *string { return &o.deferAccept }},
	"IPTOS":                 {"socket-ip-tos", func(o *sdSocketOpts) *string { return &o.ipTOS }},
	"IPTTL":                 {"socket-ip-ttl", func(o *sdSocketOpts) *string { return &o.ipTTL }},
	"Mark":                  {"socket-mark", func(o *sdSocketOpts) *string { return &o.mark }},
	"TCPCongestion":         {"socket-tcp-congestion", func(o *sdSocketOpts) *string { return &o.congestion }},
	"PipeSize":              {"socket-pipe-size", func(o *sdSocketOpts) *string { return &o.pipeSize }},
}

// sdSocketOptSet reports whether v, a value of the option key, asks for
// something other than the default: every boolean but AcceptFileDescriptors=
// is off by default.
func sdSocketOptSet(key, v string) bool {
	return v != "" && v != "off" && (v != "no" || key == "AcceptFileDescriptors")
}

// sdSocketOptValue checks a per-listener setting's value against the
// socket-* option it becomes and returns the value to write, so a
// converted service never fails to load over one: what slinit would
// refuse is left out with a warning instead.
func sdSocketOptValue(key, val string) (string, error) {
	switch key {
	case "ReceiveBuffer", "SendBuffer":
		n, err := parseByteSize(val)
		if err != nil || n > math.MaxInt32 {
			return "", fmt.Errorf("not a size slinit takes (bytes, or K, M, G with base 1024; at most %d)", math.MaxInt32)
		}
		return strconv.FormatInt(n, 10), nil
	case "Backlog":
		n, err := strconv.ParseUint(val, 10, 31)
		if err != nil || n == 0 {
			return "", fmt.Errorf("not a backlog slinit takes (1 to %d)", math.MaxInt32)
		}
		return val, nil
	case "DirectoryMode":
		m, err := strconv.ParseUint(val, 8, 32)
		if err != nil || m == 0 || m > 0o777 {
			return "", fmt.Errorf("not a mode slinit takes (octal, 001 to 777)")
		}
		return fmt.Sprintf("%04o", m), nil
	case "Priority":
		n, err := strconv.ParseUint(val, 10, 31)
		if err != nil {
			return "", fmt.Errorf("not a priority slinit takes (0 to %d)", math.MaxInt32)
		}
		return strconv.FormatUint(n, 10), nil
	case "KeepAliveTimeSec", "KeepAliveIntervalSec", "DeferAcceptSec":
		// The kernel counts them in seconds; what is less than one is 0
		// to systemd, and the option left alone.
		us, ok := sdTimespanUsec(val)
		if !ok || us/1_000_000 > 32767 {
			return "", fmt.Errorf("not a time slinit takes (at most 32767 s)")
		}
		if us < 1_000_000 {
			return "", nil
		}
		return strconv.FormatUint(us/1_000_000, 10), nil
	case "KeepAliveProbes":
		n, ok := service.SystemdAtou(val)
		if !ok || n > 127 {
			return "", fmt.Errorf("not a count the kernel takes (1 to 127)")
		}
		if n == 0 {
			return "", nil
		}
		return strconv.FormatUint(uint64(n), 10), nil
	case "IPTOS":
		n, err := parseIPTOS(val)
		if err != nil {
			return "", err
		}
		return strconv.Itoa(n), nil
	case "IPTTL", "Mark":
		n, ok := service.SystemdAtou(val)
		if !ok || key == "IPTTL" && (n < 1 || n > 255) || n > math.MaxInt32 {
			return "", fmt.Errorf("not a number the kernel takes")
		}
		return strconv.FormatUint(uint64(n), 10), nil
	case "TCPCongestion":
		if !validCongestionName(val) {
			return "", fmt.Errorf("not the name of an algorithm")
		}
		return val, nil
	case "PipeSize":
		n, err := parseByteSize(val)
		if err != nil || n > math.MaxInt32 {
			return "", fmt.Errorf("not a size slinit takes (bytes, or K, M, G with base 1024; at most %d)", math.MaxInt32)
		}
		return strconv.FormatInt(n, 10), nil
	case "AcceptFileDescriptors":
		b, err := systemdBool(val)
		if err != nil {
			return "", fmt.Errorf("not a boolean")
		}
		if b {
			return "", nil // the default
		}
		return "no", nil
	case "Timestamping":
		switch val {
		case "off", "us", "ns":
			return val, nil
		case "usec", "µs", "μs": // the micro sign and the Greek letter
			return "us", nil
		case "nsec":
			return "ns", nil
		}
		// Also a boolean, as socket_timestamping_from_string_harder.
		if b, err := systemdBool(val); err == nil {
			if b {
				return "ns", nil
			}
			return "off", nil
		}
		return "", fmt.Errorf("not off, us or ns")
	default:
		// systemd's parse_boolean.
		switch strings.ToLower(val) {
		case "1", "yes", "y", "true", "t", "on":
			return "yes", nil
		case "0", "no", "n", "false", "f", "off":
			return "no", nil
		}
		return "", fmt.Errorf("not a boolean")
	}
}

// merge folds the settings of another socket unit of the same service
// in; slinit has one set for all its listeners, so two units that
// disagree keep the first one's, with a warning.
func (o *sdSocketOpts) merge(n sdSocketOpts, unit string, warns *[]SystemdWarning) {
	pick := func(what string, cur *string, v string) {
		switch {
		case v == "" || v == *cur:
		case *cur == "":
			*cur = v
		default:
			*warns = append(*warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s %s differs from an earlier socket unit's %s, which slinit applies to every listener", unit, what, v, *cur)})
		}
	}
	pick("SocketProtocol", &o.protocol, n.protocol)
	pick("MaxConnections", &o.maxConn, n.maxConn)
	pick("MaxConnectionsPerSource", &o.maxPerSource, n.maxPerSource)
	for _, key := range slices.Sorted(maps.Keys(sdSocketOptKeys)) {
		if key == "BindToDevice" {
			continue // sdBindToDevice
		}
		k := sdSocketOptKeys[key]
		pick(key, k.field(o), *k.field(&n))
	}
	o.reusePort = o.reusePort || n.reusePort
	o.symlinks = append(o.symlinks, n.symlinks...)
	o.setEnv = append(o.setEnv, n.setEnv...)
	o.accept = o.accept || n.accept
	for _, setting := range slices.Sorted(maps.Keys(n.hooks)) {
		// Each unit's commands follow on its own sockets, which one shell
		// for both could not tell apart.
		if _, taken := o.hooks[setting]; taken {
			*warns = append(*warns, SystemdWarning{"WARN", fmt.Sprintf("%s: its commands for %s are not run: an earlier socket unit of the service has some, and slinit takes one", unit, setting)})
			continue
		}
		if o.hooks == nil {
			o.hooks = map[string]string{}
		}
		o.hooks[setting] = n.hooks[setting]
	}
}

type sdSocket struct {
	listens []string
	opts    sdSocketOpts
	fdname  string // FileDescriptorName=, "" for the unit's name
	install bool   // [Install] has a WantedBy=, RequiredBy= or UpheldBy=

	conds [][2]string // [Unit] Condition*= and Assert*=, an empty one applied
	needs [][2]string // [Unit] Requires=, BindsTo=, Requisite= and Wants= lines
}

// warnSocketGates says what of the [Unit] section of the socket unit name is
// not carried: systemd opens the sockets only if the unit's own conditions
// hold and what it requires has started, and slinit opens them as part of the
// service's start. What the service's own unit says too is not lost.
func warnSocketGates(cfg *SystemdConfig, name string, s *sdSocket) []SystemdWarning {
	var warns []SystemdWarning
	// Read as the service's would be, to compare: the plain ones each by
	// itself, the triggering (|) ones, of which one must hold, together.
	var alone, triggering [][2]string
	for _, c := range s.conds {
		if strings.HasPrefix(strings.TrimSpace(trimQuotes(c[1])), "|") {
			triggering = append(triggering, c)
		} else {
			alone = append(alone, c)
		}
	}
	var lost []string
	check := func(conds [][2]string) {
		as := &SystemdConfig{svcName: cfg.svcName, specUnit: name, scope: cfg.scope, live: cfg.live, unitPath: cfg.unitPath}
		var lines []string
		var said []SystemdWarning
		for _, c := range conds {
			w := applyUnitKey(as, c[0], c[1])
			if len(w) > 0 && strings.HasSuffix(w[0].Msg, sdPathNotAbsolute) {
				warns = append(warns, SystemdWarning{w[0].Level, name + ": " + strings.TrimPrefix(w[0].Msg, "[Unit] ")})
				continue
			}
			said = append(said, w...)
			lines = append(lines, c[0]+"="+c[1])
		}
		said = append(said, sdFinishTriggers(as)...)
		// A check that is not there and not complained of always holds.
		unchecked := len(as.errs) > 0 || slices.ContainsFunc(said, func(w SystemdWarning) bool { return w.Level == "WARN" })
		if unchecked || slices.ContainsFunc(as.conditions, func(c condDir) bool { return !slices.Contains(cfg.conditions, c) }) {
			lost = append(lost, lines...)
		}
	}
	for _, c := range alone {
		check([][2]string{c})
	}
	if len(triggering) > 0 {
		check(triggering)
	}
	if len(lost) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s not carried: systemd opens the sockets of this unit only if it holds; "+
			"slinit opens them whenever the service starts. If the service has no use without them, put it in the service's unit too",
			name, strings.Join(lost, " and "))})
	}
	prevSpec := cfg.specUnit
	cfg.specUnit = name // %i is the socket unit's
	defer func() { cfg.specUnit = prevSpec }()
	for _, n := range s.needs {
		val, _ := expandUnitRefs(cfg, n[0], n[1])
		deps, _, _ := splitUnitRefs(val, cfg.svcName)
		deps = slices.DeleteFunc(deps, func(d string) bool {
			return slices.Contains(cfg.depends, d) || slices.Contains(cfg.waitsFor, d) || slices.Contains(cfg.wants, d) ||
				slices.Contains(cfg.stopFrom, d) || slices.Contains(cfg.conditions, condDir{"assert-service-started", d})
		})
		if len(deps) == 0 {
			continue
		}
		level := "WARN"
		if n[0] == "Wants" {
			level = "NOTE"
		}
		warns = append(warns, SystemdWarning{level, fmt.Sprintf("%s: %s=%s not carried: slinit opens the sockets as part of the service's start, "+
			"which does not start %s; put the line in the service's unit too, with After=", name, n[0], n[1], strings.Join(deps, " or "))})
	}
	return warns
}

// warnSocketNotEnabled says that slinit opens a socket of the service's
// name which systemd may leave alone: the unit is one to enable
// (systemctl enable), and nothing that does was found. mariadb.socket,
// shipped so, listens on TCP port 3306 of every address.
func warnSocketNotEnabled(cfg *SystemdConfig, name, path string, s *sdSocket, dirs []string) []SystemdWarning {
	if !s.install || len(s.listens) == 0 || slices.Contains(cfg.socketPulls, name) ||
		slices.Contains(cfg.installAlso, name) || unitEnabled(name, path, dirs) {
		return nil
	}
	var far []string
	for _, l := range s.listens {
		if listensBeyondHost(l) {
			far = append(far, l)
		}
	}
	msg := "nothing found that enables " + name + "; systemd may not open it, slinit does, as it is the service's own"
	if len(far) > 0 {
		msg += ", with " + strings.Join(far, " ") + ", which other hosts can reach"
	}
	dir := "/etc/systemd/system"
	if cfg.scope.IsUser() {
		dir = "~/.config/systemd/user"
	}
	return []SystemdWarning{{"WARN", msg + fmt.Sprintf("; mask it (ln -s /dev/null %s/%s) if the service should not have it", dir, name)}}
}

// unitEnabled reports whether a .wants, .requires or .upholds directory of
// dirs has a link for the unit name, read from path, by that name or by an
// alias. A link to /dev/null masks the one of its name in a later directory.
func unitEnabled(name, path string, dirs []string) bool {
	unit, _ := os.Stat(path)
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir) // most often there is none
		for _, e := range entries {
			if !slices.Contains([]string{".wants", ".requires", ".upholds"}, filepath.Ext(e.Name())) {
				continue
			}
			links, _ := os.ReadDir(filepath.Join(dir, e.Name()))
			for _, l := range links {
				key, p := e.Name()+"/"+l.Name(), filepath.Join(dir, e.Name(), l.Name())
				if filepath.Ext(l.Name()) != ".socket" || seen[key] {
					continue
				}
				seen[key] = true
				if systemdUnitMasked(p) {
					continue
				}
				if l.Name() == name {
					return true
				}
				// The instances of a template are one file, and not each
				// other's alias.
				if st, err := os.Stat(p); err == nil && unit != nil && os.SameFile(st, unit) && !strings.Contains(name, "@") {
					return true
				}
			}
		}
	}
	return false
}

// listensBeyondHost reports whether the socket-listen value l is a TCP or
// UDP address that is not a loopback one.
func listensBeyondHost(l string) bool {
	proto, addr, _ := strings.Cut(l, ":")
	if !slices.Contains([]string{"tcp", "tcp4", "tcp6", "udp", "udp4", "udp6"}, proto) {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return true
	}
	ip := net.ParseIP(host)
	return host != "localhost" && (ip == nil || !ip.IsLoopback())
}

// sdSocketIgnored are [Socket] settings left out without a word, as they
// act only through one that is reported itself: DeferTriggerMaxSec= on DeferTrigger=, MessageQueue*= on
// ListenMessageQueue=.
var sdSocketIgnored = map[string]bool{
	"DeferTriggerMaxSec":      true,
	"MessageQueueMaxMessages": true, "MessageQueueMessageSize": true,
}

// sdSocketLimits are systemd's rate limits of a socket unit, in the order
// they are reported in.
var sdSocketLimits = []string{"TriggerLimitIntervalSec", "TriggerLimitBurst", "PollLimitIntervalSec", "PollLimitBurst"}

// sdSocketLimitNotes reports the rate limits set to another value than
// systemd's default (socket_add_extras in src/core/socket.c); vals has the
// last assignment of each.
func sdSocketLimitNotes(name string, vals map[string]string, accept bool) []SystemdWarning {
	var warns []SystemdWarning
	var set []string
	for _, key := range sdSocketLimits {
		val := vals[key]
		if val == "" {
			continue
		}
		if strings.HasSuffix(key, "IntervalSec") {
			us, ok := sdTimespanUsec(val)
			if !ok {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no time span; ignored", name, key, val)})
				continue
			}
			if us == 2_000_000 {
				continue
			}
		} else {
			n, err := strconv.ParseUint(val, 10, 32)
			if err != nil {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s is no number; ignored", name, key, val)})
				continue
			}
			def := uint64(20)
			if key == "PollLimitBurst" {
				def = 15
			}
			if accept {
				def *= 10
			}
			if n == def {
				continue
			}
		}
		set = append(set, key+"="+val)
	}
	if len(set) == 0 {
		return warns
	}
	why := "the service is started with its sockets, so no client triggers it; with socket-activation = on-demand " +
		"slinit's own limit applies, 20 launches in 2 s"
	if accept {
		why = "slinit-inetd limits the connections open at a time (socket-max-connections), not how fast they come"
	}
	return append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: %s not carried: %s", name, strings.Join(set, " "), why)})
}

// readSystemdSocket reads one socket unit and its drop-ins. It returns
// nil when the unit is for another service or cannot apply here.
func readSystemdSocket(cfg *SystemdConfig, path, name string, unitDirs []string) (*sdSocket, []SystemdWarning) {
	s := &sdSocket{}
	// In a socket unit %n is the socket unit's own name, not the
	// service's (systemd's unit_name_printf on that unit).
	prevSpec := cfg.specUnit
	cfg.specUnit = name
	defer func() { cfg.specUnit = prevSpec }()
	texts, _, warns, err := readUnitAndDropins(cfg.sources, cfg.scope, path, unitDirs, name)
	if err != nil {
		if unitReadFails(err) {
			cfg.errs = append(cfg.errs, fmt.Sprintf("%s: %v", name, err))
		}
		return nil, []SystemdWarning{{"WARN", fmt.Sprintf("%s: %v — the service is started without it", name, err)}}
	}
	refused := "" // the assignment for which systemd fails the socket unit
	accept, writable := false, false
	v6only := false // BindIPv6Only=ipv6-only
	flush, removeOnStop := false, false
	limits := map[string]string{}  // sdSocketLimits
	hooks := map[string][]string{} // the lines of sdSocketHookKeys
	var confined []string          // what is set of the commands' own user, sandbox and limits
	hookTimeout := ""
	installs := map[string]bool{} // [Install]'s
	for _, text := range texts {
		section := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				section = m[1]
				continue
			}
			m := kvRe().FindStringSubmatch(line)
			if m == nil {
				continue
			}
			key, val := m[1], strings.TrimSpace(trimQuotes(strings.TrimSpace(m[2])))
			if section == "Unit" && key == "OnFailure" && val != "" {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: OnFailure=%s not carried: slinit opens the socket as part of "+
					"the service's start (set on-failure on the service)", name, val)})
			}
			if section == "Install" && (key == "WantedBy" || key == "RequiredBy" || key == "UpheldBy") {
				installs[key] = val != "" // an empty one resets it
				s.install = installs["WantedBy"] || installs["RequiredBy"] || installs["UpheldBy"]
			}
			if section == "Unit" && !quotedEmpty(strings.TrimSpace(m[2])) {
				switch {
				case strings.HasPrefix(key, "Condition") || strings.HasPrefix(key, "Assert"):
					s.conds = addUnitCondition(s.conds, key, strings.TrimSpace(m[2]))
				case slices.Contains([]string{"Requires", "BindsTo", "Requisite", "Wants"}, key) && val != "":
					s.needs = append(s.needs, [2]string{key, val})
				}
			}
			if section != "Socket" {
				continue
			}
			if raw := strings.TrimSpace(m[2]); quotedEmpty(raw) && !strings.HasPrefix(key, "Exec") {
				if key == "SocketUser" || key == "SocketGroup" {
					refused = key + "=" + raw // -ENOEXEC, as for User=
					continue
				}
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s ignored, as systemd ignores it", name, key, raw)})
				continue
			}
			switch key {
			case "ListenStream", "ListenDatagram", "ListenSequentialPacket", "ListenFIFO", "ListenNetlink", "ListenSpecial":
				if val == "" {
					s.listens = nil // an empty assignment resets the list
					continue
				}
				// systemd expands specifiers in Listen*= values
				// (%t/foo.sock, %n.sock), as in every path setting.
				ev, w := expandSpecifiers(cfg, key, val)
				warns = append(warns, w...)
				l, err := sdListenSpec(key, ev)
				if err != nil {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s left out: %v", name, key, val, err)})
					continue
				}
				s.listens = append(s.listens, l)
			case "ListenMessageQueue", "ListenUSBFunction":
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s left out: slinit opens only stream, datagram, sequenced-packet and netlink sockets, FIFOs and special files", name, key, val)})
			case "Writable":
				// Read-write for this unit's ListenSpecial=, wherever
				// in the unit it is set (applied below).
				warns = append(warns, setBool(&writable, name, key, val)...)
			case "Accept":
				warns = append(warns, setBool(&accept, name, key, val)...)
			case "Service":
				other, w := cfg.triggersOther(name, key, val)
				if other != "" {
					return nil, []SystemdWarning{{"NOTE", fmt.Sprintf("%s is for %s, not this service: not read", name, other)}}
				}
				warns = append(warns, w...)
			case "SocketMode":
				if val == "" {
					s.opts.mode = "" // an empty assignment is the default again
					continue
				}
				if m, err := strconv.ParseUint(val, 8, 32); err != nil || m > 0o7777 {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: SocketMode=%s is no octal mode — ignored, as systemd does", name, val)})
					continue
				}
				s.opts.mode = val
			case "SocketUser", "SocketGroup":
				if val == "" {
					if key == "SocketUser" {
						s.opts.uid = ""
					} else {
						s.opts.gid = ""
					}
					continue
				}
				id, err := sdLookupID(key, val)
				if err != nil {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s ignored: %v; the socket keeps slinit's ownership", name, key, val, err)})
					continue
				}
				if key == "SocketUser" {
					s.opts.uid = id
				} else {
					s.opts.gid = id
				}
				if id != val {
					// A converted file carries the number: right on this
					// host, worth checking on another.
					warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: %s=%s is %s on this host", name, key, val, id)})
				}
			case "ReusePort":
				warns = append(warns, setBool(&s.opts.reusePort, name, key, val)...)
			case "BindIPv6Only":
				switch val {
				case "default", "both":
					v6only = false
				case "ipv6-only":
					v6only = true
				default:
					// Also a boolean, as socket_address_bind_ipv6_only_or_bool_from_string.
					b, err := systemdBool(val)
					if err != nil {
						warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: BindIPv6Only=%s is none of default, both and ipv6-only — ignored, as systemd does", name, val)})
						continue
					}
					v6only = b
				}
			case "SocketProtocol":
				switch val {
				case "mptcp", "mptcp-auto":
					s.opts.protocol = val
				default:
					warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: SocketProtocol=%s has no slinit equivalent (mptcp and mptcp-auto do)", name, val)})
				}
			case "PassCredentials", "PassSecurity", "PassPacketInfo", "KeepAlive",
				"ReceiveBuffer", "SendBuffer", "Backlog", "DirectoryMode", "Priority", "Timestamping",
				"FreeBind", "Transparent", "Broadcast", "NoDelay", "PassPIDFD", "AcceptFileDescriptors",
				"KeepAliveTimeSec", "KeepAliveIntervalSec", "KeepAliveProbes", "DeferAcceptSec",
				"IPTOS", "IPTTL", "Mark", "TCPCongestion", "PipeSize":
				f := &s.opts.dirMode
				if k, ok := sdSocketOptKeys[key]; ok {
					f = k.field(&s.opts)
				}
				if val == "" {
					*f = "" // an empty assignment is the default again
					continue
				}
				v, err := sdSocketOptValue(key, val)
				if err != nil {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s left out: %v", name, key, val, err)})
					continue
				}
				*f = v
				if m, err := strconv.ParseUint(v, 8, 32); key == "DirectoryMode" && err == nil && m&0o022 != 0 {
					warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: DirectoryMode=%s: slinit makes the directories under its umask "+
						"(0022 unless slinit --umask says otherwise), which takes the write permission of group and others away", name, val)})
				}
			case "MaxConnections", "MaxConnectionsPerSource":
				f := &s.opts.maxConn
				least := uint64(1)
				if key == "MaxConnectionsPerSource" {
					f, least = &s.opts.maxPerSource, 0
				}
				if val == "" {
					*f = ""
					continue
				}
				n, err := strconv.ParseUint(val, 10, 31)
				if err != nil || n < least {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s left out: want a number from %d to %d", name, key, val, least, math.MaxInt32)})
					continue
				}
				*f = strconv.FormatUint(n, 10)
			case "Symlinks":
				if val == "" {
					s.opts.symlinks = nil // an empty assignment resets the list
					continue
				}
				v, w := expandSpecifiers(cfg, key, val)
				warns = append(warns, w...)
				for _, l := range strings.Fields(v) {
					if !filepath.IsAbs(l) {
						warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: Symlinks=%s left out: not an absolute path", name, l)})
						continue
					}
					if l = filepath.Clean(l); strings.Contains(l, "=/") {
						// socket-symlinks would take the rest for the socket.
						warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: Symlinks=%s left out: slinit has no way to write a link with \"=/\" in its path", name, l)})
						continue
					}
					s.opts.symlinks = append(s.opts.symlinks, l)
				}
			case "FileDescriptorName":
				if val == "" {
					s.fdname = "" // back to the unit's name
					continue
				}
				v, w := expandSpecifiers(cfg, key, val)
				warns = append(warns, w...)
				if !process.ValidFDName(v) {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: FileDescriptorName=%s is not a valid descriptor name — ignored, as systemd does", name, val)})
					continue
				}
				s.fdname = v
			case "ExecStartPre", "ExecStartPost", "ExecStopPost":
				line := strings.TrimSpace(m[2])
				if line == "" { // an empty assignment resets the list
					delete(hooks, key)
					if key == "ExecStartPost" {
						s.opts.setEnv = nil
					}
					continue
				}
				if key == "ExecStartPost" {
					if env, ok, w := sdSocketSetEnvironment(cfg, name, val); ok {
						warns = append(warns, w...)
						s.opts.setEnv = append(s.opts.setEnv, env...)
						continue
					}
				}
				hooks[key] = append(hooks[key], line)
			case "TimeoutSec":
				hookTimeout = val
			case "TriggerLimitIntervalSec", "TriggerLimitBurst", "PollLimitIntervalSec", "PollLimitBurst":
				limits[key] = val
			case "FlushPending":
				warns = append(warns, setBool(&flush, name, key, val)...)
			case "RemoveOnStop":
				warns = append(warns, setBool(&removeOnStop, name, key, val)...)
			case "DeferTrigger":
				if b, err := systemdBool(val); val != "" && (err != nil || b) {
					warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: DeferTrigger=%s not carried: slinit does not put the "+
						"start off while a service in conflict is up", name, val)})
				}
			case "XAttrEntryPoint", "XAttrListen", "XAttrAccept":
				// They label the listening (and, for XAttrAccept=, the
				// accepted) socket's inode with a user.* attribute, for
				// programs that read it from the descriptor; slinit sets
				// no extended attribute on its sockets, and a service
				// that needs the label has to set it itself.
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s not carried: slinit sets no extended attribute on its sockets", name, key, val)})
			case "BindToDevice":
				// config_parse_socket_bindtodevice: "*" is none, and a
				// value that names no interface leaves the last one.
				if val == "" || val == "*" {
					s.opts.device = ""
					continue
				}
				v, w := expandSpecifiers(cfg, key, val)
				warns = append(warns, w...)
				if err := bpfiface.ValidName(v); err != nil {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: BindToDevice=%s ignored, as systemd ignores it: %v", name, val, err)})
					continue
				}
				s.opts.device = v
			case "IPAddressDeny", "IPIngressFilterPath", "IPEgressFilterPath":
				// systemd opens the sockets in the socket unit's cgroup
				// and filters them there; the filter of the service's
				// cgroup does not see a socket slinit opened.
				if val != "" {
					confined = append(confined, key) // so are the commands
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s=%s not carried: slinit filters no packet of the "+
						"sockets it opens for a service; the port is open to every address (use a host firewall rule)", name, key, val)})
				}
			case "PassFileDescriptorsToExec",
				"SmackLabel", "SmackLabelIPIn", "SmackLabelIPOut", "SELinuxContextFromNet",
				"ExecStopPre", "ReusePortGroup":
				warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: %s=%s has no slinit equivalent", name, key, val)})
			default:
				if !sdSocketIgnored[key] {
					if val != "" {
						confined = append(confined, key)
					}
					warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: %s=%s not carried", name, key, val)})
				}
			}
		}
	}
	if refused != "" {
		return nil, append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s names nobody: systemd refuses the socket unit, and none of its sockets is opened", name, refused)})
	}
	for i, l := range s.listens {
		s.listens[i] = sdListenFamily(l, v6only)
	}
	if accept != cfg.acceptTmpl {
		if accept {
			dirs := append(slices.Clone(unitDirs), filepath.Dir(cfg.unitPath))
			if tmpl := cfg.svcName + "@.service"; !strings.Contains(cfg.svcName, "@") && findUnitFile(tmpl, dirs) != "" {
				// The socket is the template's, and systemd runs this
				// service without it as well (sshd.socket, sshd@.service
				// and sshd.service). Nothing is lost unless it is enabled.
				level := "NOTE"
				if unitEnabled(name, path, dirs) {
					level = "WARN"
				}
				return nil, append(warns, SystemdWarning{level, fmt.Sprintf("%s has Accept=yes: it is for %s, which systemd starts for each "+
					"connection, and not for this service. slinit does not open it, as %s.service has the name; copies of the two under "+
					"a name of their own load as a service with socket-accept", name, tmpl, cfg.svcName)})
			}
			return nil, append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s has Accept=yes, which starts an instance of %s@.service per connection; "+
				"slinit does not read it for %s.service — set socket-accept on the service instead", name, cfg.svcName, cfg.svcName)})
		}
		return nil, append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s has no Accept=yes, so it is not for the template %s@.service", name, cfg.svcName)})
	}
	if accept {
		// systemd refuses the unit (socket_verify,
		// have_non_accept_socket): a datagram or netlink socket, a
		// FIFO or a special file cannot be handed per connection, and
		// socket-accept refuses them too.
		for _, l := range s.listens {
			if service.SocketListenNoAccept(l) {
				return nil, append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s has Accept=yes and the listener %s, which does not accept; systemd refuses the unit, and it is not read", name, l)})
			}
		}
		s.opts.accept = true
	}
	if writable {
		for i, l := range s.listens {
			if rest, ok := strings.CutPrefix(l, "special:"); ok {
				s.listens[i] = "special-rw:" + rest
			}
		}
	}
	if len(s.listens) == 0 {
		return nil, warns
	}
	if m, err := strconv.ParseUint(s.opts.mode, 8, 32); err == nil && m == 0 {
		// socket-permissions = 0 leaves the mode to the umask. The sticky
		// bit means nothing on a socket or a FIFO.
		s.opts.mode = "01000"
	}
	warns = append(warns, sdSocketLimitNotes(name, limits, accept)...)
	if len(hooks) > 0 {
		warns = append(warns, sdSocketHooks(cfg, s, name, path, hooks, confined, hookTimeout)...)
	}
	if flush && !accept { // systemd flushes no Accept=yes socket
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: FlushPending=yes not carried: what waits on the sockets when the "+
			"service's process ends is left for the next one, where systemd drops it", name)})
	}
	if removeOnStop {
		// A Unix socket's file and its links go at a stop in any case.
		for _, l := range s.listens {
			if path, ok := strings.CutPrefix(l, "fifo:"); ok {
				warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s: RemoveOnStop=yes not carried for the FIFO %s: slinit "+
					"leaves it in place, and uses it again at the next start", name, path)})
			}
		}
	}
	warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s read: the service is started with its sockets (%s)", name, strings.Join(s.listens, " "))})
	return s, warns
}

// sdListenSpec turns a systemd socket address into a socket-listen
// value: an absolute path is a Unix stream socket, @name an abstract one
// (unix:@name); ListenDatagram= and ListenSequentialPacket= of a path or
// @name are unixgram: and unixpacket:, ListenFIFO= of a path fifo:,
// ListenNetlink= netlink: and ListenSpecial= special:; a
// port, or host and port, is tcp: or udp: (a port alone listens on every
// address, as systemd's does).
func sdListenSpec(key, val string) (string, error) {
	stream := key == "ListenStream"
	var network string
	switch key {
	case "ListenNetlink", "ListenSpecial":
		// ListenNetlink= is FAMILY [GROUP], as netlink: takes it;
		// ListenSpecial= an absolute path (special-rw: once Writable=
		// is known), simplified as systemd's load-fragment does.
		spec := "netlink:" + val
		if key == "ListenSpecial" {
			p, err := sdListenPath(val)
			if err != nil {
				return "", err
			}
			spec = "special:" + p
		}
		if err := service.CheckSocketListen(spec); err != nil {
			return "", err
		}
		return spec, nil
	case "ListenFIFO":
		p, err := sdListenPath(val)
		if err != nil {
			return "", err
		}
		return "fifo:" + p, nil
	case "ListenStream":
		network = "unix"
	case "ListenDatagram":
		network = "unixgram"
	case "ListenSequentialPacket":
		network = "unixpacket"
	}
	unixAddr := strings.HasPrefix(val, "/") || strings.HasPrefix(val, "@")
	switch {
	case unixAddr && key == "ListenStream" && strings.HasPrefix(val, "/"):
		return val, nil
	case unixAddr:
		spec := network + ":" + val
		if err := service.CheckSocketListen(spec); err != nil {
			return "", err
		}
		return spec, nil
	case key == "ListenSequentialPacket":
		return "", fmt.Errorf("slinit opens only Unix sequenced-packet sockets (a path or @name)")
	case strings.HasPrefix(val, "vsock:"):
		return "", fmt.Errorf("slinit opens no AF_VSOCK sockets")
	case strings.Contains(val, "%"):
		return "", fmt.Errorf("slinit cannot bind a socket to an interface")
	}
	proto := "udp:"
	if stream {
		proto = "tcp:"
	}
	if p, err := strconv.Atoi(val); err == nil {
		if p <= 0 || p > 65535 {
			return "", fmt.Errorf("port %d out of range", p)
		}
		return proto + "[::]:" + val, nil
	}
	i := strings.LastIndex(val, ":")
	if i <= 0 {
		return "", fmt.Errorf("not a path, port or host:port")
	}
	if p, err := strconv.Atoi(val[i+1:]); err != nil || p <= 0 || p > 65535 {
		return "", fmt.Errorf("not a path, port or host:port")
	}
	return proto + val, nil
}

// sdListenFamily gives a tcp: or udp: listener the address family systemd
// binds it in. Go's "tcp" listens on both families for the wildcard
// address of either, so 0.0.0.0:PORT, IPv4 alone in systemd, was open on
// IPv6 too, and the [::]:PORT beside it, as rpcbind.socket has, then failed
// with the address in use. With BindIPv6Only=ipv6-only an IPv6 listener
// takes IPv6 connections only (tcp6:).
func sdListenFamily(l string, v6only bool) string {
	proto, addr, ok := strings.Cut(l, ":")
	if !ok || (proto != "tcp" && proto != "udp") {
		return l
	}
	switch {
	case v6only && strings.HasPrefix(addr, "["):
		return proto + "6:" + addr
	case strings.HasPrefix(addr, "0.0.0.0:"):
		return proto + "4:" + addr
	}
	return l
}

// sdListenPath is a ListenSpecial= or ListenFIFO= path as systemd's
// path_simplify_and_warn (PATH_CHECK_ABSOLUTE) leaves it: absolute,
// simplified, and ignored when it has a ".." component.
func sdListenPath(val string) (string, error) {
	if !strings.HasPrefix(val, "/") {
		return "", fmt.Errorf("not an absolute path")
	}
	p, ok := service.SimplifyListenPath(val)
	if !ok {
		return "", fmt.Errorf("the path has a \"..\" component, which systemd ignores")
	}
	return p, nil
}

// sdLookupID resolves SocketUser= / SocketGroup= to the number slinit's
// socket-uid / socket-gid take.
func sdLookupID(key, v string) (string, error) {
	if _, err := strconv.Atoi(v); err == nil {
		return v, nil
	}
	if key == "SocketUser" {
		u, err := user.Lookup(v)
		if err != nil {
			return "", err
		}
		return u.Uid, nil
	}
	g, err := user.LookupGroup(v)
	if err != nil {
		return "", err
	}
	return g.Gid, nil
}

// sdSocketSetEnvironment recognises the one ExecStartPost= of socket
// units that matters to the services after them: systemctl
// [--user|--system] set-environment NAME=VALUE..., which dbus.socket uses
// to publish DBUS_SESSION_BUS_ADDRESS and gcr-ssh-agent.socket
// SSH_AUTH_SOCK. It becomes socket-set-environment: slinit makes the
// assignments itself when it opens the sockets, which is when systemd's
// command runs. Anything else (another program, another verb, an option
// slinit cannot honour) is not recognised (ok false) and keeps its note.
// The command's "-" (failure ignored) and "@"/":" prefixes change nothing
// here: a failure cannot happen, and argv[0] is not run.
func sdSocketSetEnvironment(cfg *SystemdConfig, unit, val string) (env []string, ok bool, warns []SystemdWarning) {
	cmd := strings.TrimLeft(strings.TrimSpace(val), "-@:+!")
	var argv []string
	for p := cmd; ; {
		word, rest, found, err := extractSystemdWord(p, false)
		if err != nil {
			return nil, false, nil
		}
		if !found {
			break
		}
		p = rest
		argv = append(argv, word)
	}
	if len(argv) < 3 || filepath.Base(argv[0]) != "systemctl" {
		return nil, false, nil
	}
	i := 1
	for ; i < len(argv) && strings.HasPrefix(argv[i], "-"); i++ {
		switch argv[i] {
		case "--user", "--system", "--no-ask-password", "-q", "--quiet":
		default:
			return nil, false, nil
		}
	}
	if i >= len(argv) || argv[i] != "set-environment" || i+1 >= len(argv) {
		return nil, false, nil
	}
	for _, a := range argv[i+1:] {
		a, w := expandSpecifiers(cfg, "ExecStartPost", a)
		warns = append(warns, w...)
		k, v, has := strings.Cut(a, "=")
		if !has || !isEnvName(k) || !service.ValidEnvAssignment(k, v) || strings.ContainsFunc(v, unicode.IsSpace) {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: ExecStartPost= sets %q, which slinit's socket-set-environment cannot (NAME=VALUE without spaces); left out", unit, a)})
			continue
		}
		env = append(env, a)
	}
	return env, true, warns
}
