package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func runDelays(t *testing.T, files map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	rc := cmdAnalyzeRestartDelays(&out, &errOut, args, secLoader(t, files))
	return rc, out.String(), errOut.String()
}

func TestAnalyzeRestartDelays(t *testing.T) {
	const cmd = "type = process\ncommand = /bin/true\n"
	files := map[string]string{
		"steps":   cmd + "restart = yes\nrestart-delay = 1\nrestart-steps = 2\nrestart-delay-cap = 4\nrestart-limit-count = 0\nrestart-randomized-delay = 0.5\n",
		"limited": cmd + "restart = on-failure\nrestart-delay = 1\nrestart-limit-interval = 60\nrestart-limit-count = 5\n",
		"cycle":   cmd + "restart = yes\nrestart-delay = 1\nrestart-delay-step = 4\nrestart-limit-interval = 10\nrestart-limit-count = 5\n",
		"never":   cmd + "restart = no\n",
		"endless": cmd + "restart = yes\nrestart-delay = infinity\nrestart-limit-count = 0\nrestart-max-consecutive = 3\n",
		"climb":   cmd + "restart = yes\nrestart-delay = 864000\nrestart-delay-step = 1\nrestart-delay-cap = 9000000\nrestart-limit-count = 0\n",
		"script":  "type = scripted\ncommand = /bin/true\n",
	}
	for name, want := range map[string]string{
		"steps": "  RESTART  DELAY  TOTAL\n        1     1s     1s\n        2     2s     3s\n        3     4s     7s\n\n" +
			"Every further restart waits 4s.\nEach delay is up to 500ms longer, at random (restart-randomized-delay).\n" +
			"No limit ends the restarts (100000 looked at).\n",
		"limited": "  RESTART  DELAY  TOTAL\n        1     1s     1s\n\nEvery further restart waits 1s.\n" +
			"Restart 6 is refused by restart-limit-count, 5s after the first start.\n",
		"never": "never has restart = no: it is never restarted.\n",
	} {
		rc, out, errOut := runDelays(t, files, name)
		if rc != 0 || out != want {
			t.Errorf("%s: rc %d %s\n%q\nwant\n%q", name, rc, errOut, out, want)
		}
	}
	if _, out, _ := runDelays(t, files, "cycle"); strings.Count(out, "\n") != 24 || !strings.Contains(out, "go on changing") {
		t.Errorf("delays that never settle:\n%s", out)
	}
	if _, out, _ := runDelays(t, files, "climb"); strings.Contains(out, "start over") || !strings.Contains(out, "go on growing") {
		t.Errorf("delays that only grow:\n%s", out)
	}
	if _, out, _ := runDelays(t, files, "endless"); !strings.Contains(out, "waits infinity") || !strings.Contains(out, "restart-max-consecutive, infinity after") {
		t.Errorf("restart-delay = infinity:\n%s", out)
	}
	rc, out, errOut := runDelays(t, files, "script", "never")
	if rc != 1 || !strings.Contains(errOut, "type = scripted has no restart delay") || !strings.Contains(out, "never restarted") {
		t.Errorf("rc %d, out %q, stderr %q", rc, out, errOut)
	}
	for _, bad := range [][]string{nil, {"--threshold=3", "steps"}} {
		if rc, _, errOut := runDelays(t, files, bad...); rc != exitUsage || errOut == "" {
			t.Errorf("%v: rc %d, stderr %q", bad, rc, errOut)
		}
	}

	// The daemon looks at restart-delay for a bgprocess only in a smooth recovery.
	const bg = "type = bgprocess\ncommand = /bin/true\npid-file = /run/x.pid\nrestart = yes\nrestart-delay = 3\n"
	bgFiles := map[string]string{"plain": bg, "smooth": bg + "smooth-recovery = yes\n"}
	if rc, out, errOut := runDelays(t, bgFiles, "plain"); rc != 0 || out != "plain: "+noDelayNote+".\n" {
		t.Errorf("bgprocess: rc %d %s\n%s", rc, errOut, out)
	}
	if _, out, _ := runDelays(t, bgFiles, "smooth"); !strings.Contains(out, "waits 3s") {
		t.Errorf("bgprocess with smooth-recovery:\n%s", out)
	}
	if _, out, _ := runDelays(t, bgFiles, "--json=short", "plain"); !strings.Contains(out, `"restarts":[]`) || !strings.Contains(out, `"note":"no restart delay`) {
		t.Errorf("bgprocess in JSON: %s", out)
	}

	_, out, _ = runDelays(t, files, "--json=short", "limited", "never")
	var got []restartView
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 {
		t.Fatalf("%v: %s", err, out)
	}
	v := got[0]
	if len(v.Restarts) != 1 || v.Restarts[0] != (restartRow{1, 1000000, 1000000}) || v.Limit != "restart-limit-count" ||
		v.LimitRestart != 6 || v.LimitAt == nil || *v.LimitAt != 5000000 || len(got[1].Restarts) != 0 {
		t.Errorf("JSON: %s", out)
	}
}
