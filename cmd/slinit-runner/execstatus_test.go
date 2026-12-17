package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

func TestExecStatusEnvMatches(t *testing.T) {
	if execStatusEnv != process.ExecStatusEnv {
		t.Errorf("runner reads %q, slinit sets %q", execStatusEnv, process.ExecStatusEnv)
	}
}
