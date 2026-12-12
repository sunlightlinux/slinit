package config

import (
	"strings"
	"testing"
)

// An empty `env-file =` cleared the setting up to 4.14 (EnvFile
// == ""). Since 4.15.0 it leaves a list of one empty path, and `+=` of
// an empty value adds one: slinit-check then reports
// `env-file "": stat : no such file or directory` for a description
// that names no file.
func TestEnvFileEmptyValueClears(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"reset", "env-file = /etc/a\nenv-file =\n", nil},
		{"empty-alone", "env-file =\n", nil},
		{"reset-then-add", "env-file = /etc/a\nenv-file =\nenv-file += /etc/b\n", []string{"/etc/b"}},
		{"empty-plus", "env-file = /etc/a\nenv-file +=\n", []string{"/etc/a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+tc.body), "a", "a")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(desc.EnvFiles, "|") != strings.Join(tc.want, "|") || len(desc.EnvFiles) != len(tc.want) {
				t.Errorf("EnvFiles = %q, want %q (an empty path is no file)", desc.EnvFiles, tc.want)
			}
		})
	}
}
