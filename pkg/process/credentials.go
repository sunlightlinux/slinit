package process

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// credentialsRoot is the base directory under which slinit mounts a
// fresh tmpfs per service for $CREDENTIALS_DIRECTORY. Matches systemd's
// layout so unit files port without surprises.
const credentialsRoot = "/run/credentials"

// CredentialSource is one credential the daemon should make available
// inside the service's $CREDENTIALS_DIRECTORY. Exactly one of Path,
// Value or Inherit is set: Path = copy a file from disk, Value = inline
// literal, Inherit = a credential slinit received or a store holds.
type CredentialSource struct {
	Name  string // file name created under $CREDENTIALS_DIRECTORY
	Path  string // load-credential = NAME:PATH source
	Value string // set-credential = NAME:VALUE literal
	// Inherit is the credential name of load-credential = NAME[:CRED],
	// looked up in InheritedCredentialDirs at every start.
	Inherit string
}

// CredentialStores are the system credential stores, in systemd's
// order of precedence (CONF_PATHS: /etc, /run, /usr/local/lib,
// /usr/lib). import-credential and condition-credential both search
// them, through CredentialStoreDirs, so the two cannot disagree about
// where a credential is: they did, when import-credential knew only
// /etc/credstore. A variable so tests can point it elsewhere.
var CredentialStores = []string{"/etc/credstore", "/run/credstore", "/usr/local/lib/credstore", "/usr/lib/credstore"}

// CredentialStoreDirs returns the plain credential stores to search.
// $SYSTEM_CREDSTORE, when set, replaces them all with one directory (an
// override kept from when import-credential had a single root).
func CredentialStoreDirs() []string {
	if v := os.Getenv("SYSTEM_CREDSTORE"); v != "" {
		return []string{v}
	}
	return CredentialStores
}

// InheritedCredentialDirs returns where a credential known by name only is
// looked for: slinit's own credentials, then the stores.
func InheritedCredentialDirs() []string {
	var dirs []string
	if d := ReceivedCredentialsDir(); d != "" {
		dirs = append(dirs, d)
	}
	return append(dirs, CredentialStoreDirs()...)
}

// systemCredentialsDir is where ImportSystemCredentials put what PID 1 was
// started with; "" when there is nothing. Set before any service loads.
var systemCredentialsDir string

// ReceivedCredentialsDir is the directory of slinit's own credentials:
// $CREDENTIALS_DIRECTORY, from whoever started slinit (a container manager,
// a service manager above it), or the system credentials PID 1 took from
// the firmware and the kernel command line. "" when there are none.
func ReceivedCredentialsDir() string {
	if d := os.Getenv("CREDENTIALS_DIRECTORY"); d != "" {
		return d
	}
	return systemCredentialsDir
}

// ImportSystemCredentials puts the credentials collect returns in
// /run/credentials/@system, as systemd does, readable by root only and
// read-only, and makes them slinit's own. It is not put in slinit's
// environment, which services inherit.
//
// Nothing is collected when slinit was given a $CREDENTIALS_DIRECTORY, or
// when the directory is there already: a soft reboot keeps it.
func ImportSystemCredentials(collect func() []CredentialSource) error {
	if os.Getenv("CREDENTIALS_DIRECTORY") != "" {
		return nil
	}
	dir := CredentialsDir(systemCredentialsName)
	if credentialsMounted(systemCredentialsName) {
		systemCredentialsDir = dir
		return nil
	}
	creds := collect()
	if len(creds) == 0 {
		return nil
	}
	if _, err := SetupCredentials(systemCredentialsName, creds, 0, 0); err != nil {
		return err
	}
	systemCredentialsDir = dir
	return nil
}

// systemCredentialsName cannot be a service: names do not start with '@'.
const systemCredentialsName = "@system"

// resolveInherited replaces each Inherit source by the Path of the file it
// names, from the first directory that has one. One found nowhere keeps its
// Inherit, which SetupCredentials skips, and is given to absent: as in
// systemd the service starts without it, or with the set-credential of the
// same name. sources is not changed.
func resolveInherited(sources []CredentialSource, absent func(CredentialSource)) []CredentialSource {
	out := sources
	for i, s := range sources {
		if s.Inherit == "" {
			continue
		}
		if &out[0] == &sources[0] {
			out = append([]CredentialSource(nil), sources...)
		}
		found := false
		if validateCredentialName(s.Inherit) == nil {
			for _, d := range InheritedCredentialDirs() {
				p := filepath.Join(d, s.Inherit)
				if _, err := os.Stat(p); os.IsNotExist(err) || os.Geteuid() != 0 && os.IsPermission(err) {
					continue
				}
				// There, or not to be read: the start then says why.
				out[i], found = CredentialSource{Name: s.Name, Path: p}, true
				break
			}
		}
		if !found {
			absent(s)
		}
	}
	return out
}

