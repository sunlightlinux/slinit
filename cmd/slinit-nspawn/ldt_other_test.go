//go:build !amd64

package main

// TestSeccompDenies, which makes this call, runs on amd64 only.
const sysModifyLDT = ^uintptr(0)
