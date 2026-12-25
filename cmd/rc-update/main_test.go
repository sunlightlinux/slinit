package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTranslate_Add_Default(t *testing.T) {
	out, err := translate([]string{"add", "nginx"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	want := []string{"--from", "runlevel-default", "enable", "nginx"}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("got %v, want %v", out, want)
	}
}

func TestTranslate_Add_ExplicitRunlevel(t *testing.T) {
	out, err := translate([]string{"add", "nginx", "boot"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	want := []string{"--from", "runlevel-boot", "enable", "nginx"}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("got %v, want %v", out, want)
	}
}

func TestTranslate_Del_MapsToDisable(t *testing.T) {
	out, err := translate([]string{"del", "nginx", "default"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	want := []string{"--from", "runlevel-default", "disable", "nginx"}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("got %v, want %v", out, want)
	}

	// `delete` is an accepted alias of `del`.
	out, err = translate([]string{"delete", "nginx", "default"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("delete → %v, want %v", out, want)
	}
}

func TestTranslate_Show(t *testing.T) {
	out, err := translate([]string{"show"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	want := []string{"graph", "runlevel-default"}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("show → %v, want %v", out, want)
	}

	out, err = translate([]string{"show", "boot"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	want = []string{"graph", "runlevel-boot"}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("show boot → %v, want %v", out, want)
	}
}

func TestTranslate_UpdateIsNoop(t *testing.T) {
	if _, err := translate([]string{"update"}); err != errNoop {
		t.Errorf("update err=%v, want errNoop", err)
	}
	if _, err := translate([]string{"-u"}); err != errNoop {
		t.Errorf("-u err=%v, want errNoop", err)
	}
}

func TestTranslate_Help(t *testing.T) {
	for _, a := range []string{"", "--help", "-h"} {
		var argv []string
		if a != "" {
			argv = []string{a}
		}
		if _, err := translate(argv); err != errHelp {
			t.Errorf("translate(%q) err=%v, want errHelp", a, err)
		}
	}
}

func TestTranslate_Add_MissingService(t *testing.T) {
	if _, err := translate([]string{"add"}); err == nil {
		t.Error("add with no args should error")
	}
}

func TestTranslate_Add_TooManyArgs(t *testing.T) {
	if _, err := translate([]string{"add", "a", "b", "c"}); err == nil {
		t.Error("add with 3 args should error")
	}
}

func TestTranslate_Add_InvalidNames(t *testing.T) {
	if _, err := translate([]string{"add", "bad/name", "default"}); err == nil {
		t.Error("service with / should be rejected")
	}
	if _, err := translate([]string{"add", "nginx", "bad/level"}); err == nil {
		t.Error("runlevel with / should be rejected")
	}
}

// "rc-update stop foo" went to slinitctl, which stopped foo.
func TestTranslate_UnknownVerbIsRefused(t *testing.T) {
	for _, verb := range []string{"stop", "shutdown", "future-verb", "--system", ""} {
		if out, err := translate([]string{verb, "foo"}); err == nil {
			t.Errorf("rc-update %s foo becomes slinitctl %q", verb, out)
		}
	}
}

func TestSeveralRunlevels(t *testing.T) {
	all, err := translateAll([]string{"add", "web", "boot", "default"})
	want := [][]string{
		{"--from", "runlevel-boot", "enable", "web"},
		{"--from", "runlevel-default", "enable", "web"},
	}
	if err != nil || !reflect.DeepEqual(all, want) {
		t.Errorf("got %q, %v; want %q", all, err, want)
	}
	if _, err := translateAll([]string{"add", "web", "boot", "bad/level"}); err == nil {
		t.Error("a bad name after a good one was accepted")
	}

	// All are looked at before the first is changed. The service "gone" and
	// the runlevel bad do not exist; web is not in b.
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	stub := filepath.Join(dir, "slinitctl")
	if err := os.WriteFile(stub, []byte(`#!/bin/sh
if [ "$1" = query-name ]; then
	case $2 in runlevel-bad|gone) exit 3;; esac
	exit 0
fi
echo "$2 $3" >> `+log+`
[ "$2" != runlevel-b ] || exit 1
`), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := slinitctlBin
	t.Cleanup(func() { slinitctlBin = orig })
	slinitctlBin = stub
	for _, tc := range []struct {
		args []string
		code int
		ran  string
	}{
		{[]string{"add", "web", "a", "c"}, 0, "runlevel-a enable\nrunlevel-c enable\n"},
		{[]string{"del", "web", "b", "c"}, 1, "runlevel-b disable\nrunlevel-c disable\n"},
		{[]string{"add", "web", "bad", "a", "c"}, 3, ""},
		{[]string{"del", "web", "a", "bad"}, 3, ""},
		{[]string{"add", "gone", "a", "c"}, 3, ""},
		{[]string{"del", "gone", "a", "c"}, 0, "runlevel-a disable\nrunlevel-c disable\n"},
	} {
		os.Remove(log)
		code := run(tc.args, os.Stdout, os.Stderr)
		if got, _ := os.ReadFile(log); code != tc.code || string(got) != tc.ran {
			t.Errorf("%q: exit %d, ran %q; want %d, %q", tc.args, code, got, tc.code, tc.ran)
		}
	}
}

func TestRunlevelService(t *testing.T) {
	if got := runlevelService("default"); got != "runlevel-default" {
		t.Errorf("got %q, want runlevel-default", got)
	}
	if got := runlevelService("nonetwork"); got != "runlevel-nonetwork" {
		t.Errorf("got %q, want runlevel-nonetwork", got)
	}
}

// A name that starts with "-" would reach slinitctl as one of its
// options. It is refused for the service and for the runlevel.
func TestTranslate_RefusesNamesThatLookLikeOptions(t *testing.T) {
	for _, argv := range [][]string{
		{"add", "--version"},
		{"add", "nginx", "-x"},
		{"del", "-v"},
		{"show", "-v"},
		{"show", "--all"},
	} {
		if out, err := translate(argv); err == nil {
			t.Errorf("translate(%q) = %q, want an error", argv, out)
		}
	}
}
