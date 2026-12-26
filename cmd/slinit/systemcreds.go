package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/bootmode"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// importSystemCredentials takes over the credentials the machine was
// started with (kernel command line, SMBIOS, fw_cfg), for load-credential,
// import-credential and condition-credential. Host PID 1 only: a container
// gets its own through $CREDENTIALS_DIRECTORY, and the firmware tables and
// the command line it can see are the host's.
func importSystemCredentials(logger *logging.Logger) {
	err := process.ImportSystemCredentials(func() []process.CredentialSource {
		var src bootmode.CredentialSources
		if b, err := os.ReadFile("/proc/cmdline"); err == nil {
			src.Cmdline = string(b)
		}
		_, err := os.Stat("/etc/initrd-release")
		src.Initrd = err == nil
		// In a confidential VM the host is not trusted, and it writes
		// both of these. The command line is measured or the guest's own.
		if service.DetectConfidentialVirtualization() == "none" {
			src.FwCfgDir, src.DMITable = bootmode.FwCfgCredentials, bootmode.DMITablePath
		}
		var out []process.CredentialSource
		var names []string
		for _, c := range bootmode.SystemCredentials(src, func(msg string) { logger.Warn("%s", msg) }) {
			out = append(out, process.CredentialSource{Name: c.Name, Value: string(c.Data)})
			names = append(names, fmt.Sprintf("%s (%s)", c.Name, c.From))
		}
		if len(names) > 0 {
			logger.Info("System credentials received: %s", strings.Join(names, ", "))
		}
		return out
	})
	if err != nil {
		logger.Error("System credentials: %v (going on without them)", err)
	}
}
