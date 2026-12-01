# BAR-Extractor — Beyond All Reason → Blender extractor

`BAR-Extractor` converts Beyond All Reason (BAR) content into native Blender `.blend` files:

* **Units & buildings** (S3O models): one armature-skinned mesh per unit with
  Cycles/Eevee materials that recreate BAR's unit shader (team colour, emission,
  metal/roughness, normal map, baked vertex AO).
* **Animations**, baked from the unit's own script (COB bytecode *and* Lua unit
  scripts): idle, move cycle, move stop, activate/deactivate (+ loops), build /
  build loop / build stop and one aim-and-fire action per weapon. Everything is
  stored as armature actions (bone keyframes), not object animation.
* **Wrecks and heaps** of every unit (separate, hidden collection in the unit file).
* **Optimized textures** (`--compact`): only the parts of the shared 4096² faction
  atlases that a unit's UVs actually use are packed into a small per-unit texture.
* **Replays** (`.sdfz`): the whole battle — or a time window / map area of it —
  re-simulated in the real engine and baked into an animated scene: every unit with
  its exact piece animation as bone keyframes, construction, deaths, wrecks,
  projectiles, beams, explosions, nano beams and shields. See [Replays](#replays).
* **Maps** (`.sd7` / `.sdz` / `.sdd`): terrain mesh from the heightmap, the full
  tile texture, specular map, detail normals and DNTS splat detail textures,
  underwater tint, water surface, skybox, sun, start positions, metal spots,
  geothermal vents and all map features (trees, rocks, wrecks) as collection
  instances.

Blender is only used as the final "writer": the Go program prepares everything
and runs a small embedded Python script inside `blender --background`.

## Requirements

* Blender **4.2 LTS or newer** (tested with 4.2 and 5.3) on `PATH`, in `$BLENDER`,
  or passed with `--blender`.
* BAR game content: a checkout of
  [Beyond-All-Reason](https://github.com/beyond-all-reason/Beyond-All-Reason)
  (or a `.sdd`), a `.sdz/.sd7` archive, a rapid package (`packages/*.sdp`), or
  simply your BAR **data directory** — BAR-Extractor then picks the installed
  `byar:test` version from the rapid index.

## Build

Prebuilt binaries for Linux, macOS and Windows are on the
[Releases](https://github.com/gethiox/BAR-Extractor/releases) page. To build it
yourself (Go 1.24+):

```sh
go install github.com/gethiox/BAR-Extractor/cmd/BAR-Extractor@latest
# or from a clone (no network needed, dependencies are vendored in vendor/):
go build -o BAR-Extractor ./cmd/BAR-Extractor
```

`BAR-Extractor version` prints the version it was built from.

Releases are made by GitHub Actions (`.github/workflows/release.yml`): pushing a
`v*` tag that points at a commit on `main` runs `go vet` and the tests, builds
all five platforms and creates a draft release with the binaries,
`SHA256SUMS` and notes generated from the commits. Review the draft, then
publish it.

## Usage

```sh
# every Armada, Cortex and Legion unit (+ wrecks) into ./bar_export/units/<faction>/<unit>.blend
BAR-Extractor units --game ~/.local/state/Beyond\ All\ Reason

# a few units, compact per-unit textures packed into the .blend, Cycles preset
BAR-Extractor units --game ~/src/Beyond-All-Reason --units armcom,corkorg,armpw --compact --engine cycles

# one catalog .blend per faction with all units laid out on shelves
BAR-Extractor units --game ~/src/Beyond-All-Reason --only catalog

# a map (path or name found in the data dir); --game adds BAR wrecks/units,
# --content adds feature sets the map depends on (e.g. BAR's "mapfeatures")
BAR-Extractor map --game ~/src/Beyond-All-Reason --content ~/src/mapfeatures maps/hooked_1.1.1.sd7

BAR-Extractor list --game ~/src/Beyond-All-Reason --factions leg
```

Run `BAR-Extractor units -h` / `BAR-Extractor map -h` for all flags. The most useful ones:

| flag | meaning |
|---|---|
| `--factions arm,cor,leg` | factions to export (`raptor`, `scav`, `other`, `all` too) |
| `--units a,b,c` | explicit unit names |
| `--compact` / `--padding 4` / `--pot` | optimized per-unit textures (packed into each .blend by default) |
| `--no-anims`, `--no-wrecks` | skip parts of the export |
| `--catalog`, `--only catalog` | per-faction overview files |
| `--scale 0.1` | Blender units per elmo (default: 1 elmo = 10 cm) |
| `--team-color 0054ff` | default team colour |
| `--aim-heading 45 --aim-pitch 10` | target direction used for the weapon actions |
| `--jobs N`, `--batch N` | parallel Blender processes / files per process |
| `--dry-run` | parse + bake everything, but do not run Blender (validation) |
| map: `--texture-level 0..3` | diffuse resolution (0 = 1 texel per elmo) |
| map: `--mesh-step N` | terrain mesh decimation |
| map: `--no-splats`, `--no-water`, `--no-features`, `--no-metal` | skip parts |

### Texture modes and disk usage

* default: every material references the shared faction atlases written once to
  `bar_export/textures/` (≈ 200 MB for everything, unit files are small).
* `--compact`: each unit (and each of its wrecks) gets its own packed texture
  set built from only the atlas regions its UVs use (typically 2–25 % of the
  atlas area). Files are self-contained but the total output is a few GB for all
  factions. Models whose packed texture would exceed 60 % of the atlas (or that
  use tiling UVs) keep referencing the shared atlas. Use `--pack-textures no` to
  keep the compact PNGs next to the .blend files instead.

## What you get in Blender

### Units

* Collection `<unit>` with an armature object `<unit>` (custom properties:
  BAR name, description, faction, model and script paths) and the skinned mesh
  `<unit>_mesh`.
* Bones are the S3O pieces with the original hierarchy, positioned at the piece
  origins and oriented like the model (local axes = model axes), so rotation
  channels map 1:1 to the script's turns. Rotation mode is `YXZ`, which is the
  engine's piece rotation order; translations/rotations are exact — the baked
  poses were verified vertex-by-vertex against a port of the engine transform.
* Pieces a script hides/shows get an extra `<piece>.vis` bone that is scaled to 0
  while the piece is hidden (muzzle flares, commander cosmetics, …), so
  visibility is armature-driven as well.
* Actions are named `<unit>|<action>`; every action is also on a muted NLA track.
  Looping actions (`idle`, `move`, `*_loop`) have Cycles modifiers (continuous
  spins use "repeat with offset"), so they can be played indefinitely. Scene FPS
  is 30, the engine's simulation rate.
* Material `BAR_<atlas>` (shared atlas) or `<unit>` (compact) uses the node group
  **BAR Unit Shader**; the team colour comes from the node group **BAR Team Color**
  — change it once to recolour every unit in the file.
* Wrecks/heaps are in the excluded collection `<unit> wrecks`.
* Each per-unit file has a camera, sun and world so it renders immediately
  (disable with `--no-scene`).

### Maps

* `terrain` mesh (quads split along the same diagonal the engine uses), material
  **BAR Terrain**: tile diffuse + detail/DNTS splats (diffuse alpha and normals),
  detail normal texture, specular → roughness, underwater absorption tint.
* `water` surface at height 0 when the map has water, sky panorama converted from
  the map's skybox cubemap, sun from the map lighting.
* Features as instances of collections in the excluded `feature library`.
* Empties for start positions (`bar_team`), metal spots (`metal`), geovents.
* `textures/` also contains `heightmap.png` (16-bit), `metalmap.png`, `minimap.png`.

## Replays

```sh
# what is in the replay
BAR-Extractor replay --info battle.sdfz

# find the big fights (fast headless pass, prints ready-made flags)
BAR-Extractor replay --scan battle.sdfz

# bake one battle: 90 seconds around a place on the map
BAR-Extractor replay --from 14:30 --to 16:00 --area 9700,5600,1500 battle.sdfz

# the entire game (big!) in 5-minute files
BAR-Extractor replay --split 5:00 battle.sdfz
```

A replay only contains the players' commands, so BAR-Extractor re-runs the game:

1. reads the replay header (engine version, game version, map, players);
2. downloads — once, into a cache (`--cache`, default: your user cache dir) — the
   exact **engine build** (`spring-headless`), the exact **game version** (through
   the engine's own `pr-downloader` and BAR's rapid servers) and the **map**.
   Existing BAR installs are used when found (`--bar-data`), and `--engine-dir`
   points at an already unpacked engine;
3. plays the replay in the **headless engine** with a recording widget that logs,
   every simulation frame (30 Hz), each unit's transform, the transform of every
   model piece (exactly what the engine draws, so animations are 1:1), build
   progress, builder targets, cloak/shield state, transports, all projectiles,
   and features (trees, rocks, wrecks) appearing and disappearing;
4. exports the units (and wrecks) of that game version and the map, and builds
   the scene in Blender.

Re-simulation runs at roughly real time for big 8v8 games (much faster early on);
recordings are cached, so baking another quality or effect setting is quick.

In Blender you get:

* one armature + mesh per unit life (`armpw.1234`), grouped in a collection per
  team with the replay's team colour; object transform as location +
  quaternion keys, pieces as bone location + euler keys (rotation mode `YXZ`, the
  engine's turn axes, so a turning piece animates on a single curve and spins stay
  linear). Units show up when they are created and vanish when they die.
* keys at the engine's 30 Hz, scene at **60 fps** (`--fps`), linear interpolation
  (`--interp bezier` for smoothed curves) — real curves, so you can slow any moment
  down or retime it freely.
* `--quality full|high|medium|low` drops keys that linear interpolation reproduces
  within a tolerance. `high` (default) stays within ~0.01 elmo of the engine.
* construction: the unit is cut off above its build progress with a glowing edge
  (object property `barex_build`), and green **nano beams** from the builder's nano
  piece to what it builds/repairs (orange: reclaim, blue: resurrect).
* **effects** (collection `Effects`): projectiles per weapon type (plasma shells,
  laser bolts, beam lasers, lightning, missiles, flames, bombs, torpedoes, debris),
  muzzle flashes, fireballs with smoke and point lights, beams and explosion size
  from the weapon definitions. Objects are pooled (reused), so even long battles
  stay at a few hundred effect objects.
* shields (fresnel sphere fading with shield power), cloaked units (transparent),
  and units that change owner switch to the new team's colour.
* features recorded from the game: trees and rocks disappear when reclaimed or
  destroyed, wrecks/heaps appear where units die.
* a `Replay Camera` tracking a `Camera Target` empty placed on the busiest fight
  of the window (or `--area`).

### Game-rendered videos

`--video` renders the window with the **real game client** instead of baking a
.blend: BAR's own unit shaders, particle effects (CEG), explosion and muzzle
lights, bloom, SSAO, shadows and distortion — the in-game look, frame-locked:

```sh
# default spectator view
BAR-Extractor replay --from 20:30 --to 20:40 --video fight.mp4 battle.sdfz
# a player's own camera (players' cameras are recorded in the replay)
BAR-Extractor replay --from 20:30 --to 20:40 --camera player:Leohvm --video fight.mp4 battle.sdfz
# a camera you animated in a baked replay scene
BAR-Extractor replay --from 20:30 --to 20:40 --camera "blend:fight.blend" --video fight.mp4 battle.sdfz
```

How it works: a capture widget pauses the replay, applies the graphics preset
(`--preset ultra`), switches the interface off and then steps the simulation
exactly one frame at a time (`singlestep` + the engine's video capture mode).
Every game frame is saved as an image — at 60 fps (`--fps`) a second, engine-
interpolated image half way to the next frame — so the video is perfectly timed
no matter how slow the rendering is. ffmpeg (on `PATH`) encodes the result; give
a folder name instead of `.mp4` to keep the PNG frames.

* `--camera blend:<file.blend>[:<camera>]` samples the scene camera (or the named
  one) of a scene baked by `BAR-Extractor replay` — animate it with Blender's tools, the
  game renders exactly that path (position, direction, lens/FOV).
* `--camera player:<name|id>` follows that player's camera broadcasts, smoothed.
* `--commands` draws the players' orders (a line from each unit to its target,
  coloured like in the game: move green, attack red, fight pink, build yellow…,
  fading out over a second), a ring where they clicked, and every player's
  cursor with their name. These are drawn on game time, so they look the same
  however slow the rendering is.
* `--preset low|medium|high|ultra|keep` picks BAR's graphics preset, and
  `--option id=value` (repeatable) sets single BAR options on top of it, using
  the ids from BAR's options menu (e.g. `--option shadowslider=4`).
* `--video-size 2560x1440`, `--warm` (seconds simulated before `--from` so smoke
  and fires are already burning), `--offscreen` (Linux: virtual X server; used
  automatically when there is no display), `--keep-temp` keeps the PNG frames.

With a GPU this runs at a few images per second; with software OpenGL (no GPU,
e.g. a server) it still works, at several seconds per image.

Useful flags:

| flag | meaning |
|---|---|
| `--from 12:00 --to 14:30` | time window (`m:ss`, `h:mm:ss`, or game frames: `21600f`) |
| `--area x,z,r` / `--region x1,z1,x2,z2` | only units in this map area (elmos; `--margin` extra) |
| `--quality` | key reduction (see above) |
| `--split 5:00` | bake the window as consecutive 5-minute `.blend` files (long games) |
| `--scan` | list the biggest battles with ready-made `--from/--to/--area` flags |
| `--fps 60`, `--interp linear\|bezier` | timing / curve shape |
| `--no-fx`, `--no-features`, `--no-map` | leave parts out |
| `--min-life 1` | skip units that live shorter than N seconds |
| `--record-only`, `--recording file.bxr` | split simulation and baking |
| `--texture-level` | map texture resolution (default 1 = half) |

Replays need the Recoil engine, which is published for **Linux and Windows
(x86-64)**; elsewhere build it yourself and pass `--engine-dir`. Requirements on
top of Blender: enough RAM for big games
(the headless engine needs ~5–6 GB for an 8v8; Blender ~3–4 GB for 12 minutes of
a 2000-unit game at `high`).

## Notes and limitations

* Death animations, CEG particle effects, tank tread texture scrolling, tree wind
  sway and grass are not reproduced. Replays: projectile/explosion visuals are
  approximations derived from the weapon definitions (not the game's CEG particle
  systems), and piece visibility is the unit's rest state (the engine's Lua API
  cannot read hidden pieces), so script-shown muzzle flares are replaced by
  BAR-Extractor's own muzzle flashes. Terrain deformation (craters) is not baked.
* Animations come from simulating the scripts headlessly, the simulated unit
  "moves" at its max speed, has full health and is fully built. Scripts with
  random idle variations produce one possible (non-looping) idle.
* One unit (`raptorartillery`) uses a Collada model and is skipped.
* Maps can depend on other archives for their feature models (e.g. `Map Helper v1`);
  BAR-Extractor looks for them in the BAR data directory (`games/`, `maps/`, rapid). If a
  feature set is missing, add it with `--content`.

## Development

* `tools/animcheck` prints engine-exact vertex positions for a unit action frame;
  `tools/cmpverts.py` compares them with Blender's evaluated mesh:
  ```sh
  go run ./tools/animcheck ~/src/Beyond-All-Reason armpw move_stop 3 > ref.json
  blender -b --python tools/cmpverts.py -- out/units/arm/armpw.blend move_stop 4 ref.json
  ```
* `tools/replaycheck` + `tools/replaycheck.py` check a baked replay against the
  recording (world-space piece positions at random units/frames):
  ```sh
  go run ./tools/replaycheck rec.bxr <first frame> <last frame> 500 > expect.json
  blender -b --python tools/replaycheck.py -- battle.blend expect.json
  ```
  `tools/recdump` prints recording statistics.
* `tools/render.py`, `tools/strip.py`: quick preview renders.
* `go test ./...` runs the VFS and rotation-conversion tests.
