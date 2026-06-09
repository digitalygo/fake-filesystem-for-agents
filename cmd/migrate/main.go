// Package main is the entrypoint for the database migration runner.
// Plan 1 bootstrap: compiles and runs but does not execute real migrations yet.
package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run())
}

func run() int {
	fmt.Println("fake-filesystem migrate: Plan 1 bootstrap placeholder — no migrations to run")
	return 0
}
