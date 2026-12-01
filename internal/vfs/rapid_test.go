package vfs

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

func TestRapid(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"modinfo.lua":         []byte("return {name='x'}"),
		"Units/ArmBots/a.lua": []byte("return {}"),
	}
	var idx bytes.Buffer
	for name, data := range files {
		sum := md5.Sum(data)
		h := hex.EncodeToString(sum[:])
		p := filepath.Join(dir, "pool", h[:2], h[2:]+".gz")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, gz(data), 0o644)
		idx.WriteByte(byte(len(name)))
		idx.WriteString(name)
		idx.Write(sum[:])
		var b4 [4]byte
		binary.BigEndian.PutUint32(b4[:], crc32.ChecksumIEEE(data))
		idx.Write(b4[:])
		binary.BigEndian.PutUint32(b4[:], uint32(len(data)))
		idx.Write(b4[:])
	}
	os.MkdirAll(filepath.Join(dir, "packages"), 0o755)
	sdp := filepath.Join(dir, "packages", "abc.sdp")
	os.WriteFile(sdp, gz(idx.Bytes()), 0o644)
	fs := New()
	if err := fs.Mount(sdp); err != nil {
		t.Fatal(err)
	}
	d, err := fs.Read("units/armbots/A.LUA")
	if err != nil || string(d) != "return {}" {
		t.Fatalf("read: %v %q", err, d)
	}
	if !fs.Exists("MODINFO.lua") {
		t.Fatal("modinfo missing")
	}
}
