package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The log's size was counted from nothing at each start, and a soft
// reboot keeps the file: every generation added up to a whole limit to
// it, in /run, which is memory.
func TestCatchAllCountsWhatTheLogAlreadyHolds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catch-all.log")
	if err := os.WriteFile(path, make([]byte, catchAllMaxSize-100), 0o640); err != nil {
		t.Fatal(err)
	}
	f, err := OpenAppend(path, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(pw, strings.Repeat("x", 200))
	fmt.Fprintln(pw, "after")
	pw.Close()
	c := &CatchAllLogger{pipeR: pr, pipeW: pw, console: null, consoleEOL: "\n", logFile: f}
	c.wg.Add(1)
	c.drain()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > catchAllMaxSize {
		t.Errorf("the log has grown to %d bytes, past its limit of %d", len(data), catchAllMaxSize)
	}
	if !strings.Contains(string(data), "after") {
		t.Error("the line after the rotation is missing")
	}
}

// Muting goes through the pipe and unmuting does not. A shutdown that
// began while the mark of the end of boot was still in the pipe (a slow
// console holds the drain up) was overtaken by it, and ran to its end
// with a silent console.
func TestUnmuteIsNotUndoneByAnEarlierMute(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	console := filepath.Join(t.TempDir(), "console")
	cons, err := os.Create(console)
	if err != nil {
		t.Fatal(err)
	}
	defer cons.Close()
	c := &CatchAllLogger{pipeR: pr, pipeW: pw, console: cons, consoleEOL: "\n"}
	c.SetConsoleMuted(true)
	c.SetConsoleMuted(false)
	fmt.Fprintln(pw, "Shutting down")
	c.SetConsoleMuted(true)
	fmt.Fprintln(pw, "muted again")
	pw.Close()
	c.wg.Add(1)
	c.drain()
	out, err := os.ReadFile(console)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "Shutting down\n" {
		t.Errorf("the console shows %q, want only the shutdown line", out)
	}
}
