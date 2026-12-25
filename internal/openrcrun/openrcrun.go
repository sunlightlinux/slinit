// Package openrcrun runs an OpenRC init script (#!/sbin/openrc-run) on a
// system without OpenRC. Such a script has no code that calls its
// functions, and most have no start or stop of their own, only
// variables: openrc-run brings both. run.sh is what stands in for it,
// for slinit's reader of init.d scripts and for slinit-openrc-convert.
package openrcrun

import (
	_ "embed"
	"path/filepath"
)

//go:embed run.sh
var script string

// The files OpenRC reads the configuration from.
const (
	RCConf  = "/etc/rc.conf"
	ConfDir = "/etc/conf.d"
)

// Actions a script can be run with. ActionDepend prints its
// dependencies, one "KIND NAME" a line, and runs none of its functions
// but depend.
const (
	ActionStart  = "start"
	ActionStop   = "stop"
	ActionStatus = "status"
	ActionDepend = "depend"
)

// Command is the argv that runs one action of the script at path with
// shell, a POSIX sh. The service has the script's file name, as under
// OpenRC, which is also what names its conf.d file.
func Command(shell, rcConf, confDir, path, action string) []string {
	return []string{shell, "-c", script, "openrc-run", action, path, filepath.Base(path), rcConf, confDir}
}
