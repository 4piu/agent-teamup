//go:build windows

// testcore is a model-free executable for Windows adapter tests.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "version" || os.Args[2] != "--json" {
		os.Exit(1)
	}
	fmt.Println(`{"name":"teamup","version":"test","commit":"test","build_time":"test"}`)
}
