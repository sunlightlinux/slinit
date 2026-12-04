package config

import "testing"

// ${VAR-default} and ${VAR+alt} take everything up to the closing brace as
// the operand, a ':' in it included (a URL, a host:port).
func TestExpandOperandWithColon(t *testing.T) {
	t.Setenv("HUNT_SET", "v")
	cases := []struct{ in, want string }{
		{"${HUNT_UNSET-http://proxy:3128}", "http://proxy:3128"},
		{"${HUNT_UNSET-127.0.0.1:80}", "127.0.0.1:80"},
		{"${HUNT_SET+a:b}", "a:b"},
		{"${HUNT_UNSET:-http://proxy:3128}", "http://proxy:3128"},
	}
	for _, c := range cases {
		if got := expandEnvVars(c.in, nil); got != c.want {
			t.Errorf("expandEnvVars(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
