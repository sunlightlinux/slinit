package config

// SystemdSize parses a systemd base-1024 size ("512M", "1.5G", "1G 512M",
// plain bytes), for the tools outside this package that read systemd's
// configuration files.
func SystemdSize(v string) (uint64, error) {
	return sdParseSize(v)
}
