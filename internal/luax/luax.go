// Package luax wraps gopher-lua with helpers to evaluate Spring content
// Lua files (unit defs, feature defs, mapinfo, featureplacer configs) in
// a lightly stubbed environment and convert results to Go values.
package luax

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	lua "github.com/yuin/gopher-lua"

	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

// Table is a converted Lua table. Keys are lower-cased strings for
// string keys (Spring convention) and decimal strings for numeric keys.
type Table map[string]any

// NewState creates a Lua state with Spring/VFS stubs bound to fs.
func NewState(fs *vfs.FS) *lua.LState {
	L := lua.NewState(lua.Options{SkipOpenLibs: false})
	installStubs(L, fs)
	return L
}

// stubTable returns a table whose missing fields are themselves stubs
// that can be indexed further or called (returning nil), so unknown
// engine APIs like Spring.Utilities.Foo(...) do not abort evaluation.
func stubTable(L *lua.LState) *lua.LTable {
	t := L.NewTable()
	mt := L.NewTable()
	mt.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
		s := stubTable(L)
		if tt, ok := L.Get(1).(*lua.LTable); ok {
			tt.RawSet(L.Get(2), s)
		}
		L.Push(s)
		return 1
	}))
	mt.RawSetString("__call", L.NewFunction(func(L *lua.LState) int { return 0 }))
	L.SetMetatable(t, mt)
	return t
}

var (
	modOptMu   sync.Mutex
	modOptions map[*vfs.FS]map[string]lua.LValue
)

// modOptionDefaults evaluates modoptions.lua once and returns key->def.
func modOptionDefaults(fs *vfs.FS) map[string]lua.LValue {
	modOptMu.Lock()
	defer modOptMu.Unlock()
	if modOptions == nil {
		modOptions = map[*vfs.FS]map[string]lua.LValue{}
	}
	if d, ok := modOptions[fs]; ok {
		return d
	}
	d := map[string]lua.LValue{}
	modOptions[fs] = d
	data, err := fs.Read("modoptions.lua")
	if err != nil {
		return d
	}
	L := lua.NewState()
	defer L.Close()
	installStubs(L, fs)
	loadingModOptions = true
	defer func() { loadingModOptions = false }()
	if err := L.DoString(string(data)); err != nil {
		return d
	}
	t, ok := L.Get(-1).(*lua.LTable)
	if !ok {
		return d
	}
	t.ForEach(func(_, v lua.LValue) {
		o, ok := v.(*lua.LTable)
		if !ok {
			return
		}
		key := strings.ToLower(lua.LVAsString(o.RawGetString("key")))
		def := o.RawGetString("def")
		if key == "" || def == lua.LNil {
			return
		}
		// Spring passes mod options to Lua as strings
		switch dv := def.(type) {
		case lua.LBool:
			if dv {
				d[key] = lua.LString("1")
			} else {
				d[key] = lua.LString("0")
			}
		case lua.LNumber, lua.LString:
			d[key] = lua.LString(lua.LVAsString(dv))
		}
	})
	return d
}

var loadingModOptions bool

