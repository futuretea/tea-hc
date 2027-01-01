//go:build headless

package main

import (
	"fmt"
	"os"
)

const buildVariant = "headless"

func runDesktopGUI() error {
	return fmt.Errorf("desktop GUI is disabled in headless builds; run 'tea-hc --help' for CLI & daemon commands (executable: %s)", os.Args[0])
}
