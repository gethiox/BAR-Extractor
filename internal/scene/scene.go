// Package scene defines the intermediate scene description that the Go
// side produces and the embedded Blender Python builder consumes.
//
// Large arrays are written to a single binary blob file; the JSON
// manifest references them by offset/count.
package scene

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
)

type BlobRef struct {
	Off   int64  `json:"off"`
	Count int    `json:"count"` // number of scalar elements
	Type  string `json:"type"`  // f32 | u32 | i32 | u8
}

type Blob struct {
	f   *os.File
	w   *bufio.Writer
	off int64
}

func NewBlob(path string) (*Blob, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &Blob{f: f, w: bufio.NewWriterSize(f, 1<<20)}, nil
}

func (b *Blob) align() {
	for b.off%8 != 0 {
		b.w.WriteByte(0)
		b.off++
	}
}

func (b *Blob) F32(v []float32) BlobRef {
	b.align()
	r := BlobRef{Off: b.off, Count: len(v), Type: "f32"}
	var buf [4]byte
	for _, x := range v {
		binary.LittleEndian.PutUint32(buf[:], math.Float32bits(x))
		b.w.Write(buf[:])
	}
	b.off += int64(4 * len(v))
	return r
}

func (b *Blob) U32(v []uint32) BlobRef {
	b.align()
	r := BlobRef{Off: b.off, Count: len(v), Type: "u32"}
	var buf [4]byte
	for _, x := range v {
		binary.LittleEndian.PutUint32(buf[:], x)
		b.w.Write(buf[:])
	}
	b.off += int64(4 * len(v))
	return r
}

func (b *Blob) I32(v []int32) BlobRef {
	b.align()
	r := BlobRef{Off: b.off, Count: len(v), Type: "i32"}
	var buf [4]byte
	for _, x := range v {
		binary.LittleEndian.PutUint32(buf[:], uint32(x))
		b.w.Write(buf[:])
	}
	b.off += int64(4 * len(v))
	return r
}

func (b *Blob) Close() error {
	if err := b.w.Flush(); err != nil {
		return err
	}
	return b.f.Close()
}

// ---------------------------------------------------------------- manifest

type Manifest struct {
	Version     int          `json:"version"`
	Output      string       `json:"output"`
	BlobPath    string       `json:"blob"`
	Settings    Settings     `json:"settings"`
	Images      []Image      `json:"images"`
	Materials   []Material   `json:"materials"`
	Collections []Collection `json:"collections"`
	Objects     []*Object    `json:"objects"`
}

type Settings struct {
	FPS          int        `json:"fps"`
	PackTextures bool       `json:"pack_textures"`
	Engine       string     `json:"engine"` // CYCLES | EEVEE
	SetupScene   bool       `json:"setup_scene"`
	TeamColor    [3]float64 `json:"team_color"`
	AOStrength   float64    `json:"ao_strength"`
	// Emission multiplier for the tex2.r self-illumination mask (shared
	// "BAR Emission" node group, editable after export).
	EmissionStrength float64    `json:"emission_strength"`
	Scale            float64    `json:"scale"`
	FrameEnd         int        `json:"frame_end"`
	ActiveAction     string     `json:"active_action,omitempty"`
	CameraTarget     [3]float64 `json:"camera_target"`
	CameraRadius     float64    `json:"camera_radius"`
	Purge            bool       `json:"purge"`
	// WorldColor overrides the default world background (maps: sky color).
	WorldColor    *[3]float64 `json:"world_color,omitempty"`
	WorldStrength float64     `json:"world_strength,omitempty"`
	ClipEnd       float64     `json:"clip_end,omitempty"`
	WorldTexture  string      `json:"world_texture,omitempty"` // equirect sky panorama
}

type Image struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	ColorSpace string `json:"colorspace"` // sRGB | Non-Color
	AlphaMode  string `json:"alpha_mode"` // CHANNEL_PACKED | STRAIGHT | NONE
	// Pack embeds the image in the .blend (only honoured when the
	// manifest settings enable packing).
	Pack bool `json:"pack"`
}

