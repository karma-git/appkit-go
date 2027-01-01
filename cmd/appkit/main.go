package main

import (
	"fmt"
	"os"

	"github.com/karma-git/appkit-go/cmd/appkit/internal/pilot"
)

func main() {
	if err := pilot.Run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
