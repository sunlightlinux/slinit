package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// A wrapped script is run by the program and with the argument the kernel
// takes from its "#!" line, once the command is read back from the service
// file.
func FuzzInterpreter(f *testing.F) {
	for _, s := range []string{
		"#!/bin/sh", "#! /bin/bash -e \nx", "#!/usr/bin/env -S bash -e", "#!/bin/x \"a b\" 'c", `#!/bin/x $HOME $$ \z %n`,
		"#!/bin/x\t#y", "#!sh", "", "#!/bin/x a;b\r", "#!/bin/$x \xff", "#!/bin/x a\u00a0b\fc",
	} {
		f.Add(s, "/etc/sv/a/run")
	}
	f.Add("#!/bin/sh -x", `/etc/sv/a b$c"d'\e/run`)
	f.Fuzz(func(t *testing.T, script, path string) {
		if strings.ContainsAny(script+path, "\x00") || strings.ContainsAny(path, "\n\r") || path == "" {
			return
		}
		if strings.Contains(script, "sv") || strings.HasPrefix(script, "\x7fELF") {
			return // one that calls sv, or a program, may be run otherwise
		}
		got := interpreter(script)
		first, _, _ := strings.Cut(script, "\n")
		if want := kernelInterpreter(first); want != nil && len(first) < 256 && !strings.Contains(first, "\r") && !slices.Equal(got, want) {
			t.Fatalf("%q: %q, the kernel: %q", first, got, want)
		}
		command := interpreterCommand(script, path)
		desc, err := config.Parse(strings.NewReader("type = process\ncommand = "+command+"\n"), "x", "x")
		if err != nil {
			t.Fatalf("%q: command %q is refused: %v", first, command, err)
		}
		if want := append(got, path); !slices.Equal(desc.Command, want) {
			t.Fatalf("%q: command %q is read as %q, want %q", first, command, desc.Command, want)
		}
	})
}

// kernelInterpreter is load_script (fs/binfmt_script.c) for a line it reads
// whole, or nil if it names no absolute path.
func kernelInterpreter(line string) []string {
	if !strings.HasPrefix(line, "#!") {
		return nil
	}
	end := len(line)
	for end > 2 && (line[end-1] == ' ' || line[end-1] == '\t') {
		end--
	}
	i := 2
	for i < end && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	name := i
	for i < end && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	if name == end || line[name] != '/' {
		return nil
	}
	out := []string{line[name:i]}
	for i < end && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i < end {
		out = append(out, line[i:end])
	}
	return out
}
