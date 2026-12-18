package config

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// BenchmarkLoadUnitDirectory loads 100 services of a directory of 300
// units, a third of them timers, half of which name another service: what a
// boot pays for reading the trigger units. "future" is a directory dated
// after the clock, as on a machine that boots without one.
func BenchmarkLoadUnitDirectory(b *testing.B) {
	for _, c := range []struct {
		name string
		age  time.Duration
	}{{"settled", time.Hour}, {"future", -time.Hour}} {
		b.Run(c.name, func(b *testing.B) {
			dir := b.TempDir()
			write := func(name, text string) {
				if err := os.WriteFile(dir+"/"+name, []byte(text), 0o644); err != nil {
					b.Fatal(err)
				}
			}
			for i := range 100 {
				write(fmt.Sprintf("s%d.service", i), sockSvc)
				write(fmt.Sprintf("o%d.service", i), sockSvc)
				unit := ""
				if i%2 == 1 {
					unit = fmt.Sprintf("Unit=o%d.service\n", i)
				}
				write(fmt.Sprintf("s%d.timer", i), "[Timer]\nOnCalendar=daily\n"+unit)
			}
			at := time.Now().Add(-c.age)
			if err := os.Chtimes(dir, at, at); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				triggerLinks.Lock()
				triggerLinks.dirs = nil
				triggerLinks.Unlock()
				dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), nil)
				dl.SetSystemdDirs([]string{dir})
				for i := range 100 {
					if _, err := dl.LoadService(fmt.Sprintf("s%d", i)); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
