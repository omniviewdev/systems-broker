//go:build windows

package main

import (
	"io"
	"os"
)

func main() {
	var payload [256]byte
	if _, err := io.ReadFull(os.Stdin, payload[:]); err != nil {
		_, _ = os.Stderr.WriteString("native echo did not receive 256 bytes\n")
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(payload[:]); err != nil {
		os.Exit(1)
	}
}
