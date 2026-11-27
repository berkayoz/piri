// Command piri is a Kubernetes package manager whose packages are Starlark.
package main

import (
	"os"

	"piri.dev/piri/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
}
