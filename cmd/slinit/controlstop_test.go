package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// An exit does not wait for ever for an enable or disable whose directory
// sync hangs, and does wait for one that is only slow.
func TestStopControlServerBounded(t *testing.T) {
	defer func(a, b time.Duration) { controlStopTimeout, stateWriteTimeout = a, b }(controlStopTimeout, stateWriteTimeout)
	controlStopTimeout = 50 * time.Millisecond
	for name, cmd := range map[string]uint8{"enable": control.CmdEnableService, "disable": control.CmdDisableService} {
		for _, hangs := range []bool{true, false} {
			dir := t.TempDir()
			logger := logging.New(logging.LevelError)
			set := service.NewServiceSet(logger)
			for _, n := range []string{"boot", "target"} {
				s := service.NewInternalService(set, n)
				s.Record().SetServiceDir(dir)
				set.AddService(s)
			}
			set.SetBootServiceName("boot")
			link := filepath.Join(dir, "waits-for.d", "target")
			if name == "disable" {
				os.Mkdir(filepath.Dir(link), 0o755)
				if err := os.Symlink("../target", link); err != nil {
					t.Fatal(err)
				}
			}
			srv := control.NewServer(set, filepath.Join(dir, "s"), logger)
			if err := srv.Start(t.Context()); err != nil {
				t.Fatal(err)
			}

			syncing, disk := make(chan struct{}, 9), make(chan struct{})
			var synced bool
			restore := statefile.SetSyncHook(func(*os.File) error {
				syncing <- struct{}{}
				<-disk
				synced = true
				return nil
			})
			conn, err := net.Dial("unix", filepath.Join(dir, "s"))
			if err != nil {
				t.Fatal(err)
			}
			if err := control.WritePacket(conn, control.CmdLoadService, control.EncodeServiceName("target")); err != nil {
				t.Fatal(err)
			}
			_, reply, err := control.ReadPacket(conn)
			if err != nil || len(reply) < 5 {
				t.Fatalf("load: %v, %v", reply, err)
			}
			if err := control.WritePacket(conn, cmd, reply[1:5]); err != nil {
				t.Fatal(err)
			}
			<-syncing

			stateWriteTimeout = 50 * time.Millisecond
			if !hangs {
				stateWriteTimeout = time.Minute
			}
			done := make(chan bool)
			go func() { stopControlServer(srv); done <- synced }()
			if hangs {
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Errorf("%s: the exit waits for a disk that does not answer", name)
					go func() { <-done }()
				}
				close(disk)
			} else {
				time.AfterFunc(5*controlStopTimeout, func() { close(disk) })
				if !<-done {
					t.Errorf("%s: the exit did not wait for the disk", name)
				}
			}
			statefile.Settle(10 * time.Second)
			conn.Close()
			restore()
		}
	}
}
