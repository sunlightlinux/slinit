package service

import (
	"bufio"
	"fmt"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// defaultServicePath is the PATH a service gets when neither slinit's
// own environment nor the service's has one: systemd's default for a
// system whose /bin and /sbin are not links into /usr (Alpine), and the
// one slinit-nspawn and the D-Bus activator already use. Without /bin
// and /sbin a service on such a system could not find sh or mount.
const defaultServicePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// passwdEntry is what the environment defaults take from a user's
// passwd entry.
type passwdEntry struct {
	name, home, shell string
}

// lookupPasswd finds uid's passwd entry, the one of that name when it is not
// "". A variable so tests do not depend on the host's /etc/passwd, as
// passwdFile is.
var (
	lookupPasswd = passwdFileEntry
	passwdFile   = "/etc/passwd"
)

// SetRunAsUser notes who the look-up of the service's run-as found, with the
// uid SetRunAs is given; nil when it took none. Caller holds queueMu.
func (sr *ServiceRecord) SetRunAsUser(u *user.User) { sr.runAsUser = u }

// RunAsUser is the user SetRunAsUser noted.
func (sr *ServiceRecord) RunAsUser() *user.User { return sr.runAsUser }

// passwdOf is the passwd entry of the user the service runs as. Several names
// may have one uid, so it is the entry of who the look-up of this service's
// run-as found, as systemd's is (get_user_creds): its line in /etc/passwd, or
// for one who is not there (LDAP, sssd) what the look-up told, which has no
// shell. It asks nobody itself: it runs under queueMu. A number that was not
// looked up, and a dynamic user's, has the first line of that uid or none: who
// else had it is not this service's user.
func (sr *ServiceRecord) passwdOf(uid uint32) (passwdEntry, error) {
	u := sr.runAsUser
	if u == nil || sr.DynamicUID() != 0 || u.Uid != strconv.FormatUint(uint64(uid), 10) {
		return lookupPasswd(uid, "")
	}
	if pw, err := lookupPasswd(uid, u.Username); err == nil {
		return pw, nil
	}
	return passwdEntry{name: u.Username, home: u.HomeDir}, nil
}

// passwdFileEntry reads uid's entry in /etc/passwd.
func passwdFileEntry(uid uint32, name string) (passwdEntry, error) {
	f, err := os.Open(passwdFile)
	if err != nil {
		return passwdEntry{}, err
	}
	defer f.Close()
	return findPasswdEntry(bufio.NewScanner(f), uid, name)
}

// findPasswdEntry scans passwd(5) lines for uid, and name if it is not "".
func findPasswdEntry(sc *bufio.Scanner, uid uint32, name string) (passwdEntry, error) {
	want := strconv.FormatUint(uint64(uid), 10)
	for sc.Scan() {
		if strings.IndexAny(sc.Text(), "#+-") == 0 {
			continue // a comment, or an entry of the old NIS compat syntax
		}
		fields := strings.Split(sc.Text(), ":")
		if len(fields) < 7 || fields[2] != want || name != "" && fields[0] != name {
			continue
		}
		return passwdEntry{name: fields[0], home: fields[5], shell: fields[6]}, nil
	}
	if err := sc.Err(); err != nil {
		return passwdEntry{}, err
	}
	return passwdEntry{}, fmt.Errorf("uid %d not in %s", uid, passwdFile)
}

// withDefaultEnv adds to env, the service's own variables, the defaults
// systemd gives a unit (systemd.exec(5)): for a non-root run-as user,
// HOME, USER, LOGNAME and SHELL from its passwd entry, and PATH when
// the process would have none. They rank below every variable slinit
// sets for the service (global env, environment, env-file, env-dir,
// env-generator, setenv, export-passwd-vars) and above only what the
// process inherits from slinit, which held HOME=/ for every service.
// keep is the filter on that inheritance (nil keeps everything);
// unset-environment removes a default as it does any variable.
//
// env is never modified in place: it may be a start's cached slice.
func (sr *ServiceRecord) withDefaultEnv(env []string, uid uint32, keep func(string) bool) []string {
	_, inherited := os.LookupEnv("PATH")
	inheritedPath := inherited && (keep == nil || keep("PATH"))
	env = defaultEnv(env, uid, inheritedPath, sr.UnsetEnvironment(), sr.passwdOf)
	return serviceDirEnv(env, sr.serviceDirs, sr.UnsetEnvironment())
}

// serviceDirVars names the variable each kind of service directory is told
// to the service in.
var serviceDirVars = [...][2]string{
	{"runtime", "RUNTIME_DIRECTORY"}, {"state", "STATE_DIRECTORY"}, {"cache", "CACHE_DIRECTORY"},
	{"logs", "LOGS_DIRECTORY"}, {"configuration", "CONFIGURATION_DIRECTORY"},
}

// serviceDirEnv adds $RUNTIME_DIRECTORY and the others, as systemd sets
// them: the full paths of the directories of one kind, sorted, with a colon
// between two. They rank as the other defaults do.
func serviceDirEnv(env []string, dirs []process.ServiceDir, unset []string) []string {
	var add []string
	for _, v := range serviceDirVars {
		var paths []string
		for _, d := range dirs {
			if d.Kind == v[0] {
				paths = append(paths, d.Path)
			}
		}
		if len(paths) == 0 || slices.Contains(unset, v[1]) ||
			slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, v[1]+"=") }) {
			continue
		}
		slices.Sort(paths)
		add = append(add, v[1]+"="+strings.Join(slices.Compact(paths), ":"))
	}
	if len(add) == 0 {
		return env
	}
	return append(add, env...)
}

// defaultEnv is withDefaultEnv with its impure inputs passed in.
func defaultEnv(env []string, uid uint32, inheritedPath bool, unset []string,
	lookup func(uint32) (passwdEntry, error)) []string {
	has := func(name string) bool {
		for _, n := range unset {
			if n == name {
				return true // unset-environment: leave it out
			}
		}
		prefix := name + "="
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				return true
			}
		}
		return false
	}
	var add []string
	if uid != 0 {
		// No entry (a dynamic-user UID, a number nobody has): the
		// environment stays as it was; the start goes ahead.
		if pw, err := lookup(uid); err == nil {
			for _, kv := range [...][2]string{
				{"HOME", pw.home}, {"USER", pw.name}, {"LOGNAME", pw.name}, {"SHELL", pw.shell},
			} {
				if kv[1] != "" && !has(kv[0]) {
					add = append(add, kv[0]+"="+kv[1])
				}
			}
		}
	}
	if !inheritedPath && !has("PATH") {
		add = append(add, "PATH="+defaultServicePath)
	}
	if len(add) == 0 {
		return env
	}
	// Defaults first: os/exec keeps the last of a name, and nothing in
	// env shares one with them anyway.
	out := make([]string, 0, len(add)+len(env))
	out = append(out, add...)
	return append(out, env...)
}

// envRunAsUID is the UID the service's commands run as, 0 for slinit's
// own (root under PID 1).
func (sr *ServiceRecord) envRunAsUID() uint32 {
	if r, ok := sr.self.(interface{ effectiveRunAsUID() uint32 }); ok {
		return r.effectiveRunAsUID()
	}
	return 0
}
