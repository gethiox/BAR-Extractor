package main

import (
	"flag"
	"fmt"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/game"
)

func cmdList(args []string) error {
	var c commonFlags
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	c.register(fs)
	factions := fs.String("factions", "all", "factions to list")
	fs.Parse(args)
	vf, err := c.openGame()
	if err != nil {
		return err
	}
	g, err := game.Load(vf)
	if err != nil {
		return err
	}
	fac := map[string]bool{}
	if *factions != "all" {
		for _, f := range splitList(*factions) {
			fac[f] = true
		}
	}
	n := 0
	for _, u := range g.SortedUnits(fac) {
		script := u.Script
		if i := strings.LastIndex(script, "."); i >= 0 {
			script = script[i+1:]
		}
		model := "-"
		if u.Object != "" {
			model = u.Object
		}
		fmt.Printf("%-24s %-6s %-4s %-28s %s\n", u.Name, u.Faction, script, u.HumanName, model)
		n++
	}
	fmt.Printf("%d units\n", n)
	return nil
}
