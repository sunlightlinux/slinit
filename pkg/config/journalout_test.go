package config

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// The log settings of a scripted service with log-type = journal reach its
// output: from the file, through the loader, to the journal.
func TestScriptedJournalSettingsLoaded(t *testing.T) {
	if err := journal.InitIDs("testhost"); err != nil {
		t.Fatal(err)
	}
	buf := journal.NewEventBuffer(256)
	journal.SetGlobal(journal.NewEmitter(buf, ""))
	t.Cleanup(func() { journal.SetGlobal(nil) })

	dir := t.TempDir()
	writeServiceFile(t, dir, "s", "type = scripted\n"+
		"command = /bin/sh -c \"echo '<7>detail'; echo '<5>shown'\"\n"+
		"log-type = journal\nlog-level-max = 6\nsyslog-identifier = setup\nlog-extra-fields = SITE=lab\nsyslog-facility = local3\n")
	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{dir})
	ss.SetLoader(dl)
	svc, err := dl.LoadService("s")
	if err != nil {
		t.Fatal(err)
	}
	ss.StartService(svc)
	var lines []*journal.Event
	for deadline := time.Now().Add(5 * time.Second); len(lines) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		all, _ := buf.Snapshot()
		for _, e := range all {
			if e.Unit == "s" && e.Transport == journal.TransportStdout {
				lines = append(lines, e)
			}
		}
	}
	if len(lines) != 1 || lines[0].Msg != "shown" {
		t.Fatalf("journal holds %d lines, want the one log-level-max = 6 keeps", len(lines))
	}
	e := lines[0]
	if e.Prio != journal.PriorityNotice || e.Fields["SITE"] != "lab" || e.Fields["SYSLOG_FACILITY"] != "19" || e.SyslogIdentifier != "setup" {
		t.Errorf("line has level %d, identifier %q and fields %v", e.Prio, e.SyslogIdentifier, e.Fields)
	}
}
