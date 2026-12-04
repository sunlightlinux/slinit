package main

import (
	"os"
	"os/signal"
	"syscall"
)

// heldFatalSignals receives the signals holdFatalSignals claims; never
// read (a full channel drops).
var heldFatalSignals = make(chan os.Signal, 1)

// holdFatalSignals claims, as PID 1, the signals whose Go default is to
// crash the process when someone sends them with kill(2).
//
// The kernel delivers a signal sent to PID 1 only when PID 1 has a
// handler for it, and the Go runtime has one for every signal, so
// `kill -ABRT 1` - the usual way to ask a Go program for its goroutine
// dump - and likewise SIGSYS, SIGTRAP, SIGSTKFLT, SIGILL, SIGSEGV,
// SIGBUS and SIGFPE ended PID 1: "Attempted to kill init!". With no
// handler of its own, dinit is never even sent them.
//
// Only a sent signal is affected: one raised by a fault in slinit's own
// code is still a panic (os/signal: Notify has no effect on synchronous
// signals). A caught signal is reset to the default at exec, so services
// get the default as before.
func holdFatalSignals(pid1 bool) {
	if !pid1 {
		return
	}
	signal.Notify(heldFatalSignals, syscall.SIGABRT, syscall.SIGSYS, syscall.SIGTRAP,
		syscall.SIGSTKFLT, syscall.SIGILL, syscall.SIGSEGV, syscall.SIGBUS, syscall.SIGFPE)
}
