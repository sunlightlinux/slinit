package main

import (
	"encoding/binary"
	"errors"
	"os"
	"strconv"
	"syscall"
)

// execStatusEnv is process.ExecStatusEnv, repeated so the runner does not
// link pkg/process; TestExecStatusEnvMatches keeps the two equal.
const execStatusEnv = "SLINIT_RUNNER_EXEC_STATUS_FD"

// takeExecStatus returns the descriptor slinit waits on for the outcome of
// the exec, or -1. It closes on exec, which says that the service runs, and
// the service does not see the variable.
func takeExecStatus() int {
	v, ok := os.LookupEnv(execStatusEnv)
	if !ok {
		return -1
	}
	os.Unsetenv(execStatusEnv)
	fd, err := strconv.Atoi(v)
	if err != nil || fd < 3 {
		return -1
	}
	syscall.CloseOnExec(fd)
	return fd
}

// reportExec tells slinit why the service does not run: the errno, or 0 and
// a text when there is none.
func reportExec(fd int, err error) bool {
	var errno syscall.Errno
	b := make([]byte, 4)
	if errors.As(err, &errno) {
		binary.LittleEndian.PutUint32(b, uint32(errno))
	} else {
		b = append(b, err.Error()...)
	}
	_, werr := syscall.Write(fd, b[:min(len(b), 4096)])
	return werr == nil
}
