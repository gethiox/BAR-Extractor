package main

import (
	"fmt"
	"os"

	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

func main() {
	s, err := vfs.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	d, err := s.Read(vfs.Normalize(os.Args[2]))
	if err != nil {
		panic(err)
	}
	os.Stdout.Write(d)
	fmt.Fprintln(os.Stderr)
}
