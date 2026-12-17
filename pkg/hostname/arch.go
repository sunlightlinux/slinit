package hostname

import "runtime"

// Architecture is systemd's name for the machine's architecture.
func Architecture() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86-64"
	case "386":
		return "x86"
	case "ppc64le":
		return "ppc64-le"
	case "mips64le":
		return "mips64-le"
	case "mipsle":
		return "mips-le"
	case "loong64":
		return "loongarch64"
	}
	return runtime.GOARCH
}
