package switchroot

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

// inMountNS runs child as uid 0 of a user and mount namespace of its
// own, as PID 1 of a PID namespace too, chrooted into a tmpfs that
// stands in for an initramfs: the test named by t in a new process.
// child returns the failure, or nil. Nothing in it signals anything.
func inMountNS(t *testing.T, child func() error) {
	t.Helper()
	const env = "SLINIT_SWITCHROOT_NS"
	if os.Getenv(env) == t.Name() {
		err := enterInitramfs(os.Getenv("SLINIT_SWITCHROOT_DIR"))
		if err != nil {
			fmt.Println("SKIP:", err)
			os.Exit(0)
		}
		if err := child(); err != nil {
			fmt.Println("FAIL:", err)
			os.Exit(1)
		}
		fmt.Println("NS-OK")
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), env+"="+t.Name(), "SLINIT_SWITCHROOT_DIR="+t.TempDir())
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	switch {
	case strings.Contains(string(out), "SKIP:"):
		t.Skipf("%s", strings.TrimSpace(string(out)))
	case err != nil && (errors.Is(err, unix.EPERM) || errors.Is(err, unix.EINVAL)):
		t.Skipf("user namespaces unavailable: %v", err)
	case err != nil || !strings.Contains(string(out), "NS-OK"):
		t.Fatalf("child: %v\n%s", err, out)
	}
}

func enterInitramfs(dir string) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make-private: %w", err)
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", 0, ""); err != nil {
		return fmt.Errorf("mount tmpfs: %w", err)
	}
	if err := unix.Chroot(dir); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	return os.Chdir("/")
}

// newRootAt mounts a tmpfs at path with an executable init in it.
func newRootAt(path, init string) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	if err := unix.Mount("tmpfs", path, "tmpfs", 0, ""); err != nil {
		return err
	}
	return putInit(path, init)
}

func putInit(root, init string) error {
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, init)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, init), []byte("#!/bin/sh\n"), 0o755)
}

// fakeSweep keeps Do away from every process, and records its exec.
func fakeSweep(execed *string) {
	killAllFunc = func(unix.Signal, *logging.Logger) {}
	reapFunc = func() {}
	sleepFunc = func(time.Duration) {}
	hooksRunFunc = func(string, *logging.Logger) (int, int) { return 0, 0 }
	execFunc = func(argv0 string, _, _ []string) error {
		*execed = argv0
		return errors.New("recorded")
	}
}

// A directory inside a mounted filesystem is on another device than /,
// and was accepted for a mount point; the move then failed, with every
// process killed.
func TestPrecheckRefusesDirectoryInsideAMount(t *testing.T) {
	inMountNS(t, func() error {
		if err := newRootAt("/mnt", "/sbin/init"); err != nil {
			return err
		}
		if err := putInit("/mnt/root", "/sbin/init"); err != nil {
			return err
		}
		if _, err := mountRoot("/mnt"); err != nil {
			fmt.Println("SKIP:", err)
			os.Exit(0)
		}
		if _, err := Precheck("/mnt/root", ""); err == nil || !strings.Contains(err.Error(), "not a mount point") {
			return fmt.Errorf("/mnt/root: %v, want it refused as no mount point", err)
		}
		if _, err := Precheck("/mnt", ""); err != nil {
			return fmt.Errorf("/mnt, a mount point: %v", err)
		}
		if err := os.Symlink("/mnt", "/sysroot"); err != nil {
			return err
		}
		if _, err := Precheck("/sysroot", ""); err != nil {
			return fmt.Errorf("a symlink to a mount point: %v", err)
		}
		return nil
	})
}

