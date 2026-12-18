package process

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What a service's user may have written is read up to a limit.
func TestEnvFilesAreBounded(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte("A=1\n"+strings.Repeat("\n", maxEnvFile)), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadEnvFile(big); err == nil {
		t.Errorf("a file above the limit was read: %v", m)
	}
	if err := os.Truncate(big, maxEnvFile); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadEnvFile(big); err != nil || m["A"] != "1" {
		t.Errorf("a file at the limit: %v, %v", m, err)
	}

	// The same in systemd's format.
	if m, err := ReadSystemdEnvFile(big); err != nil || m["A"] != "1" {
		t.Errorf("a file at the limit, systemd format: %v, %v", m, err)
	}
	if err := os.WriteFile(big, []byte("A=1\n"+strings.Repeat("\n", maxEnvFile)), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadSystemdEnvFile(big); err == nil || !strings.Contains(err.Error(), "larger than 1 MiB") {
		t.Errorf("a file above the limit was read, systemd format: %v, %v", m, err)
	}

	ed := filepath.Join(dir, "envdir")
	envDirFiles(t, ed, 3)
	long := strings.Repeat("x", maxEnvDirValue)
	for f, v := range map[string]string{"A": "1", "B": long + "y", "C": "c\n" + long, "D": long} {
		if err := os.WriteFile(filepath.Join(ed, f), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := ReadEnvDir(ed)
	if _, ok := m["B"]; ok || err == nil || !strings.Contains(err.Error(), "the value is longer") {
		t.Errorf("a value above the limit: %v", err)
	}
	if m["A"] != "1" || m["C"] != "c" || m["D"] != long {
		t.Error("the other variables were not read")
	}
	// All of it is as much as an env-file may hold.
	for _, f := range strings.Split("E F G H I J K", " ") {
		if err := os.WriteFile(filepath.Join(ed, f), []byte(long), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := ReadEnvDir(ed); m != nil || err == nil || !strings.Contains(err.Error(), "holds more than 1 MiB") {
		t.Errorf("a directory above the total: %d variables, %v", len(m), err)
	}
	envDirFiles(t, ed, maxEnvDir)
	if m, err := ReadEnvDir(ed); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Errorf("%d entries were read", len(m))
	}
}

// envDirFiles makes dir with n empty files.
func envDirFiles(t *testing.T, dir string, n int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A FIFO where the env-dir was does not hold up its reader, PID 1.
func TestEnvDirFIFODoesNotBlock(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "env")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadEnvDir(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("error %v, want ENOTDIR", err)
		}
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			f.Close() // lets the reader go
		}
		<-done
		t.Fatal("the read blocked on a FIFO")
	}
}
