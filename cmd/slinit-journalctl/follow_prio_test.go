package main

import (
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// -f with -p FROM..TO against a server older than the range, which
// ignores prio_from and sends every entry up to TO: the client drops
// the ones above FROM itself, as it does for a one-shot query.
func TestFollowPriorityRangeOldServer(t *testing.T) {
	buf := journal.NewEventBuffer(64)
	base := time.Now().Add(-time.Minute)
	for p := 0; p <= 7; p++ {
		buf.Push(&journal.Event{Ts: base.Add(time.Duration(p) * time.Second).UnixNano(), Mts: int64(p+1) * 1e9,
			BootID: testBoot1, Msg: fmt.Sprintf("prio %d", p), Prio: journal.Priority(p)})
	}
	sock := filepath.Join(t.TempDir(), "old.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, body, err := control.ReadPacket(c)
				if err != nil {
					return
				}
				var req control.JournalQueryRequest
				_ = json.Unmarshal(body, &req)
				req.PriorityFrom = 0 // a 4.17 server does not know the key
				evs, _ := buf.Query(req.ToFilter(), req.Limit)
				for _, e := range evs {
					d, _ := e.MarshalJSONL()
					control.WritePacket(c, control.RplyJournalEntry, d)
				}
			}(c)
		}
	}()
	out, err := queryLive(t, sock, "-f", "-p", "err..warning")
	if err != nil || out != "prio 3\nprio 4\n" {
		t.Errorf("-f -p err..warning: %q, %v; want prio 3 and 4", out, err)
	}
}
