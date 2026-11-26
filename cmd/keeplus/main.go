package main

import (
	"os"

	"auto-dba/internal/keepluscli"
)

func main() {
	os.Exit(keepluscli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