type Material struct {
	Name     string               `json:"name"`
	Kind     string               `json:"kind"` // unit | terrain | water | simple
	Color    int                  `json:"color"`
	Other    int                  `json:"other"`
	Normal   int                  `json:"normal"`
	UseAlpha bool                 `json:"use_alpha"`
	Images   map[string]int       `json:"images,omitempty"`
	Params   map[string]float64   `json:"params,omitempty"`
	Vectors  map[string][]float64 `json:"vectors,omitempty"`
}

type Collection struct {
	Name   string `json:"name"`
	Parent string `json:"parent,omitempty"`
	Hidden bool   `json:"hidden,omitempty"`
	// Offset is the instancing origin of the collection.
	Offset [3]float64 `json:"offset"`
}

type VertexGroup struct {
	Name    string  `json:"name"`
	Indices BlobRef `json:"indices"`
}

type Mesh struct {
	Name          string        `json:"name"`
	Positions     BlobRef       `json:"positions"`
	Triangles     BlobRef       `json:"triangles"`
	CornerNormals *BlobRef      `json:"corner_normals,omitempty"`
	CornerUV      *BlobRef      `json:"corner_uv,omitempty"`
	CornerAO      *BlobRef      `json:"corner_ao,omitempty"`
	FaceMaterial  *BlobRef      `json:"face_material,omitempty"`
	Materials     []int         `json:"materials"`
	VertexGroups  []VertexGroup `json:"vertex_groups,omitempty"`
	Smooth        bool          `json:"smooth"`
	// Grid meshes (terrain) are generated in Blender from a heightmap.
	Grid *Grid `json:"grid,omitempty"`
}

type Grid struct {
	W       int     `json:"w"` // vertices in x
	H       int     `json:"h"` // vertices in y
	Spacing float64 `json:"spacing"`
	Heights BlobRef `json:"heights"` // W*H floats, row-major, already scaled
}

type Bone struct {
	Name   string     `json:"name"`
	Parent int        `json:"parent"`
	Head   [3]float64 `json:"head"`
	Tail   [3]float64 `json:"tail"`
	Deform bool       `json:"deform"`
}

type Armature struct {
	Name  string `json:"name"`
	Bones []Bone `json:"bones"`
}

type Curve struct {
	Bone   string  `json:"bone"`
	Path   string  `json:"path"` // location | rotation_euler | scale
	Index  int     `json:"index"`
	Keys   BlobRef `json:"keys"` // frame,value pairs
	Interp string  `json:"interp"`
	// CycleOffset makes a cyclic curve repeat with offset (spins).
	CycleOffset bool `json:"cycle_offset,omitempty"`
	// KeysRaw holds the keys before they are written to the blob.
	KeysRaw []float32 `json:"-"`
}

type Action struct {
	Name       string  `json:"name"`
	FrameStart int     `json:"frame_start"`
	FrameEnd   int     `json:"frame_end"`
	Cyclic     bool    `json:"cyclic"`
	Curves     []Curve `json:"curves"`
}

type Object struct {
	Name       string    `json:"name"`
	Kind       string    `json:"kind"` // mesh | armature | empty | instance | light | camera
	Collection string    `json:"collection"`
	Parent     string    `json:"parent,omitempty"`
	Mesh       *Mesh     `json:"mesh,omitempty"`
	Armature   *Armature `json:"armature,omitempty"`
	// ArmatureObject: name of the armature object deforming this mesh.
	ArmatureObject string         `json:"armature_object,omitempty"`
	Actions        []Action       `json:"actions,omitempty"`
	Location       [3]float64     `json:"location"`
	Rotation       [3]float64     `json:"rotation"`
	Scale          [3]float64     `json:"scale"`
	Instance       string         `json:"instance,omitempty"` // collection to instance
	EmptyType      string         `json:"empty_type,omitempty"`
	EmptySize      float64        `json:"empty_size,omitempty"`
	Hidden         bool           `json:"hidden,omitempty"`
	Props          map[string]any `json:"props,omitempty"`
	// Lights (Kind == "light")
	LightType   string     `json:"light_type,omitempty"`
	LightColor  [3]float64 `json:"light_color,omitempty"`
	LightEnergy float64    `json:"light_energy,omitempty"`
	// Instances: many instances of the same collection in one go
	// (map features); flattened x,y,z,rotZ,scale per instance.
	Instances *BlobRef `json:"instances,omitempty"`
}

func (m *Manifest) Write(path string) error {
	data, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func One3() [3]float64 { return [3]float64{1, 1, 1} }
