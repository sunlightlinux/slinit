//go:build ignore

package main

import "flag"

func main() {
	flag.String("name", "", "the name\nsecond line")
	flag.BoolVar(new(bool), "dry-run", false, "no writes")
	flag.Var(nil, "E", "short for setenv")
	_ = flag.NArg()
}
