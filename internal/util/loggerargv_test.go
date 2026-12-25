package util

import (
	"slices"
	"testing"
)

func TestLoggerArgv(t *testing.T) {
	for spec, want := range map[string][]string{
		"logger  -t web":                  {"logger", "-t", "web"},
		"svlogd -tt /var/log/web":         {"svlogd", "-tt", "/var/log/web"},
		"logger --tag=web":                {"logger", "--tag=web"},
		"logger -t 'my web'":              {"/bin/sh", "-c", "logger -t 'my web'"},
		"tr a b | logger":                 {"/bin/sh", "-c", "tr a b | logger"},
		"cat >> /var/log/$RC_SVCNAME.log": {"/bin/sh", "-c", "cat >> /var/log/$RC_SVCNAME.log"},
		"TZ=UTC logger":                   {"/bin/sh", "-c", "TZ=UTC logger"},
	} {
		if got, err := LoggerArgv(spec); err != nil || !slices.Equal(got, want) {
			t.Errorf("LoggerArgv(%q) = %q, %v; want %q", spec, got, err, want)
		}
	}
	if got, err := LoggerArgv(" "); err == nil {
		t.Errorf("a blank command gave %q", got)
	}
}