// CredentialsDir returns the per-service credentials directory path
// (created and populated by SetupCredentials, removed by
// CleanupCredentials). Exposed to the service as $CREDENTIALS_DIRECTORY.
func CredentialsDir(serviceName string) string {
	return filepath.Join(credentialsRoot, serviceName)
}

// SetupCredentials prepares the service's $CREDENTIALS_DIRECTORY: a
// fresh tmpfs (size=1M, mode=0700) mounted at /run/credentials/<svc>/,
// populated from sources, files chmod 0400 chown to (uid,gid), then
// the tmpfs remounted read-only. Returns the directory path on success
// so the caller can wire it into the service's environment.
//
// If any step fails the partially-prepared directory is torn down to
// avoid leaking half-populated credentials between starts.
func SetupCredentials(serviceName string, sources []CredentialSource, uid, gid uint32) (string, error) {
	if len(sources) == 0 {
		return "", nil
	}
	dir := CredentialsDir(serviceName)
	if err := makeCredentialsDir(credentialsRoot, dir); err != nil {
		return "", err
	}
	// Fresh tmpfs each time, and only one. A mount can still be there
	// (one that lingered from before a re-exec); mounting on top
	// stacked a second tmpfs, Cleanup took off only the top one, and
	// the secrets under it stayed readable after the service stopped.
	// So clear the path first. EPERM is left for the mount below to
	// report. (A stop-command does not come here while the main
	// command's mount is up: it reuses that one, see ReuseCredentials.)
	if err := unmountAll(dir); err != nil && err != unix.EPERM {
		return "", fmt.Errorf("credentials umount %s: %w", dir, err)
	}
	// noswap (tmpfs, Linux 6.4) keeps the secrets out of the swap device,
	// where they would outlive the service and the boot; systemd asks for
	// it first as well. EINVAL is a kernel without the option, or a user
	// namespace, where tmpfs refuses it: the plain tmpfs then, as before.
	mountOpts := "size=1M,mode=0700,noswap"
	err := credentialsMount(dir, unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, mountOpts)
	if err == unix.EINVAL {
		mountOpts = "size=1M,mode=0700"
		err = credentialsMount(dir, unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, mountOpts)
	}
	if err != nil {
		return "", fmt.Errorf("credentials mount tmpfs %s: %w", dir, err)
	}

	// Best-effort cleanup helper for the failure paths below.
	teardown := func() {
		if unix.Unmount(dir, unix.MNT_DETACH) != nil {
			_ = os.RemoveAll(dir) // what was written to the tmpfs still there
			return
		}
		_ = removeCredentialsDir(dir)
	}

	for _, s := range sources {
		if err := validateCredentialName(s.Name); err != nil {
			teardown()
			return "", err
		}
		if s.Inherit != "" {
			continue // found nowhere (resolveInherited)
		}
		dst := filepath.Join(dir, s.Name)
		var data []byte
		if s.Path != "" {
			b, err := readCredentialFile(s.Path)
			if err != nil {
				teardown()
				return "", fmt.Errorf("credential %q: read %s: %w", s.Name, s.Path, err)
			}
			data = b
		} else {
			data = []byte(s.Value)
		}
		if err := os.WriteFile(dst, data, 0400); err != nil {
			teardown()
			return "", fmt.Errorf("credential %q: write: %w", s.Name, err)
		}
		if err := os.Chown(dst, int(uid), int(gid)); err != nil {
			// Non-root daemons (user-instance / container) can't chown.
			// Tolerate EPERM/EINVAL — the tmpfs already restricts to
			// mode 0400 and the dir is mode 0700 owned by us.
			if !os.IsPermission(err) {
				teardown()
				return "", fmt.Errorf("credential %q: chown: %w", s.Name, err)
			}
		}
	}

	// Chown the directory to the service so it can read its own
	// credentials. Same EPERM tolerance as files above.
	if err := os.Chown(dir, int(uid), int(gid)); err != nil && !os.IsPermission(err) {
		teardown()
		return "", fmt.Errorf("credentials chown %s: %w", dir, err)
	}

	// Lock down: remount read-only so the service cannot mutate its
	// own credentials at runtime. Failure here is fatal: a writable
	// credentials dir defeats the point. With the options of the mount:
	// tmpfs refuses a remount that leaves noswap out of a noswap mount.
	if err := credentialsMount(dir, unix.MS_REMOUNT|unix.MS_RDONLY|
		unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, mountOpts); err != nil {
		teardown()
		return "", fmt.Errorf("credentials remount ro %s: %w", dir, err)
	}
	return dir, nil
}

