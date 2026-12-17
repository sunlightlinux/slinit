package service

import (
	"maps"
	"slices"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	env := []string{"A=global", "B=1", "A=file", "C=2"}
	over := map[string]string{"A": "dir", "C": "", "D": "4"}
	if got, want := mergeEnv(slices.Clone(env), maps.Clone(over), true), []string{"B=1", "A=dir", "D=4"}; !slices.Equal(got, want) {
		t.Errorf("env-dir: %q, want %q", got, want)
	}
	if got, want := mergeEnv(slices.Clone(env), maps.Clone(over), false), []string{"B=1", "A=dir", "C=", "D=4"}; !slices.Equal(got, want) {
		t.Errorf("env-generator: %q, want %q", got, want)
	}
}
