// Command barex extracts Beyond All Reason units, buildings, wrecks and
// maps into Blender .blend files.
package main

import (
	"fmt"
	"os"
)

const usage = `barex - Beyond All Reason asset extractor for Blender

Usage:
  barex units  [flags]   export units/buildings (+ wrecks) to .blend files
  barex map    [flags]   export a map (.sd7/.sdz/.sdd) to a .blend file
  barex list   [flags]   list units found in the game data
  barex replay [flags]   re-simulate a replay (.sdfz) and bake the battle into an animated .blend
  barex help             show this help

Run "barex <command> -h" for the flags of a command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "units", "unit":
		err = cmdUnits(os.Args[2:])
	case "map", "maps":
		err = cmdMap(os.Args[2:])
	case "replay":
		err = cmdReplay(os.Args[2:])
	case "list":
		err = cmdList(os.Args[2:])
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