// credentialsMount mounts, or with MS_REMOUNT reconfigures, the
// credentials tmpfs at dir; a var so a test can see what is asked for.
var credentialsMount = func(dir string, flags uintptr, data string) error {
	return unix.Mount("tmpfs", dir, "tmpfs", flags, data)
}

// makeCredentialsDir creates dir under root. The root is 0755 like
// systemd's: MkdirAll(dir, 0700) made it 0700 root, and a run-as
// service could then not traverse into its own $CREDENTIALS_DIRECTORY.
// So is a directory in between: a service name may hold a '/' (a
// description in a subdirectory). One left 0700 by an older slinit (/run
// survives a re-exec) is opened up the same way. The per-service directory
// itself stays 0700 (the tmpfs mounted on it sets its mode anyway).
func makeCredentialsDir(root, dir string) error {
	var above []string // from root down to the parent of dir
	for d := filepath.Dir(dir); len(d) > len(root); d = filepath.Dir(d) {
		above = append([]string{d}, above...)
	}
	above = append([]string{root}, above...)
	for _, d := range above {
		if err := os.MkdirAll(d, 0755); err != nil {
			return fmt.Errorf("credentials mkdir %s: %w", d, err)
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return fmt.Errorf("credentials stat %s: %w", d, err)
		}
		if fi.IsDir() && fi.Mode().Perm()&0011 != 0011 {
			if err := os.Chmod(d, 0755); err != nil {
				return fmt.Errorf("credentials chmod %s: %w", d, err)
			}
		}
	}
	// MkdirAll: the directory may already exist.
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("credentials mkdir %s: %w", dir, err)
	}
	return nil
}

// credentialSizeMax is systemd's CREDENTIAL_SIZE_MAX; the tmpfs the
// credentials go to is no bigger.
const credentialSizeMax = 1 << 20

// readCredentialFile reads a load-credential source. It runs in PID 1
// with the service set's lock held, so only a regular file is read
// (a FIFO would block, a device such as /dev/zero would never end),
// and no more than credentialSizeMax of it.
func readCredentialFile(path string) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, credentialSizeMax+1))
	if err != nil {
		return nil, err
	}
	if len(b) > credentialSizeMax {
		return nil, fmt.Errorf("larger than %d bytes", credentialSizeMax)
	}
	return b, nil
}

// CleanupCredentials undoes SetupCredentials: umount the tmpfs and
// remove the directory. Safe to call on a non-existent path. Errors
// other than ENOENT are returned for the caller to log; the runtime
// directory is best-effort cleanup.
func CleanupCredentials(serviceName string) error {
	dir := CredentialsDir(serviceName)
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := unmountAll(dir); err != nil {
		return fmt.Errorf("umount %s: %w", dir, err)
	}
	return removeCredentialsDir(dir)
}

// removeCredentialsDir removes the directory the tmpfs was mounted on,
// which is empty. Not when it holds the directory of another service: the
// one of "a/b" is inside that of "a".
func removeCredentialsDir(dir string) error {
	err := os.Remove(dir)
	if err == nil || os.IsNotExist(err) || errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return nil
	}
	return fmt.Errorf("remove %s: %w", dir, err)
}

// credentialsMounted reports whether the service's credentials
// directory is a mount point, i.e. SetupCredentials has run for it and
// CleanupCredentials has not.
func credentialsMounted(serviceName string) bool {
	dir := CredentialsDir(serviceName)
	var st, parent unix.Stat_t
	if unix.Stat(dir, &st) != nil || unix.Stat(filepath.Dir(dir), &parent) != nil {
		return false
	}
	return st.Dev != parent.Dev
}

// unmountAll takes every mount stacked at dir off it, until umount
// reports there is none (EINVAL) or no path (ENOENT). MNT_DETACH lets
// us umount even if a child still has a fd open (the mount stays alive
// until that fd closes, but the path is freed for new mounts). Bounded,
// so a path that never stops being a mount point cannot spin PID 1.
func unmountAll(dir string) error {
	for i := 0; i < 64; i++ {
		err := unix.Unmount(dir, unix.MNT_DETACH)
		if err == unix.EINVAL || err == unix.ENOENT {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return fmt.Errorf("still a mount point after 64 umounts")
}

// validateCredentialName rejects names that would let a service write
// outside its credentials directory. Slashes split path components and
// "." / ".." escape upward, both forbidden.
func validateCredentialName(name string) error {
	if name == "" {
		return fmt.Errorf("credential name is empty")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("credential name %q is reserved", name)
	}
	for _, r := range name {
		if r == '/' || r == 0 {
			return fmt.Errorf("credential name %q contains invalid character", name)
		}
	}
	return nil
}
