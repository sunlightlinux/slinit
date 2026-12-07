package config

import (
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A user instance cannot soft-reboot or kexec the machine: systemd's user
// manager takes only exit (and none) and ignores the rest with a warning
// (emergency-action.c). soft-reboot and kexec, new in 4.15.0, are left
// out the same way there; reboot, poweroff and halt load as they did.
// The system instance keeps them all.
func TestUserInstanceIgnoresSoftRebootAndKexec(t *testing.T) {
	var ignored []string
	old := OnIgnoredSetting
	OnIgnoredSetting = func(svc, setting, value, reason string) { ignored = append(ignored, setting+"="+value) }
	defer func() { OnIgnoredSetting = old }()

	src := "type = process\ncommand = /bin/true\nsuccess-action = soft-reboot\nfailure-action = kexec\n" +
		"start-limit-action = kexec\njob-timeout-action = soft-reboot\n"
	for _, user := range []bool{true, false} {
		ignored = nil
		dir := t.TempDir()
		writeServiceFile(t, dir, "a", src)
		writeServiceFile(t, dir, "b", "type = process\ncommand = /bin/true\nsuccess-action = reboot\n")
		dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
		if user {
			dl.SetScope(&ManagerScope{User: true})
		}
		a, err := dl.LoadService("a")
		if err != nil {
			t.Fatal(err)
		}
		b, err := dl.LoadService("b")
		if err != nil {
			t.Fatal(err)
		}
		r := a.Record()
		got := []service.SystemAction{r.SuccessAction(), r.FailureAction(), r.StartLimitAction()}
		want := []service.SystemAction{service.ActionSoftReboot, service.ActionKexec, service.ActionKexec}
		if user {
			want = []service.SystemAction{service.ActionNone, service.ActionNone, service.ActionNone}
		}
		if !slices.Equal(got, want) {
			t.Errorf("user=%v: actions %v, want %v", user, got, want)
		}
		if b.Record().SuccessAction() != service.ActionReboot {
			t.Errorf("user=%v: success-action = reboot became %v", user, b.Record().SuccessAction())
		}
		wantIgnored := 0
		if user {
			wantIgnored = 4
		}
		if len(ignored) != wantIgnored {
			t.Errorf("user=%v: ignored %v, want %d", user, ignored, wantIgnored)
		}
	}
}