// The old root's files are the only system left when the pivot fails.
// They were deleted before it was tried.
func TestDoKeepsOldRootWhenThePivotFails(t *testing.T) {
	inMountNS(t, func() error {
		if err := newRootAt("/newroot", "/sbin/init"); err != nil {
			return err
		}
		if err := newRootAt("/run", "/marker"); err != nil {
			return err
		}
		if err := putInit("/", "/bin/sh"); err != nil {
			return err
		}
		var execed string
		fakeSweep(&execed)
		pivotChrootFunc = func(string) error { return unix.EINVAL }
		err := Do("/newroot", "", logging.New(logging.LevelError), nil, nil)
		if !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("Do: %v, want the pivot's error", err)
		}
		if execed != "" {
			return fmt.Errorf("executed %s", execed)
		}
		if _, err := os.Stat("/bin/sh"); err != nil {
			return fmt.Errorf("the old root lost its files: %v", err)
		}
		if _, err := os.Stat("/run/marker"); err != nil {
			return fmt.Errorf("/run was not put back: %v", err)
		}
		return nil
	})
}

// mount --move is refused below a shared mount.
func TestDoFromASharedRoot(t *testing.T) {
	inMountNS(t, func() error {
		// The stand-in root is no mount of the namespace's own /, which
		// is out of reach in here: bind it over itself and go in.
		if err := os.Mkdir("/r", 0o755); err != nil {
			return err
		}
		if err := unix.Mount("tmpfs", "/r", "tmpfs", 0, ""); err != nil {
			return err
		}
		if err := unix.Chroot("/r"); err != nil {
			return err
		}
		if err := os.Chdir("/"); err != nil {
			return err
		}
		if err := unix.Mount("", "/", "", unix.MS_SHARED, ""); err != nil {
			return err
		}
		if err := newRootAt("/newroot", "/sbin/init"); err != nil {
			return err
		}
		if err := putInit("/", "/etc/initrd-junk"); err != nil {
			return err
		}
		var old unix.Stat_t
		if err := unix.Stat("/", &old); err != nil {
			return err
		}
		keep, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		var execed string
		fakeSweep(&execed)
		if err := Do("/newroot", "", logging.New(logging.LevelError), nil, nil); err == nil || !strings.Contains(err.Error(), "recorded") {
			return fmt.Errorf("Do: %v, want it to reach the exec", err)
		}
		var now unix.Stat_t
		if err := unix.Stat("/", &now); err != nil {
			return err
		}
		if now.Dev == old.Dev {
			return errors.New("/ is still the old root")
		}
		// And the cleanup, which now comes after the pivot, found it.
		if err := unix.Fstatat(keep, "etc", &now, 0); !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("the old root's /etc: %v, want it deleted", err)
		}
		return nil
	})
}

// A teardown that does not take place leaves everything as it was.
func TestDoStopsWhenTheServicesAreNotStopped(t *testing.T) {
	inMountNS(t, func() error {
		var execed string
		fakeSweep(&execed)
		killAllFunc = func(unix.Signal, *logging.Logger) { execed = "kill" }
		want := errors.New("a reboot came first")
		if err := Do("/newroot", "", logging.New(logging.LevelError), func() error { return want }, nil); !errors.Is(err, want) {
			return fmt.Errorf("Do: %v, want %v", err, want)
		}
		if execed != "" {
			return fmt.Errorf("went on to %s", execed)
		}
		return nil
	})
}

// The exec finds INIT with NEWROOT as /, so the check has to as well.
func TestCheckInitResolvesInsideNewroot(t *testing.T) {
	root := t.TempDir()
	if err := putInit(root, "/usr/lib/real-init"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sbin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"sbin/init":    "/usr/lib/real-init",
		"sbin/outside": "/proc/self/exe", // executable here, not there
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	var st unix.Stat_t
	if err := statInRoot(root, "/", &st); errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		t.Skipf("openat2: %v", err)
	}
	if err := checkInit(root, "/sbin/init"); err != nil {
		t.Errorf("an absolute symlink to a file of the new root: %v", err)
	}
	if err := checkInit(root, "/sbin/outside"); err == nil {
		t.Error("a symlink to a file that only the old root has was accepted")
	}
}
