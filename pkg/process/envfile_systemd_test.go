package process

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadSystemdEnvFile(t *testing.T) {
	d := t.TempDir()
	for n, c := range map[string]string{
		"a.env": "OPTIONS=\"-u 0\"\n!clear\nX=1\n",
		"b.env": "X='2'\n",
		"c.txt": "X=3\n",
	} {
		if err := os.WriteFile(filepath.Join(d, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadSystemdEnvFile(filepath.Join(d, "a.env"))
	if want := map[string]string{"OPTIONS": "-u 0", "X": "1"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a.env: %v, %v, want %v", got, err, want)
	}
	got, err = ReadSystemdEnvFile(filepath.Join(d, "*.env"))
	if want := map[string]string{"OPTIONS": "-u 0", "X": "2"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("*.env: %v, %v, want %v", got, err, want)
	}
	for _, p := range []string{"none", "*.none"} {
		if _, err := ReadSystemdEnvFile(filepath.Join(d, p)); err == nil {
			t.Errorf("%s: no error", p)
		}
	}
}
