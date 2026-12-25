package control

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// preparingLoader notes each PrepareLoad, which takes the graph lock: called
// under it, it would never end.
type preparingLoader struct {
	*config.DirLoader
	withLock func(func())
	calls    []string
}

func (l *preparingLoader) PrepareLoad(name string, reload bool) {
	l.withLock(func() { l.calls = append(l.calls, fmt.Sprint(name, " ", reload)) })
}

// A load may run init.d scripts for their dependencies, and one that hangs
// kept every client waiting. That part comes first, without the lock.
func TestLoadsArePreparedWithoutTheLock(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &preparingLoader{DirLoader: config.NewDirLoader(server.services, []string{dir}), withLock: server.services.WithGraphLock}
	server.services.SetLoader(l)
	conn := connectTest(t, sockPath)
	defer conn.Close()

	rply, p := request(t, conn, CmdLoadService, EncodeServiceName("a"))
	if rply != RplyServiceRecord {
		t.Fatalf("load: reply %d", rply)
	}
	handle := binary.LittleEndian.AppendUint32(nil, binary.LittleEndian.Uint32(p[1:5]))
	if rply, _ := request(t, conn, CmdReloadService, handle); rply != RplyACK {
		t.Fatalf("reload: reply %d", rply)
	}
	var calls []string
	server.services.WithGraphLock(func() { calls = slices.Clone(l.calls) })
	if want := []string{"a false", "a true"}; !slices.Equal(calls, want) {
		t.Errorf("prepared %v, want %v", calls, want)
	}
}
