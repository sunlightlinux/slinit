package main

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// The binary format did not store the namespace slinit-journald
// --namespace stamps, so --namespace found nothing in its own journal.
func TestNamespaceInBinaryJournal(t *testing.T) {
	dir := t.TempDir()
	s, err := journald.NewBinarySink(journald.BinarySinkOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for i, ns := range []string{"web", "", "db"} {
		if err := s.Handle(&journal.Event{Ts: int64(i+1) * 1e9, Mts: int64(i+1) * 1e9, BootID: testBoot1,
			Namespace: ns, Msg: "in " + ns, Prio: journal.PriorityInfo}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		"--namespace=web":                          "in web\n",
		"_NAMESPACE=db":                            "in db\n",
		"-F _NAMESPACE":                            "db\nweb\n",
		"-o cat --output-fields=_NAMESPACE -n 1":   "db\n",
		"-o export --output-fields=_NAMESPACE -n1": "_BOOT_ID=" + testBoot1 + "\n_NAMESPACE=db\n",
	} {
		got, err := queryLive(t, "unused", append(strings.Fields(args), "-D", dir)...)
		if strings.Contains(args, "export") {
			_, got, _ = strings.Cut(got, "_MONOTONIC_TIMESTAMP=3000000\n")
			got = strings.TrimSuffix(got, "\n")
		}
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", args, got, err, want)
		}
	}
}
