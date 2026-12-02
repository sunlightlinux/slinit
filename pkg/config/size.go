package config

// SystemdSize parses a systemd base-1024 size ("512M", "1.5G", "1G 512M",
// plain bytes), for the tools outside this package that read systemd's
// configuration files.
func SystemdSize(v string) (uint64, error) {
	return sdParseSize(v)
}

// SystemdPermyriad parses systemd's parse_permyriad: "10%", "12.5%",
// "5‰", "5‱", in ten-thousandths, at most 100%. ok is false when v is
// not written as a percentage at all, which systemd's callers take as
// "try a size instead"; with a sign, a malformed or over-100% value is
// an error.
func SystemdPermyriad(v string) (permyriad int, ok bool, err error) {
	return sdPermyriad(v, true)
}
