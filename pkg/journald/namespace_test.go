package journald

import (
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The journal namespace is not the sender's to choose: an unprivileged
// sender on events.sock could label its entries with any namespace, and
// "slinit-journalctl --namespace=NS" over the journal showed them as
// NS's. Root (PID 1 relays a LogNamespace= service's lines) and the
// daemon's own user keep theirs; a namespace daemon stamps its own on
// what has none.
func TestUnprivilegedNamespaceDropped(t *testing.T) {
	journal.InitIDs("testhost")
	uid := os.Getuid() + 1
	if uid == 0 {
		uid = 1
	}
	evt := &journal.Event{Ts: 1, Msg: "m", Namespace: "secure"}
	stampFromSCM(evt, credOOB(4300, uid))
	if evt.Namespace != "" {
		t.Errorf("unprivileged sender's namespace %q kept", evt.Namespace)
	}
	for _, trustedUID := range []int{0, os.Getuid()} {
		evt := &journal.Event{Ts: 1, Msg: "m", Namespace: "secure", Transport: journal.TransportStdout}
		stampFromSCM(evt, credOOB(1, trustedUID))
		if evt.Namespace != "secure" {
			t.Errorf("uid %d: namespace %q, want secure kept", trustedUID, evt.Namespace)
		}
	}
}
