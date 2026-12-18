package config

import (
	"slices"
	"testing"
)

// Each path of a list may be in quotes of its own, which systemd takes
// off. The first and last quote of the line used to be taken for one pair:
// "/a" "/b" hid a path called /a", and "/srv/my data" hid /srv/my.
func TestSystemdPathListQuotes(t *testing.T) {
	for _, tc := range []struct {
		val  string
		want []string
		warn string // in a WARN, for what cannot be applied
	}{
		{`/a /b`, []string{"/a", "/b"}, ""},
		{`"/a"`, []string{"/a"}, ""},
		{`"/a" "/b"`, []string{"/a", "/b"}, ""},
		{`'/a' /b "/c"`, []string{"/a", "/b", "/c"}, ""},
		{`"/a /b"`, nil, `"/a /b" cannot be expressed`},
		{`"/srv/my data" /b`, []string{"/b"}, `"/srv/my data" cannot be expressed`},
		{`/b /srv/my\x20data`, []string{"/b"}, "cannot be expressed"},
		{`/b "/c /d`, []string{"/b"}, "a quote is not closed"},
	} {
		for _, key := range []string{"InaccessiblePaths", "InaccessibleDirectories"} {
			desc, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+key+"="+tc.val+"\n")
			if !slices.Equal(desc.InaccessiblePaths, tc.want) {
				t.Errorf("%s=%s: paths %q, want %q", key, tc.val, desc.InaccessiblePaths, tc.want)
			}
			if got := lcWarned(warns, "WARN", tc.warn); got != (tc.warn != "") {
				t.Errorf("%s=%s: warnings %v, want one with %q", key, tc.val, warns, tc.warn)
			}
		}
	}
	desc, _ := convertWarns(t, "[Unit]\nRequiresMountsFor=\"/a\" \"/b\"\n[Service]\nExecStart=/bin/true\n"+
		"BindPaths=\"/etc:/x\" \"/usr:/y\"\nTemporaryFileSystem=\"/p\" \"/q\"\n")
	if !slices.Equal(desc.BindPaths, []string{"/etc:/x", "/usr:/y"}) {
		t.Errorf("BindPaths %q", desc.BindPaths)
	}
	if !slices.Equal(desc.TemporaryFileSystem, []string{"/p:mode=0755", "/q:mode=0755"}) {
		t.Errorf("TemporaryFileSystem %q", desc.TemporaryFileSystem)
	}
}
