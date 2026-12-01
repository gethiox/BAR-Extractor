// Package replay reads Recoil/Spring demo files (.sdfz), drives the headless
// engine to re-simulate them and turns the recorded state into Blender
// animation.
package replay

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Demo is the parsed header and start script of a demo file.
type Demo struct {
	Path         string
	Engine       string
	GameID       [16]byte
	UnixTime     uint64
	GameTime     int // seconds of game time
	WallTime     int
	Script       string
	Game         string // archive name, e.g. "Beyond All Reason test-31740-57a02af"
	Map          string
	Teams        []Team
	Players      []Player
	AllyTeams    int
	StartPosType int
	ModOptions   map[string]string
}

type Team struct {
	ID       int
	Ally     int
	Side     string
	Leader   int
	Color    [3]float64
	HasColor bool
	AI       string
}

type Player struct {
	ID        int
	Name      string
	Team      int
	Spectator bool
}

// ReadDemo reads the header of a .sdfz (gzip) or raw .sdf file.
func ReadDemo(path string) (*Demo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	var magic [2]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	if magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	// header is small; the script follows directly after it
	head := make([]byte, 352)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, fmt.Errorf("demo header: %w", err)
	}
	if !bytes.HasPrefix(head, []byte("spring demofile")) {
		return nil, fmt.Errorf("%s: not a demo file", path)
	}
	le := binary.LittleEndian
	version := int32(le.Uint32(head[16:]))
	headerSize := int(int32(le.Uint32(head[20:])))
	if version < 4 || headerSize < 352 {
		return nil, fmt.Errorf("unsupported demo version %d (header %d)", version, headerSize)
	}
	d := &Demo{Path: path}
	d.Engine = cstr(head[24:280])
	copy(d.GameID[:], head[280:296])
	d.UnixTime = le.Uint64(head[296:])
	scriptSize := int(int32(le.Uint32(head[304:])))
	d.GameTime = int(int32(le.Uint32(head[312:])))
	d.WallTime = int(int32(le.Uint32(head[316:])))
	if headerSize > 352 {
		if _, err := io.CopyN(io.Discard, r, int64(headerSize-352)); err != nil {
			return nil, err
		}
	}
	script := make([]byte, scriptSize)
	if _, err := io.ReadFull(r, script); err != nil {
		return nil, fmt.Errorf("demo script: %w", err)
	}
	d.Script = strings.TrimRight(string(script), "\x00")
	d.parseScript()
	return d, nil
}

func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// section is one [name]{...} block of the start script.
type section struct {
	name  string
	kv    map[string]string
	child []*section
}

var tokRe = regexp.MustCompile(`\[([^\]]+)\]|\{|\}|([^=;\{\}\[\]\n]+)=([^;]*);`)

func parseSections(s string) *section {
	root := &section{kv: map[string]string{}}
	stack := []*section{root}
	var pending string
	for _, m := range tokRe.FindAllStringSubmatch(s, -1) {
		switch {
		case m[1] != "":
			pending = strings.ToLower(strings.TrimSpace(m[1]))
		case m[0] == "{":
			sec := &section{name: pending, kv: map[string]string{}}
			top := stack[len(stack)-1]
			top.child = append(top.child, sec)
			stack = append(stack, sec)
		case m[0] == "}":
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		default:
			k := strings.ToLower(strings.TrimSpace(m[2]))
			stack[len(stack)-1].kv[k] = strings.TrimSpace(m[3])
		}
	}
	return root
}

func (d *Demo) parseScript() {
	root := parseSections(d.Script)
	var game *section
	for _, c := range root.child {
		if c.name == "game" {
			game = c
		}
	}
	if game == nil {
		return
	}
	d.Game = game.kv["gametype"]
	d.Map = game.kv["mapname"]
	d.AllyTeams, _ = strconv.Atoi(game.kv["numallyteams"])
	d.StartPosType, _ = strconv.Atoi(game.kv["startpostype"])
	ais := map[int]string{}
	for _, c := range game.child {
		switch {
		case c.name == "modoptions":
			d.ModOptions = c.kv
		case strings.HasPrefix(c.name, "team"):
			id, err := strconv.Atoi(c.name[4:])
			if err != nil {
				continue
			}
			t := Team{ID: id, Side: c.kv["side"]}
			t.Ally, _ = strconv.Atoi(c.kv["allyteam"])
			t.Leader, _ = strconv.Atoi(c.kv["teamleader"])
			if col := strings.Fields(c.kv["rgbcolor"]); len(col) == 3 {
				for i := range col {
					t.Color[i], _ = strconv.ParseFloat(col[i], 64)
				}
				t.HasColor = true
			}
			d.Teams = append(d.Teams, t)
		case strings.HasPrefix(c.name, "player"):
			id, err := strconv.Atoi(c.name[6:])
			if err != nil {
				continue
			}
			p := Player{ID: id, Name: c.kv["name"]}
			p.Team, _ = strconv.Atoi(c.kv["team"])
			p.Spectator = c.kv["spectator"] == "1"
			d.Players = append(d.Players, p)
		case strings.HasPrefix(c.name, "ai"):
			team, _ := strconv.Atoi(c.kv["team"])
			ais[team] = c.kv["shortname"]
		}
	}
	sort.Slice(d.Teams, func(i, j int) bool { return d.Teams[i].ID < d.Teams[j].ID })
	sort.Slice(d.Players, func(i, j int) bool { return d.Players[i].ID < d.Players[j].ID })
	for i := range d.Teams {
		d.Teams[i].AI = ais[d.Teams[i].ID]
	}
}

// TeamPlayers returns the non-spectator player names of a team.
func (d *Demo) TeamPlayers(team int) []string {
	var out []string
	for _, p := range d.Players {
		if !p.Spectator && p.Team == team {
			out = append(out, p.Name)
		}
	}
	return out
}

// Duration formats the game length as m:ss.
func (d *Demo) Duration() string {
	return fmt.Sprintf("%d:%02d", d.GameTime/60, d.GameTime%60)
}

func gzipReader(r io.Reader) (io.Reader, error) { return gzip.NewReader(r) }
