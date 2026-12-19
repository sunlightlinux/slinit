package main

import (
	"os"
	"strings"
	"time"
)

// scSettings makes the settings over the bus, as desktops do: the value
// read back, the PropertiesChanged that tells of it, and the file left.
func scSettings() {
	root = newAgent("root", 0)
	const keymaps = "/usr/share/kbd/keymaps/i386/qwerty"
	if err := os.MkdirAll(keymaps, 0o755); err != nil {
		fatal("%v", err)
	}
	put(keymaps+"/us.map.gz", "")
	os.Remove("/etc/hostname")         // with a static name a transient one is not used
	os.Remove("/etc/slinit.d/chronyd") // of scAccess
	put("/etc/machine-info", "# ours\nOTHER=kept\n")
	put("/etc/timezone", "Old/Zone\n")
	for _, s := range []struct {
		dest, path, method string
		args               []string
		prop, val          string
		file, has          string
	}{
		{host1, hPath, "SetHostname", []string{"s node8", "b false"}, "Hostname", "node8", "/proc/sys/kernel/hostname", "node8\n"},
		{host1, hPath, "SetStaticHostname", []string{"s node9", "b false"}, "StaticHostname", "node9", "/etc/hostname", "node9\n"},
		{host1, hPath, "SetPrettyHostname", []string{"s Lena's é", "b false"}, "PrettyHostname", "Lena's é", "/etc/machine-info", "PRETTY_HOSTNAME=\"Lena's é\"\n"},
		{host1, hPath, "SetChassis", []string{"s tablet", "b false"}, "Chassis", "tablet", "/etc/machine-info", "CHASSIS=tablet\n"},
		{host1, hPath, "SetTags", []string{"as ['gpu=2', 'gpu', 'a']"}, "Tags", "[a gpu gpu=2]", "/etc/machine-info", "a:gpu:gpu=2"},
		{host1, hPath, "AddAndRemoveTags", []string{"as ['b']", "as ['gpu=*']"}, "Tags", "[a b gpu]", "/etc/machine-info", "OTHER=kept\n"},
		{time1, tPath, "SetTimezone", []string{"s Europe/Paris", "b false"}, "Timezone", "Europe/Paris", "/etc/timezone", "Europe/Paris\n"},
		{time1, tPath, "SetLocalRTC", []string{"b true", "b false", "b false"}, "LocalRTC", "true", "/etc/adjtime", "LOCAL\n"},
		{time1, tPath, "SetLocalRTC", []string{"b false", "b false", "b false"}, "LocalRTC", "false", "/etc/adjtime", "UTC\n"},
		{locale1, locPath, "SetLocale", []string{"as ['LANG=C.UTF-8', 'LC_TIME=C']", "b false"}, "Locale", "[LANG=C.UTF-8 LC_TIME=C]", "/etc/locale.conf", "LANG=C.UTF-8\nLC_TIME=C\n"},
		{locale1, locPath, "SetVConsoleKeyboard", []string{"s us", "s ", "b false", "b false"}, "VConsoleKeymap", "us", "/etc/vconsole.conf", "KEYMAP=us\n"},
		{locale1, locPath, "SetX11Keyboard", []string{"s de", "s pc105", "s ", "s ", "b false", "b false"}, "X11Layout", "de", "/etc/X11/xorg.conf.d/00-keyboard.conf", "\"de\"\n"},
	} {
		mark := signals.mark()
		r := root.call(s.dest, s.path, s.dest+"."+s.method, s.args...)
		ck(r.Err == "", s.method, r)
		eq(root.get(s.dest, s.path, s.dest, s.prop), s.val, s.prop)
		wantSig(mark, "PropertiesChanged", s.path, s.prop, s.prop+" announced")
		b, _ := os.ReadFile(s.file)
		ck(strings.Contains(string(b), s.has), s.method+" in "+s.file, string(b))
	}
	for _, c := range [][]string{
		{host1, hPath, "SetStaticHostname", "s a b", "b false"},
		{host1, hPath, "SetChassis", "s spaceship", "b false"},
		{host1, hPath, "SetTags", "as ['x*']"},
		{time1, tPath, "SetTimezone", "s ../../etc/passwd", "b false"},
		{time1, tPath, "SetTime", "x -5", "b false", "b false"},
		{locale1, locPath, "SetLocale", "as ['PATH=/tmp']", "b false"},
	} {
		r := root.call(c[0], c[1], c[0]+"."+c[2], c[3:]...)
		ck(strings.HasSuffix(r.Err, ".InvalidArgs"), c[2]+" "+c[3]+" is refused", r)
	}

	// Automatic time, which a service of slinit's is behind.
	ntp := func() string {
		return root.get(time1, tPath, time1, "CanNTP") + " " + root.get(time1, tPath, time1, "NTP")
	}
	eq(ntp(), "false false", "no time service")
	put("/etc/slinit.d/chronyd", "type = process\ncommand = /bin/sleep 100000\n")
	mark := signals.mark()
	r := root.call(time1, tPath, time1+".SetNTP", "b true", "b false")
	ck(r.Err == "" && ntp() == "true true", "SetNTP on", r, ntp())
	wantSig(mark, "PropertiesChanged", tPath, "NTP:true", "NTP announced")
	r = root.call(time1, tPath, time1+".SetTime", "x 60000000", "b true", "b false")
	ck(r.Err != "", "no SetTime while it runs", r)
	r = root.call(time1, tPath, time1+".SetNTP", "b false", "b false")
	ck(r.Err == "" && ntp() == "true false", "SetNTP off", r, ntp())
	before := time.Now().Round(0)
	r = root.call(time1, tPath, time1+".SetTime", "x 3600000000", "b true", "b false")
	ck(r.Err == "" && time.Now().Round(0).Sub(before) > 59*time.Minute, "SetTime an hour on", r)
	ck(root.get(time1, tPath, time1, "RTCTimeUSec") != "0", "the hardware clock is read")
}
