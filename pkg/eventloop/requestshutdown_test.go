package eventloop

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A request that comes during another shutdown is ignored, though its
// client was told yes: the log says so, once per request, and the caller
// learns which one goes ahead. The same one again is no news.
func TestRequestShutdownTellsWhichOneGoesAhead(t *testing.T) {
	logger := logging.New(logging.LevelWarn)
	var buf strings.Builder
	logger.SetOutput(&buf)
	el := New(service.NewServiceSet(logger), logger)
	t.Cleanup(el.cancelEmergencyTimer)

	for _, c := range []struct {
		ask      service.ShutdownType
		kill     bool
		warnings int
	}{
		{service.ShutdownReboot, false, 0},
		{service.ShutdownReboot, false, 0},
		{service.ShutdownPoweroff, false, 1},
		{service.ShutdownPoweroff, true, 2},
	} {
		if got := el.RequestShutdown(c.ask, c.kill); got != service.ShutdownReboot {
			t.Errorf("RequestShutdown(%v, %v) = %v, want the reboot that came first", c.ask, c.kill, got)
		}
		if n := strings.Count(buf.String(), "the reboot goes ahead"); n != c.warnings {
			t.Errorf("after %v: %d warnings, want %d:\n%s", c.ask, n, c.warnings, buf.String())
		}
	}
}
