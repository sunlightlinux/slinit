package util

import "testing"

func TestCEscape(t *testing.T) {
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	for in, want := range map[string]string{
		"alice":        "alice",
		`DOM\bob`:      `DOM\\bob`,
		"a'b\"c\n\x01": `a\'b\"c\n\001`,
		"ionuț":        `ionu\310\233`,
		string(all):    CEscape(string(all)),
	} {
		got := CEscape(in)
		if got != want {
			t.Errorf("CEscape(%q) = %q, want %q", in, got, want)
		}
		if back, ok := CUnescape(got); !ok || back != in {
			t.Errorf("CUnescape(%q) = %q, %v, want %q", got, back, ok, in)
		}
	}
	for _, bad := range []string{`a\`, `\q`, `\12`, `\400`, `\089`, `\057`, "a'b", "ț"} {
		if got, ok := CUnescape(bad); ok {
			t.Errorf("CUnescape(%q) = %q, which CEscape does not write so", bad, got)
		}
	}
}
