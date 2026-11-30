// Command piri-lsp is a language server for piri packages. Editors start
// it and talk to it over stdin and stdout (the Language Server Protocol).
// It is a separate binary from the piri CLI.
package main

import (
	"fmt"
	"os"

	"piri.dev/piri/internal/lsp"
	"piri.dev/piri/internal/version"
)

func main() {
	for _, a := range os.Args[1:] {
		switch a {
		case "--version", "version":
			fmt.Println("piri-lsp", version.Version)
			return
		case "--stdio":
			// The default and only transport; accepted because editors pass it.
		default:
			fmt.Fprintf(os.Stderr, "usage: piri-lsp [--stdio | --version]\n\nA language server for piri packages, spoken over stdin and stdout.\n")
			os.Exit(2)
		}
	}
	if err := lsp.Serve(os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "piri-lsp:", err)
		os.Exit(1)
	}
}
