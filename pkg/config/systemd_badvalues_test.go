package config

import "testing"

// A line systemd cannot read is ignored and an earlier one stays; each of
// these failed the whole unit. An empty Nice= or OOMScoreAdjust= takes
// the earlier one back.
func TestSystemdBadScalars(t *testing.T) {
	good := "Nice=5\nOOMScoreAdjust=-100\nUMask=0027\nKillSignal=SIGINT\n"
	bad := []string{"Nice=high", "OOMScoreAdjust=5000", "UMask=u=rw", "KillSignal=SIGNONE"}
	lines := good
	for _, b := range bad {
		lines += b + "\n"
	}
	want, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+good)
	desc, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+lines)
	if desc.Nice == nil || *desc.Nice != 5 || desc.OOMScoreAdj == nil || *desc.OOMScoreAdj != -100 ||
		desc.Umask == nil || *desc.Umask != 0o027 || desc.TermSignal != want.TermSignal {
		t.Errorf("got %+v", desc)
	}
	for _, v := range bad {
		if !sockWarned(warns, v) {
			t.Errorf("no warning for %s: %v", v, warns)
		}
	}
	desc, _ = convertWarns(t, "[Service]\nExecStart=/bin/true\nNice=5\nNice=\nOOMScoreAdjust=9\nOOMScoreAdjust=\n")
	if desc.Nice != nil || desc.OOMScoreAdj != nil {
		t.Errorf("empty: nice %v, oom-score-adj %v", desc.Nice, desc.OOMScoreAdj)
	}
}

func TestSystemdBadLimits(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
LimitNOFILE=100:200
LimitNOFILE=many
LimitCORE=1.5x
LimitDATA=1M
LimitDATA=
LimitAS=300:200
LimitMEMLOCK=64K
LimitMEMLOCK=a:b
`)
	if desc.RlimitNofile == nil || *desc.RlimitNofile != [2]uint64{100, 200} ||
		desc.RlimitMemlock == nil || *desc.RlimitMemlock != [2]uint64{65536, 65536} {
		t.Errorf("earlier limits: nofile %v, memlock %v", desc.RlimitNofile, desc.RlimitMemlock)
	}
	if desc.RlimitCore != nil || desc.RlimitData != nil || desc.RlimitAs != nil {
		t.Errorf("core %v, data %v, as %v: want none", desc.RlimitCore, desc.RlimitData, desc.RlimitAs)
	}
	for _, w := range []string{"LimitNOFILE=many", "the earlier rlimit-nofile = 100:200 stays", "LimitCORE=1.5x", "LimitAS=300:200", "LimitMEMLOCK=a:b", "NOT in force, the service runs without it"} {
		if !sockWarned(warns, w) {
			t.Errorf("no warning with %q: %v", w, warns)
		}
	}
}
