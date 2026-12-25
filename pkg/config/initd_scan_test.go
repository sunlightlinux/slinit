package config

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// runsOf gives how often each script was run, from the log they write to.
func runsOf(log string) map[string]int {
	data, _ := os.ReadFile(log)
	n := map[string]int{}
	for _, name := range strings.Fields(string(data)) {
		n[name]++
	}
	return n
}

// Reading depend() runs the script. A load that wanted several names ran
// the scripts that may provide them anew for each.
func TestInitDScriptsAreRunOnce(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	note := "echo $RC_SVCNAME >> " + log + "; "
	l, _ := initdLoader(t, map[string]string{
		"web":  orc + "depend() { " + note + "need red green blue; use dns; }\n",
		"dns":  orc + "depend() { " + note + "need red; provide nameserver; }\n",
		"rgb":  orc + "depend() { " + note + "provide red green; }\n",
		"late": orc + "depend() { " + note + "after red green blue; }\n",
		"sky":  orc + "depend() { " + note + "provide blue; keyword -lxc; }\n",
	})
	// As the boot does: from a slinit service, by a directory of links.
	native := l.dirs[0]
	if err := os.WriteFile(filepath.Join(native, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(native, "boot.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../web", filepath.Join(native, "boot.d", "web")); err != nil {
		t.Fatal(err)
	}
	l.PrepareLoad("boot", false)
	before := runsOf(log)
	if len(before) != 4 {
		t.Errorf("read beforehand: %v, want all but late, which provides nothing", before)
	}
	deps := depsOf(t, l, "web")
	if len(deps) != 3 || deps["rgb"] != service.DepRegular || deps["sky"] != service.DepRegular {
		t.Errorf("dependencies %v", deps)
	}
	for name, n := range runsOf(log) {
		if n != 1 {
			t.Errorf("%s was run %d times", name, n)
		}
	}
}

// /etc/rc.d is there on many systems without a script a load would take. The
// slinit descriptions are not read beforehand then: at every boot, each was
// read twice.
func TestPrepareLoadWithoutScriptsReadsNothing(t *testing.T) {
	l, dir := initdLoader(t, map[string]string{"hidden": orc})
	native := l.dirs[0]
	if err := os.Mkdir(filepath.Join(dir, "init.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(dir, "rc.local"):  "#!/bin/sh\n",
		filepath.Join(native, "hidden"): "type = internal\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	allocs := func(services int) float64 {
		boot := "type = internal\n"
		for i := range services {
			name := fmt.Sprintf("s%d", i)
			boot += "waits-for: " + name + "\n"
			if err := os.WriteFile(filepath.Join(native, name), []byte("type = internal\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(native, "boot"), []byte(boot), 0o644); err != nil {
			t.Fatal(err)
		}
		return testing.AllocsPerRun(5, func() { l.PrepareLoad("boot", false) })
	}
	if few, many := allocs(10), allocs(200); many > 2*few {
		t.Errorf("%v allocations with 10 services, %v with 200: the descriptions were read", few, many)
	}

	// A link to a script is one, as for the load.
	if err := os.Symlink(filepath.Join(dir, "hidden"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if !l.hasInitDScript() {
		t.Error("a link to a script does not count")
	}
}

func TestNativeRefs(t *testing.T) {
	// What the lines are, in one expression.
	re := regexp.MustCompile(`(?m)^[ \t]*(?:depends-on|depends-ms|waits-for|before|after)(\.d)?[ \t]*[:=][ \t]*([^\s#$]+)`)
	text := "depends-on: a\n\twaits-for.d = boot.d # c\nafter=b#x\nbefore : c$d\nafter.d.d = no\n" +
		"depends-ms:\n: no\nafter\nafter = \n=x\n\nwaits-for += no\nxafter: no\n#after: no\nafterx = no\nafter: $no\nafter:: e\nbefore: f\r\nafter: last"
	var want []nativeRef
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		want = append(want, nativeRef{m[2], m[1] != ""})
	}
	if got := nativeRefs([]byte(text)); len(want) != 7 || !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// A script is read again once it, or its configuration, is another.
func TestInitDScriptIsReadAgainWhenChanged(t *testing.T) {
	l, dir := initdLoader(t, map[string]string{"web": orc + "depend() { use $DEPS; }\n"})
	openrcConfDDir = filepath.Join(dir, "conf")
	if err := os.Mkdir(openrcConfDDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"a", "a bb"} {
		if err := os.WriteFile(filepath.Join(openrcConfDDir, "web"), []byte("DEPS='"+want+"'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		dep, err := ParseOpenRCDepend(l.initDScript("web"))
		if err != nil || strings.Join(dep.Use, " ") != want {
			t.Errorf("%v %v, want %s", dep, err, want)
		}
	}
}

// Neither change shows in the times of a file or directory that were looked
// at: writing to a file of rc.conf.d leaves the directory's alone, and cp -p
// keeps those of the script it copies.
func TestInitDScriptIsReadAgainWhenTimesStay(t *testing.T) {
	l, dir := initdLoader(t, map[string]string{"web": orc + "depend() { use aa; }\n"})
	openrcRCConf = filepath.Join(dir, "rc.conf")
	conf, script := filepath.Join(openrcRCConf+".d", "10-local.conf"), l.initDScript("web")
	if err := os.Mkdir(openrcRCConf+".d", 0o755); err != nil {
		t.Fatal(err)
	}
	uses := func(want string) {
		t.Helper()
		dep, err := ParseOpenRCDepend(script)
		if err != nil || strings.Join(dep.Use, " ") != want {
			t.Errorf("%v %v, want %s", dep, err, want)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(conf, "rc_use=one\n")
	uses("aa one")
	write(conf, "rc_use=three\n")
	uses("aa three")

	fi, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	write(script+".new", orc+"depend() { use bb; }\n")
	if err := os.Chtimes(script+".new", fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(script+".new", script); err != nil {
		t.Fatal(err)
	}
	uses("bb three")
}

// Scripts that hang share one time limit, whatever is started from them
// ends with them, and one that works is found among them.
func TestInitDHangingProviders(t *testing.T) {
	pids := t.TempDir()
	scripts := map[string]string{
		"web":  orc + "depend() { need red blue; }\n",
		"zrgb": orc + "depend() { provide red blue; }\n",
	}
	for i := range 6 {
		scripts[fmt.Sprint("hang", i)] = orc + "depend() { sleep 300 & echo $! > " + pids + "/$RC_SVCNAME; wait; provide red green blue; }\n"
	}
	l, _ := initdLoader(t, scripts)
	start := time.Now()
	deps := depsOf(t, l, "web")
	// One after another they took two seconds each, for each name.
	if d := time.Since(start); d > 5*dependScanTime {
		t.Errorf("the load took %v", d)
	}
	if _, ok := deps["zrgb"]; !ok {
		t.Errorf("dependencies %v, want zrgb", deps)
	}
	files, _ := filepath.Glob(pids + "/*")
	if len(files) == 0 {
		t.Fatal("no script was run")
	}
	for _, f := range files {
		data, _ := os.ReadFile(f)
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			continue // killed before it wrote it
		}
		for end := time.Now().Add(20 * time.Second); running(pid); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("what %s started still runs", filepath.Base(f))
				break
			}
		}
	}
}

// running is whether pid is a process that has not ended; a zombie has.
func running(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(data), ") ")
	return !strings.HasPrefix(rest, "Z") && !strings.HasPrefix(rest, "X")
}

// Something a script only uses, and which is there but needs what is not,
// is left out; that was not said anywhere.
func TestInitDOptionalWithMissingNeedIsSaid(t *testing.T) {
	l, _ := initdLoader(t, map[string]string{
		"web": orc + "depend() { use dns nothere; }\n",
		"dns": orc + "depend() { need resolver; }\n",
	})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	_, loadErr := l.LoadService("web")
	os.Stderr = old
	w.Close()
	out, _ := io.ReadAll(r)
	r.Close()
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if n := strings.Count(string(out), "\n"); n != 1 || !strings.Contains(string(out), "'dns' left out") || !strings.Contains(string(out), "resolver") {
		t.Errorf("console: %q, want one line on dns and resolver", out)
	}
}

// The service that chain-to names is loaded off the lock when an init.d
// script has to be read for it, and at once when none has.
func TestChainToHangingScript(t *testing.T) {
	l, _ := initdLoader(t, map[string]string{"hangs": orc + "depend() { sleep 30; }\n"})
	l.set.SetLoader(l)
	for name, text := range map[string]string{
		"quick":     "type = internal\n",
		"wants":     "type = internal\nwaits-for = hangs\n",
		"to-quick":  "type = internal\noptions = always-chain\nchain-to = quick\n",
		"to-script": "type = internal\noptions = always-chain\nchain-to = wants\n",
	} {
		if err := os.WriteFile(filepath.Join(l.dirs[0], name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string) {
		t.Helper()
		svc, err := l.LoadService(name)
		if err != nil {
			t.Fatal(err)
		}
		l.set.StartService(svc)
		l.set.StopService(svc)
	}
	run("to-quick")
	if s := l.set.FindService("quick", false); s == nil || s.State() != service.StateStarted {
		t.Error("quick is not started at once")
	}
	run("to-script")
	if l.set.FindService("wants", false) != nil {
		t.Error("the stop has waited for the script")
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if s := l.set.FindService("wants", false); s != nil && s.State() == service.StateStarted {
			break
		}
		if time.Now().After(end) {
			t.Fatal("wants is not started")
		}
	}
}