func installStubs(L *lua.LState, fs *vfs.FS) {
	spring := stubTable(L)
	spring.RawSetString("GetModOptions", L.NewFunction(func(L *lua.LState) int {
		t := L.NewTable()
		if !loadingModOptions {
			for k, v := range modOptionDefaults(fs) {
				t.RawSetString(k, v)
			}
		}
		L.Push(t)
		return 1
	}))
	spring.RawSetString("GetMapOptions", L.NewFunction(func(L *lua.LState) int {
		L.Push(L.NewTable())
		return 1
	}))
	spring.RawSetString("GetTeamList", L.NewFunction(func(L *lua.LState) int {
		L.Push(L.NewTable())
		return 1
	}))
	spring.RawSetString("GetConfigInt", L.NewFunction(func(L *lua.LState) int {
		L.Push(L.Get(2))
		return 1
	}))
	spring.RawSetString("Echo", L.NewFunction(func(L *lua.LState) int { return 0 }))
	spring.RawSetString("Log", L.NewFunction(func(L *lua.LState) int { return 0 }))
	spring.RawSetString("GetGameRulesParam", L.NewFunction(func(L *lua.LState) int { return 0 }))
	L.SetGlobal("Spring", spring)
	L.SetGlobal("BAR", stubTable(L))
	gameT := stubTable(L)
	gameT.RawSetString("gameSpeed", lua.LNumber(30))
	gameT.RawSetString("squareSize", lua.LNumber(8))
	gameT.RawSetString("mapSquareSize", lua.LNumber(8))
	gameT.RawSetString("armorTypes", L.NewTable())
	L.SetGlobal("Game", gameT)

	vfsT := stubTable(L)
	include := func(L *lua.LState) int {
		p := L.CheckString(1)
		data, err := fs.Read(p)
		if err != nil {
			L.RaiseError("VFS.Include: %s", err.Error())
			return 0
		}
		fn, err := L.Load(strings.NewReader(string(data)), p)
		if err != nil {
			L.RaiseError("VFS.Include %s: %s", p, err.Error())
			return 0
		}
		if env, ok := L.Get(2).(*lua.LTable); ok {
			fn.Env = env
		}
		top := L.GetTop()
		L.Push(fn)
		L.Call(0, lua.MultRet)
		return L.GetTop() - top
	}
	vfsT.RawSetString("Include", L.NewFunction(include))
	vfsT.RawSetString("LoadFile", L.NewFunction(func(L *lua.LState) int {
		data, err := fs.Read(L.CheckString(1))
		if err != nil {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LString(data))
		return 1
	}))
	vfsT.RawSetString("FileExists", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LBool(fs.Exists(L.CheckString(1))))
		return 1
	}))
	dirList := func(L *lua.LState) int {
		dir := L.CheckString(1)
		pat := L.OptString(2, "*")
		t := L.NewTable()
		suffix := strings.TrimPrefix(strings.ToLower(pat), "*")
		for _, f := range fs.List(dir, "") {
			rest := strings.TrimPrefix(f, vfs.Normalize(dir)+"/")
			if strings.Contains(rest, "/") {
				continue
			}
			if suffix == "" || strings.HasSuffix(f, suffix) {
				t.Append(lua.LString(f))
			}
		}
		L.Push(t)
		return 1
	}
	vfsT.RawSetString("DirList", L.NewFunction(dirList))
	vfsT.RawSetString("SubDirs", L.NewFunction(func(L *lua.LState) int {
		L.Push(L.NewTable())
		return 1
	}))
	for _, k := range []string{"RAW", "MOD", "MAP", "BASE", "ZIP", "RAW_FIRST", "MOD_BASE", "ZIP_FIRST", "MAP_BASE", "GAME"} {
		vfsT.RawSetString(k, lua.LString(k))
	}
	L.SetGlobal("VFS", vfsT)

	// helpers used by BAR content
	L.SetGlobal("include", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LNil)
		return 1
	}))
	tbl := L.GetGlobal("table").(*lua.LTable)
	tbl.RawSetString("merge", L.NewFunction(func(L *lua.LState) int {
		out := L.NewTable()
		var merge func(dst, src *lua.LTable)
		merge = func(dst, src *lua.LTable) {
			src.ForEach(func(k, v lua.LValue) {
				if st, ok := v.(*lua.LTable); ok {
					d, ok := dst.RawGet(k).(*lua.LTable)
					if !ok {
						d = L.NewTable()
						dst.RawSet(k, d)
					}
					merge(d, st)
				} else {
					dst.RawSet(k, v)
				}
			})
		}
		for i := 1; i <= L.GetTop(); i++ {
			if t, ok := L.Get(i).(*lua.LTable); ok {
				merge(out, t)
			}
		}
		L.Push(out)
		return 1
	}))
	tbl.RawSetString("copy", L.NewFunction(func(L *lua.LState) int {
		var cp func(t *lua.LTable) *lua.LTable
		cp = func(t *lua.LTable) *lua.LTable {
			o := L.NewTable()
			t.ForEach(func(k, v lua.LValue) {
				if st, ok := v.(*lua.LTable); ok {
					o.RawSet(k, cp(st))
				} else {
					o.RawSet(k, v)
				}
			})
			return o
		}
		if t, ok := L.Get(1).(*lua.LTable); ok {
			L.Push(cp(t))
		} else {
			L.Push(L.Get(1))
		}
		return 1
	}))
}

