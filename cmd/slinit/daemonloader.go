package main

import (
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/platform"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// cgroupHoldsSelf is a variable for the tests.
var cgroupHoldsSelf = process.CgroupHoldsSelf

// newDaemonLoader is the daemon's loader, with what a tool's does not have:
// the platform, where the vtty sockets go, and the daemon's own cgroup.
func newDaemonLoader(set *service.ServiceSet, dirs []string, on platform.Type, user bool) *config.DirLoader {
	loader := config.NewDirLoader(set, dirs)
	loader.SetPlatform(on)
	loader.SetHoldsDaemon(cgroupHoldsSelf)
	loader.SetVTTYDir(service.VTTYSocketDir(user))
	return loader
}
