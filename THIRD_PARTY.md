# Vendored third-party code

`vendor/` contains unmodified copies (standard `go mod vendor`) of:

* `github.com/yuin/gopher-lua` v1.1.2 — Lua 5.1 VM in Go, MIT licence (`vendor/github.com/yuin/gopher-lua/LICENSE`)
* `github.com/ulikunitz/xz` v0.5.12 — LZMA/LZMA2 decoder, BSD-3-Clause (`vendor/github.com/ulikunitz/xz/LICENSE`)

so `go build` works offline.

`internal/anim/lus_framework.lua` is a headless adaptation of BAR's
`luarules/gadgets/unit_script.lua` (Tobi Vollebregt, GPL v2), and the COB
interpreter / piece animation code follows the Recoil engine sources (GPL v2).

## 7-Zip BCJ2 / x86 BCJ / delta filters

`internal/vfs/bcj.go` is a Go port of the branch-converter decoders from the
7-Zip LZMA SDK (`Bcj2Dec.c`, `Bra86.c`, by Igor Pavlov), which the SDK places in
the public domain. They are used to unpack Recoil engine builds (`.7z`).

## Replays

`BAR-Extractor replay` downloads and runs the Recoil engine (GPL-2.0+) and the replay's
game version from BAR's content servers at run time; nothing of either is
redistributed with BAR-Extractor. The recording widget (`internal/replay/recorder.lua`)
is BAR-Extractor's own code and is only installed into BAR-Extractor's private engine data
directory while a replay is being re-simulated.
