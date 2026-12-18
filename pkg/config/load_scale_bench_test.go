package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// scaleDeps are the services the i-th of n depends on (two) and is
// ordered after (one more). Wide, the graph is about log2(n) deep and
// little is below any one service; deep, it has 25 layers (MaxDepDepth is
// 32), and much of the tree is below a service of the last ones.
func scaleDeps(i, n int, deep bool) (on [2]int, after int, ok bool) {
	if !deep {
		return [2]int{i / 2, i / 3}, i / 4, i > 1
	}
	w := n / 25
	if i < w {
		return on, 0, false
	}
	up := i - i%w - w // first of the layer above
	// Spread out, so that a few layers up it is most of the layer.
	return [2]int{up + i%w, up + (3*i+1)%w}, up + (5*i+2)%w, true
}

// writeScaleTree writes a boot service that waits for n others, related
// as scaleDeps says: native descriptions, or systemd units.
func writeScaleTree(tb testing.TB, dir string, n int, systemd, deep bool) {
	tb.Helper()
	write := func(name, text string) {
		if err := os.WriteFile(dir+"/"+name, []byte(text), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	var boot strings.Builder
	if systemd {
		boot.WriteString("[Unit]\nDescription=boot\nWants=")
		for i := range n {
			fmt.Fprintf(&boot, "s%d.service ", i)
		}
		boot.WriteString("\n[Service]\nType=oneshot\nExecStart=/bin/true\n")
		write("boot.service", boot.String())
	} else {
		boot.WriteString("type = internal\n")
		for i := range n {
			fmt.Fprintf(&boot, "waits-for: s%d\n", i)
		}
		write("boot", boot.String())
	}
	for i := range n {
		on, after, ok := scaleDeps(i, n, deep)
		if systemd {
			text := "[Unit]\nDescription=x\n"
			if ok {
				text += fmt.Sprintf("Requires=s%d.service s%d.service\nAfter=s%d.service s%d.service s%d.service\n",
					on[0], on[1], on[0], on[1], after)
			}
			write(fmt.Sprintf("s%d.service", i), text+"[Service]\nExecStart=/bin/true\n")
			continue
		}
		text := "type = process\ncommand = /bin/true\n"
		if ok {
			text += fmt.Sprintf("depends-on: s%d\ndepends-on: s%d\nafter: s%d\n", on[0], on[1], after)
		}
		write(fmt.Sprintf("s%d", i), text)
	}
	ageDir(tb, dir)
}

// ageDir dates dir well before now, as an installed one is: the trigger
// units of a directory changed just now are read again for every service.
func ageDir(tb testing.TB, dir string) {
	tb.Helper()
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, at, at); err != nil {
		tb.Fatal(err)
	}
}

func scaleLoader(dir string, systemd bool) (*DirLoader, *service.ServiceSet) {
	set := service.NewServiceSet(&testReloadLogger{})
	var dl *DirLoader
	if systemd {
		dl = NewDirLoader(set, nil)
		dl.SetSystemdDirs([]string{dir})
	} else {
		dl = NewDirLoader(set, []string{dir})
	}
	set.SetLoader(dl)
	return dl, set
}

// BenchmarkLoadTree loads boot and everything it names in one call, as
// the daemon does at boot.
func BenchmarkLoadTree(b *testing.B) {
	for _, systemd := range []bool{false, true} {
		for _, deep := range []bool{false, true} {
			for _, n := range []int{250, 1000, 4000} {
				b.Run(fmt.Sprintf("systemd=%v/deep=%v/%d", systemd, deep, n), func(b *testing.B) {
					dir := b.TempDir()
					writeScaleTree(b, dir, n, systemd, deep)
					b.ReportAllocs()
					for b.Loop() {
						dl, _ := scaleLoader(dir, systemd)
						if _, err := dl.LoadService("boot"); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}

// BenchmarkReloadOne reloads, unchanged, one leaf service (or boot, which
// names all the others) of a loaded tree.
func BenchmarkReloadOne(b *testing.B) {
	for _, systemd := range []bool{false, true} {
		for _, name := range []string{"leaf", "boot"} {
			for _, n := range []int{250, 1000, 4000} {
				b.Run(fmt.Sprintf("systemd=%v/%s/%d", systemd, name, n), func(b *testing.B) {
					dir := b.TempDir()
					writeScaleTree(b, dir, n, systemd, false)
					dl, set := scaleLoader(dir, systemd)
					svc, err := dl.LoadService("boot")
					if err != nil {
						b.Fatal(err)
					}
					if name == "leaf" {
						svc = set.FindService(fmt.Sprintf("s%d", n-1), false)
					}
					b.ReportAllocs()
					for b.Loop() {
						if _, err := dl.ReloadService(svc); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
