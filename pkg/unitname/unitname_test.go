package unitname

import "testing"

// The cases of systemd's src/test/test-unit-name.c, so the port answers
// as systemd does on the machines that have no systemd-escape to compare
// with (cmd/slinit-escape tests against it where it is installed).

func TestEscape(t *testing.T) {
	if got, want := Escape("ab+-c.a/bc@foo.service"), `ab\x2b\x2dc.a-bc\x40foo.service`; got != want {
		t.Errorf("Escape = %q, want %q", got, want)
	}
	if got := Escape(".dotdir"); got != `\x2edotdir` {
		t.Errorf("leading dot: %q", got)
	}
}

func TestFromPath(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/waldo", "waldo.mount"},
		{"/waldo/quuix", "waldo-quuix.mount"},
		{"/waldo/quuix/", "waldo-quuix.mount"},
		{"", "-.mount"},
		{"/", "-.mount"},
		{"///", "-.mount"},
		{"/foo/./bar", "foo-bar.mount"},
		{"/../foo", "foo.mount"}, // a leading ".." of an absolute path goes
		{"/foo/../bar", ""},
		// Too long: cut and hashed (SipHash-2-4 of the whole name).
		{"/waldoaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "waldoaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa_7736d9ed33c2ec55.mount"},
	} {
		got, err := FromPath(tc.path, ".mount")
		if tc.want == "" {
			if err == nil {
				t.Errorf("FromPath(%q) = %q, want EINVAL", tc.path, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("FromPath(%q) = %q, %v; want %q", tc.path, got, err, tc.want)
		}
	}
}

func TestMangle(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"foo.service", "foo.service"},
		{"/home", "home.mount"},
		{"/dev/sda", "dev-sda.device"},
		{"üxknürz.service", `\xc3\xbcxkn\xc3\xbcrz.service`},
		{"foobar-meh...waldi.service", "foobar-meh...waldi.service"},
		{"_____####----.....service", `_____\x23\x23\x23\x23----.....service`},
		{"_____##@;;;,,,##----.....service", `_____\x23\x23@\x3b\x3b\x3b\x2c\x2c\x2c\x23\x23----.....service`},
		{`xxx@@@@/////\\\\\yyy.service`, `xxx@@@@-----\\\\\yyy.service`},
		{"", ""},
	} {
		got, _, err := Mangle(tc.in)
		if tc.want == "" {
			if err == nil {
				t.Errorf("Mangle(%q) = %q, want EINVAL", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("Mangle(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestPathUnescape(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"foo", "/foo"},
		{"foo-bar", "/foo/bar"},
		{"foo-.bar", "/foo/.bar"},
		{"foo-bar-baz", "/foo/bar/baz"},
		{`foo-bar\x2dbaz`, "/foo/bar-baz"},
		{"-", "/"},
		{"--", ""}, {"-foo-bar", ""}, {"foo--bar", ""}, {"foo-bar-", ""},
		{".-bar", ""}, {"foo-..", ""}, {"", ""}, {`foo-bar\x00baz`, ""},
	} {
		got, err := PathUnescape(tc.in)
		if tc.want == "" {
			if err == nil {
				t.Errorf("PathUnescape(%q) = %q, want EINVAL", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("PathUnescape(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestTemplateAndInstance(t *testing.T) {
	if got, err := ReplaceInstance("foo@.service", "bar"); err != nil || got != "foo@bar.service" {
		t.Errorf("ReplaceInstance = %q, %v", got, err)
	}
	if got, err := TemplateOf("foo@bar.service"); err != nil || got != "foo@.service" {
		t.Errorf("TemplateOf = %q, %v", got, err)
	}
	if inst, ok, err := InstanceOf("foo@bar.service"); err != nil || !ok || inst != "bar" {
		t.Errorf("InstanceOf = %q %v %v", inst, ok, err)
	}
	for _, bad := range []string{"@foo.service", "foo@.nope", "foo", "foo.service.x"} {
		if IsValid(bad, Any) {
			t.Errorf("IsValid(%q)", bad)
		}
	}
}
