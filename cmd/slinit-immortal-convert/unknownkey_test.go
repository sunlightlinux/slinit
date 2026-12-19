package main

import (
	"bufio"
	"strings"
	"testing"
)

// A key the converter does not map is dropped from the output, so it is
// a WARN, which a plain run prints; a NOTE needs --verbose and the
// operator never saw that the setting was gone.
func TestUnmappedKeysWarn(t *testing.T) {
	for _, yml := range []string{
		"cmd: /bin/x\nretry_interval: 5\n",
		"cmd: /bin/x\npid:\n  other: /p\n",
		"cmd: /bin/x\nlog:\n  weird: 1\n",
	} {
		_, warns, err := parseImmortalYAML(bufio.NewScanner(strings.NewReader(yml)))
		if err != nil {
			t.Fatal(err)
		}
		ok := false
		for _, w := range warns {
			ok = ok || w.level == "WARN" && strings.Contains(w.msg, "not a key")
		}
		if !ok {
			t.Errorf("%q: no WARN: %v", yml, warns)
		}
	}
}