// EvalFile executes a Lua file from the VFS and returns its first
// return value converted to Go (or the named global if ret is empty).
func EvalFile(fs *vfs.FS, path string) (any, error) {
	data, err := fs.Read(path)
	if err != nil {
		return nil, err
	}
	return EvalString(fs, string(data), path)
}

func EvalString(fs *vfs.FS, src, name string) (val any, err error) {
	L := NewState(fs)
	defer L.Close()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("lua panic in %s: %v", name, r)
		}
	}()
	fn, err := L.Load(strings.NewReader(src), name)
	if err != nil {
		return nil, err
	}
	L.Push(fn)
	if err := L.PCall(0, 1, nil); err != nil {
		return nil, err
	}
	return ToGo(L.Get(-1)), nil
}

// ToGo converts a Lua value to Go: tables become Table, numbers float64.
func ToGo(v lua.LValue) any {
	return toGo(v, 0)
}

func toGo(v lua.LValue, depth int) any {
	switch t := v.(type) {
	case lua.LBool:
		return bool(t)
	case lua.LNumber:
		return float64(t)
	case lua.LString:
		return string(t)
	case *lua.LTable:
		if depth > 32 {
			return nil
		}
		out := Table{}
		t.ForEach(func(k, val lua.LValue) {
			var key string
			switch kk := k.(type) {
			case lua.LString:
				key = strings.ToLower(string(kk))
			case lua.LNumber:
				key = lua.LVAsString(kk)
			default:
				return
			}
			if _, isFn := val.(*lua.LFunction); isFn {
				return
			}
			out[key] = toGo(val, depth+1)
		})
		return out
	}
	return nil
}

// ---------------------------------------------------------------- accessors

func (t Table) Str(k string) string {
	switch v := t[strings.ToLower(k)].(type) {
	case string:
		return v
	case float64:
		return lua.LVAsString(lua.LNumber(v))
	case bool:
		if v {
			return "true"
		}
		return "false"
	}
	return ""
}

func (t Table) Num(k string, def float64) float64 {
	switch v := t[strings.ToLower(k)].(type) {
	case float64:
		return v
	case string:
		var f float64
		if _, err := fmt.Sscan(v, &f); err == nil {
			return f
		}
	case bool:
		if v {
			return 1
		}
		return 0
	}
	return def
}

func (t Table) Bool(k string) bool {
	switch v := t[strings.ToLower(k)].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		s := strings.ToLower(v)
		return s == "1" || s == "true" || s == "yes"
	}
	return false
}

func (t Table) Sub(k string) Table {
	if v, ok := t[strings.ToLower(k)].(Table); ok {
		return v
	}
	return Table{}
}

// Array returns numeric-keyed entries in order (1..n).
func (t Table) Array() []any {
	var keys []int
	for k := range t {
		var i int
		if _, err := fmt.Sscan(k, &i); err == nil && fmt.Sprint(i) == k {
			keys = append(keys, i)
		}
	}
	sort.Ints(keys)
	out := make([]any, 0, len(keys))
	for _, i := range keys {
		out = append(out, t[fmt.Sprint(i)])
	}
	return out
}

func (t Table) Keys() []string {
	out := make([]string, 0, len(t))
	for k := range t {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
