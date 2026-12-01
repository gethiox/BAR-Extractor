// Command BAR-Extractor extracts Beyond All Reason units, buildings, wrecks and
// maps into Blender .blend files.
package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
)

// version is set at release build time with
// -ldflags "-X main.version=v1.2.3 -X main.commit=abc1234".
var (
	version = ""
	commit  = ""
)

const usage = `BAR-Extractor %s - Beyond All Reason asset extractor for Blender

Usage:
  BAR-Extractor units   [flags]   export units/buildings (+ wrecks) to .blend files
  BAR-Extractor map     [flags]   export a map (.sd7/.sdz/.sdd) to a .blend file
  BAR-Extractor list    [flags]   list units found in the game data
  BAR-Extractor replay  [flags]   re-simulate a replay (.sdfz) and bake the battle into an animated .blend
  BAR-Extractor version           print the version
  BAR-Extractor help              show this help

Run "BAR-Extractor <command> -h" for the flags of a command.
`

// versionString is the release tag, or for "go install"/local builds the
// module version and VCS revision Go recorded in the binary.
func versionString() string {
	v, c, dirty := version, commit, false
	if bi, ok := debug.ReadBuildInfo(); ok {
		// a tagged "go install ...@v1.2.3" build; local builds get a
		// pseudo-version (v0.0.0-<date>-<hash>), shown as "dev" + revision
		if mv := bi.Main.Version; v == "" && mv != "" && mv != "(devel)" && !isPseudo(mv) {
			v = mv
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if c == "" {
					c = s.Value
				}
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
	}
	if v == "" {
		v = "dev"
	}
	if len(c) > 7 {
		c = c[:7]
	}
	if c != "" {
		if dirty {
			c += "-dirty"
		}
		return fmt.Sprintf("%s (%s)", v, c)
	}
	return v
}

func isPseudo(v string) bool {
	return strings.Count(strings.SplitN(v, "+", 2)[0], "-") >= 2 || strings.Contains(v, "+dirty")
}

func main() {
	if len(os.Args) < 2 {
		fmt.Printf(usage, versionString())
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
	case "version", "--version", "-v":
		fmt.Println("BAR-Extractor", versionString())
		return
	case "help", "-h", "--help":
		fmt.Printf(usage, versionString())
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n"+usage, os.Args[1], versionString())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
