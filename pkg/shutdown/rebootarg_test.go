package shutdown

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A reboot with reboot-argument set passes it to the kernel through
// RESTART2; a kernel that refuses RESTART2 still reboots; other types
// ignore the argument. It used to be logged and dropped.
func TestRebootArgumentGoesToTheKernel(t *testing.T) {
	origReboot, origRestart2 := rebootFunc, restart2Func
	defer func() {
		rebootFunc, restart2Func = origReboot, origRestart2
		SetRebootArgument("")
	}()
	var plain []int
	var with []string
	var restart2Err error
	rebootFunc = func(cmd int) error { plain = append(plain, cmd); return nil }
	restart2Func = func(arg string) error { with = append(with, arg); return restart2Err }

	SetRebootArgument("recovery")
	if err := rebootSystem(service.ShutdownReboot); err != nil {
		t.Fatal(err)
	}
	if len(with) != 1 || with[0] != "recovery" || len(plain) != 0 {
		t.Fatalf("reboot with an argument: RESTART2 %q, plain %v; want RESTART2 \"recovery\" only", with, plain)
	}

	restart2Err = syscall.EINVAL
	with, plain = nil, nil
	_ = rebootSystem(service.ShutdownReboot)
	if len(with) != 1 || len(plain) != 1 || plain[0] != syscall.LINUX_REBOOT_CMD_RESTART {
		t.Fatalf("RESTART2 refused: RESTART2 %q, plain %v; want a plain RESTART after it", with, plain)
	}

	with, plain = nil, nil
	_ = rebootSystem(service.ShutdownPoweroff)
	if len(with) != 0 || len(plain) != 1 || plain[0] != syscall.LINUX_REBOOT_CMD_POWER_OFF {
		t.Fatalf("poweroff: RESTART2 %q, plain %v; the argument is for a reboot only", with, plain)
	}

	SetRebootArgument("")
	with, plain = nil, nil
	_ = rebootSystem(service.ShutdownReboot)
	if len(with) != 0 || len(plain) != 1 {
		t.Fatalf("no argument: RESTART2 %q, plain %v; want a plain reboot", with, plain)
	}
}

// /run/systemd/reboot-param, which login1's SetRebootParameter writes,
// supplies a reboot's argument when no service action set one, and is
// consumed; a service's own argument wins; a poweroff leaves it alone.
func TestRebootParamFile(t *testing.T) {
	prev := rebootParamPath
	rebootParamPath = filepath.Join(t.TempDir(), "reboot-param")
	t.Cleanup(func() { rebootParamPath = prev; SetRebootArgument("") })
	write := func() {
		if err := os.WriteFile(rebootParamPath, []byte("bootloader\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	SetRebootArgument("")
	loadRebootParam(service.ShutdownReboot)
	if rebootArg() != "" {
		t.Fatal("no file, yet an argument")
	}
	write()
	loadRebootParam(service.ShutdownPoweroff)
	if rebootArg() != "" {
		t.Error("a poweroff took the reboot parameter")
	}
	loadRebootParam(service.ShutdownReboot)
	if got := rebootArg(); got != "bootloader" {
		t.Errorf("argument %q, want bootloader", got)
	}
	if _, err := os.Stat(rebootParamPath); !os.IsNotExist(err) {
		t.Error("the parameter was not consumed: every later reboot would use it")
	}
	SetRebootArgument("recovery")
	write()
	loadRebootParam(service.ShutdownReboot)
	if got := rebootArg(); got != "recovery" {
		t.Errorf("the service's argument was replaced by the file's: %q", got)
	}
}

// systemd reads the parameter with read_one_line_file: the first line.
// The whole file went to the kernel, further lines and their newlines
// included.
func TestRebootParamIsTheFirstLine(t *testing.T) {
	prev := rebootParamPath
	rebootParamPath = filepath.Join(t.TempDir(), "reboot-param")
	t.Cleanup(func() { rebootParamPath = prev; SetRebootArgument("") })
	for content, want := range map[string]string{
		"recovery\nsecond line\n": "recovery",
		"  bootloader \n":         "bootloader",
		"\nnot-the-first\n":       "",
	} {
		SetRebootArgument("")
		if err := os.WriteFile(rebootParamPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		loadRebootParam(service.ShutdownReboot)
		if got := rebootArg(); got != want {
			t.Errorf("%q: argument %q, want %q", content, got, want)
		}
	}
}

// A kexec the kernel refuses ends in a reboot, and that reboot carries
// the stored parameter, as systemd-shutdown's reboot_with_parameter does
// after a failed kexec. The file used to be read for a reboot only, so
// the fallback ignored it and left it for the next, plain, reboot.
func TestKexecFallbackKeepsRebootParam(t *testing.T) {
	prev, origReboot, origRestart2 := rebootParamPath, rebootFunc, restart2Func
	rebootParamPath = filepath.Join(t.TempDir(), "reboot-param")
	t.Cleanup(func() {
		rebootParamPath, rebootFunc, restart2Func = prev, origReboot, origRestart2
		SetRebootArgument("")
	})
	if err := os.WriteFile(rebootParamPath, []byte("bootloader\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	SetRebootArgument("")
	var with []string
	var plain []int
	rebootFunc = func(cmd int) error {
		plain = append(plain, cmd)
		if cmd == 0x45584543 {
			return syscall.EINVAL // no kernel loaded
		}
		return nil
	}
	restart2Func = func(arg string) error { with = append(with, arg); return nil }

	loadRebootParam(service.ShutdownKexec)
	rebootOrFallBack(service.ShutdownKexec, testLogger())
	if len(with) != 1 || with[0] != "bootloader" {
		t.Errorf("the fallback reboot: RESTART2 %q (plain %v), want \"bootloader\"", with, plain)
	}
	if _, err := os.Stat(rebootParamPath); !os.IsNotExist(err) {
		t.Error("the parameter was left for the next reboot")
	}
}

// The parameter is read as the shutdown begins: a FIFO in its place must
// not keep the machine up.
func TestRebootParamFifoDoesNotBlock(t *testing.T) {
	prev := rebootParamPath
	rebootParamPath = filepath.Join(t.TempDir(), "reboot-param")
	t.Cleanup(func() { rebootParamPath = prev; SetRebootArgument("") })
	SetRebootArgument("")
	if err := syscall.Mkfifo(rebootParamPath, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { loadRebootParam(service.ShutdownReboot); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(rebootParamPath, os.O_RDWR, 0); err == nil {
			f.Close() // lets the open finish
		}
		<-done
		t.Fatal("the shutdown waits for a writer")
	}
}
