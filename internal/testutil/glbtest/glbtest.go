// Package glbtest builds small binary glTF files for tests (specs-v2/68).
package glbtest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
)

// Options shape the test model.
type Options struct {
	Size        float64        // edge length in metres (default 1)
	Scale       []float64      // the node's scale
	Translation []float64      // the node's translation
	Extra       map[string]any // merged into the glTF JSON (to break it)
	Pad         int            // bytes of unused buffer data (to make a bigger file)
}

// Cube is a GLB with one cube (8 vertices, 12 triangles) on one node.
func Cube(o Options) []byte {
	s := o.Size
	if s == 0 {
		s = 1
	}
	h := s / 2
	var bin bytes.Buffer
	for _, p := range [][3]float64{{-h, -h, -h}, {h, -h, -h}, {h, h, -h}, {-h, h, -h}, {-h, -h, h}, {h, -h, h}, {h, h, h}, {-h, h, h}} {
		for _, c := range p {
			_ = binary.Write(&bin, binary.LittleEndian, float32(c))
		}
	}
	idx := []uint16{0, 1, 2, 0, 2, 3, 4, 6, 5, 4, 7, 6, 0, 4, 5, 0, 5, 1, 1, 5, 6, 1, 6, 2, 2, 6, 7, 2, 7, 3, 3, 7, 4, 3, 4, 0}
	for _, i := range idx {
		_ = binary.Write(&bin, binary.LittleEndian, i)
	}
	bin.Write(make([]byte, o.Pad))
	for bin.Len()%4 != 0 {
		bin.WriteByte(0)
	}
	node := map[string]any{"mesh": 0}
	if o.Scale != nil {
		node["scale"] = o.Scale
	}
	if o.Translation != nil {
		node["translation"] = o.Translation
	}
	doc := map[string]any{
		"asset": map[string]any{"version": "2.0", "generator": "glbtest"}, "scene": 0,
		"scenes": []any{map[string]any{"nodes": []int{0}}}, "nodes": []any{node},
		"meshes":  []any{map[string]any{"primitives": []any{map[string]any{"attributes": map[string]int{"POSITION": 0}, "indices": 1}}}},
		"buffers": []any{map[string]any{"byteLength": bin.Len()}},
		"bufferViews": []any{map[string]any{"buffer": 0, "byteOffset": 0, "byteLength": 96},
			map[string]any{"buffer": 0, "byteOffset": 96, "byteLength": 72}},
		"accessors": []any{
			map[string]any{"bufferView": 0, "componentType": 5126, "count": 8, "type": "VEC3", "min": []float64{-h, -h, -h}, "max": []float64{h, h, h}},
			map[string]any{"bufferView": 1, "componentType": 5123, "count": 36, "type": "SCALAR"}},
		"materials": []any{map[string]any{"pbrMetallicRoughness": map[string]any{"baseColorFactor": []float64{0.8, 0.6, 0.4, 1}}}},
	}
	for k, v := range o.Extra {
		doc[k] = v
	}
	js, _ := json.Marshal(doc)
	for len(js)%4 != 0 {
		js = append(js, ' ')
	}
	var out bytes.Buffer
	total := 12 + 8 + len(js) + 8 + bin.Len()
	out.WriteString("glTF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(2))
	_ = binary.Write(&out, binary.LittleEndian, uint32(total))   //nolint:gosec // small test file
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(js))) //nolint:gosec // small
	_ = binary.Write(&out, binary.LittleEndian, uint32(0x4E4F534A))
	out.Write(js)
	_ = binary.Write(&out, binary.LittleEndian, uint32(bin.Len())) //nolint:gosec // small
	_ = binary.Write(&out, binary.LittleEndian, uint32(0x004E4942))
	out.Write(bin.Bytes())
	return out.Bytes()
}

// Quarter is a quaternion turning 90° about Y.
var Quarter = []float64{0, math.Sqrt2 / 2, 0, math.Sqrt2 / 2}

// USDZ is a minimal USDZ (a zip whose first entry is a USD layer).
func USDZ() []byte {
	name := "model.usdc"
	data := []byte("PXR-USDC")
	var b bytes.Buffer
	le := binary.LittleEndian
	b.WriteString("PK\x03\x04")
	for _, v := range []uint16{10, 0, 0, 0, 0} { // version, flags, stored, time, date
		_ = binary.Write(&b, le, v)
	}
	crc := crc32(data)
	_ = binary.Write(&b, le, crc)
	_ = binary.Write(&b, le, uint32(len(data))) //nolint:gosec // small
	_ = binary.Write(&b, le, uint32(len(data))) //nolint:gosec // small
	_ = binary.Write(&b, le, uint16(len(name))) //nolint:gosec // small
	_ = binary.Write(&b, le, uint16(0))
	b.WriteString(name)
	b.Write(data)
	cd := b.Len()
	b.WriteString("PK\x01\x02")
	for _, v := range []uint16{20, 10, 0, 0, 0, 0} {
		_ = binary.Write(&b, le, v)
	}
	_ = binary.Write(&b, le, crc)
	_ = binary.Write(&b, le, uint32(len(data))) //nolint:gosec // small
	_ = binary.Write(&b, le, uint32(len(data))) //nolint:gosec // small
	_ = binary.Write(&b, le, uint16(len(name))) //nolint:gosec // small
	for _, v := range []uint16{0, 0, 0, 0} {
		_ = binary.Write(&b, le, v)
	}
	_ = binary.Write(&b, le, uint32(0))
	_ = binary.Write(&b, le, uint32(0))
	b.WriteString(name)
	cdLen := b.Len() - cd
	b.WriteString("PK\x05\x06")
	for _, v := range []uint16{0, 0, 1, 1} {
		_ = binary.Write(&b, le, v)
	}
	_ = binary.Write(&b, le, uint32(cdLen)) //nolint:gosec // small
	_ = binary.Write(&b, le, uint32(cd))    //nolint:gosec // small
	_ = binary.Write(&b, le, uint16(0))
	return b.Bytes()
}

func crc32(b []byte) uint32 {
	c := ^uint32(0)
	for _, x := range b {
		c ^= uint32(x)
		for range 8 {
			if c&1 != 0 {
				c = c>>1 ^ 0xEDB88320
			} else {
				c >>= 1
			}
		}
	}
	return ^c
}
