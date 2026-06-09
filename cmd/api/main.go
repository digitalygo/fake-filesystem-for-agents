// Package main is the entrypoint for the virtual filesystem API server.
// Plan 1 bootstrap: compiles and runs but does not serve real API behavior yet.
package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run())
}

func run() int {
	fmt.Println("fake-filesystem api: Plan 1 bootstrap placeholder — not ready")
	return 0
}
