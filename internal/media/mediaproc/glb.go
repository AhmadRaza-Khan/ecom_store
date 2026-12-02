package mediaproc

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// GLB inspection (specs-v2/68): a binary glTF 2.0 file is checked before it
// is stored, and its size, vertices and real-world dimensions are measured.
// Only what a storefront viewer needs to trust the file is checked: the
// container, that every buffer view and accessor stays inside its buffer,
// that nothing loads from outside the file, and that required extensions are
// ones browsers' viewers support.

// ModelInfo is what the pipeline learned about a model.
type ModelInfo struct {
	Vertices   int64       `json:"vertices"`
	Triangles  int64       `json:"triangles"`
	Dimensions *[3]float64 `json:"dimensions,omitempty"` // x, y, z in metres
	Report     ModelReport `json:"report"`
	bounds     *[2][3]float64
}

// ModelReport is the validation report kept with the model.
type ModelReport struct {
	Valid      bool     `json:"valid"`
	Errors     []string `json:"errors"`
	Warnings   []string `json:"warnings"`
	Extensions []string `json:"extensions"`
	Meshes     int      `json:"meshes"`
	Materials  int      `json:"materials"`
	Textures   int      `json:"textures"`
	Animations int      `json:"animations"`
	Optimized  bool     `json:"optimized"`
}

var errNotGLB = errors.New("not a binary glTF (.glb) file")

// supportedExtensions are glTF extensions the storefront viewer
// (<model-viewer>, three.js) loads. A file requiring anything else is refused.
var supportedExtensions = map[string]bool{
	"KHR_draco_mesh_compression": true, "EXT_meshopt_compression": true, "KHR_mesh_quantization": true,
	"KHR_texture_basisu": true, "EXT_texture_webp": true, "EXT_texture_avif": true, "KHR_texture_transform": true,
	"KHR_materials_unlit": true, "KHR_materials_emissive_strength": true, "KHR_materials_clearcoat": true,
	"KHR_materials_ior": true, "KHR_materials_iridescence": true, "KHR_materials_sheen": true,
	"KHR_materials_specular": true, "KHR_materials_transmission": true, "KHR_materials_volume": true,
	"KHR_materials_anisotropy": true, "KHR_materials_dispersion": true, "KHR_materials_variants": true,
	"KHR_materials_pbrSpecularGlossiness": true, "KHR_lights_punctual": true, "EXT_mesh_gpu_instancing": true,
}

// Limits beyond which a model is refused or flagged.
const (
	maxModelVertices  = 5_000_000
	warnModelVertices = 500_000
	maxGLBNodes       = 100_000
)

type gltfDoc struct {
	Asset struct {
		Version string `json:"version"`
	} `json:"asset"`
	ExtensionsUsed     []string `json:"extensionsUsed"`
	ExtensionsRequired []string `json:"extensionsRequired"`
	Buffers            []struct {
		ByteLength int64  `json:"byteLength"`
		URI        string `json:"uri"`
	} `json:"buffers"`
	BufferViews []struct {
		Buffer     int   `json:"buffer"`
		ByteOffset int64 `json:"byteOffset"`
		ByteLength int64 `json:"byteLength"`
	} `json:"bufferViews"`
	Accessors []struct {
		BufferView    *int      `json:"bufferView"`
		ByteOffset    int64     `json:"byteOffset"`
		ComponentType int       `json:"componentType"`
		Count         int64     `json:"count"`
		Type          string    `json:"type"`
		Min           []float64 `json:"min"`
		Max           []float64 `json:"max"`
	} `json:"accessors"`
	Meshes []struct {
		Primitives []struct {
			Attributes map[string]int `json:"attributes"`
			Indices    *int           `json:"indices"`
			Mode       *int           `json:"mode"`
		} `json:"primitives"`
	} `json:"meshes"`
	Nodes []struct {
		Mesh        *int      `json:"mesh"`
		Children    []int     `json:"children"`
		Matrix      []float64 `json:"matrix"`
		Translation []float64 `json:"translation"`
		Rotation    []float64 `json:"rotation"`
		Scale       []float64 `json:"scale"`
	} `json:"nodes"`
	Scenes []struct {
		Nodes []int `json:"nodes"`
	} `json:"scenes"`
	Scene  *int `json:"scene"`
	Images []struct {
		URI string `json:"uri"`
	} `json:"images"`
	Textures   []json.RawMessage `json:"textures"`
	Materials  []json.RawMessage `json:"materials"`
	Animations []json.RawMessage `json:"animations"`
}

// InspectGLB validates a GLB and measures it. A file that can't be shown is
// an error (with the reason in the report); problems a viewer copes with
// are warnings.
func InspectGLB(src []byte) (ModelInfo, error) {
	info := ModelInfo{Report: ModelReport{Errors: []string{}, Warnings: []string{}, Extensions: []string{}}}
	fail := func(msg string, args ...any) (ModelInfo, error) {
		info.Report.Errors = append(info.Report.Errors, fmt.Sprintf(msg, args...))
		info.Report.Valid = false
		return info, errors.New(info.Report.Errors[len(info.Report.Errors)-1])
	}
	if len(src) < 20 || string(src[:4]) != "glTF" {
		return fail("%s", errNotGLB.Error())
	}
	if v := binary.LittleEndian.Uint32(src[4:8]); v != 2 {
		return fail("glTF version %d isn't supported: export as glTF 2.0", v)
	}
	if total := binary.LittleEndian.Uint32(src[8:12]); int64(total) != int64(len(src)) {
		return fail("the file is truncated or has extra bytes (header says %d bytes, file has %d)", total, len(src))
	}
	var jsonChunk, binChunk []byte
	for off := 12; off < len(src); {
		if off+8 > len(src) {
			return fail("a chunk header is cut short")
		}
		n := int(binary.LittleEndian.Uint32(src[off : off+4]))
		typ := binary.LittleEndian.Uint32(src[off+4 : off+8])
		if n < 0 || off+8+n > len(src) {
			return fail("a chunk runs past the end of the file")
		}
		data := src[off+8 : off+8+n]
		switch {
		case typ == 0x4E4F534A && jsonChunk == nil && off == 12:
			jsonChunk = data
		case typ == 0x004E4942 && binChunk == nil:
			binChunk = data
		}
		off += 8 + n
	}
	if jsonChunk == nil {
		return fail("the file has no glTF description (JSON chunk)")
	}
	var doc gltfDoc
	if err := json.Unmarshal(jsonChunk, &doc); err != nil {
		return fail("the glTF description isn't valid JSON")
	}
	if !strings.HasPrefix(doc.Asset.Version, "2.") {
		return fail("glTF version %q isn't supported: export as glTF 2.0", doc.Asset.Version)
	}
	info.Report.Extensions = append(info.Report.Extensions, doc.ExtensionsUsed...)
	slices.Sort(info.Report.Extensions)
	info.Report.Meshes, info.Report.Materials = len(doc.Meshes), len(doc.Materials)
	info.Report.Textures, info.Report.Animations = len(doc.Textures), len(doc.Animations)
	for _, e := range doc.ExtensionsRequired {
		if !supportedExtensions[e] {
			return fail("the model needs the %s extension, which browsers' 3D viewers don't support", e)
		}
	}
	if len(doc.Nodes) > maxGLBNodes {
		return fail("the model has too many nodes (%d)", len(doc.Nodes))
	}

	// Buffers: only the file's own binary chunk (or inline data).
	bufLen := make([]int64, len(doc.Buffers))
	for i, b := range doc.Buffers {
		switch {
		case b.URI == "":
			if i != 0 || binChunk == nil {
				return fail("buffer %d has no data", i)
			}
			if b.ByteLength > int64(len(binChunk)) {
				return fail("buffer %d is larger than the file's binary data", i)
			}
		case strings.HasPrefix(b.URI, "data:"):
			info.Report.Warnings = append(info.Report.Warnings, "buffers embedded as text make the file larger: export binary data in the .glb")
		default:
			return fail("the model loads %q from outside the file: export everything into one .glb", b.URI)
		}
		bufLen[i] = b.ByteLength
	}
	for i, im := range doc.Images {
		if im.URI != "" && !strings.HasPrefix(im.URI, "data:") {
			return fail("texture image %d loads %q from outside the file: export textures into the .glb", i, im.URI)
		}
	}
	for i, v := range doc.BufferViews {
		if v.Buffer < 0 || v.Buffer >= len(bufLen) || v.ByteOffset < 0 || v.ByteLength < 0 || v.ByteOffset+v.ByteLength > bufLen[v.Buffer] {
			return fail("buffer view %d points outside its buffer", i)
		}
	}
	compSize := map[int]int64{5120: 1, 5121: 1, 5122: 2, 5123: 2, 5125: 4, 5126: 4}
	typeLen := map[string]int64{"SCALAR": 1, "VEC2": 2, "VEC3": 3, "VEC4": 4, "MAT2": 4, "MAT3": 9, "MAT4": 16}
	compressed := slices.Contains(doc.ExtensionsUsed, "KHR_draco_mesh_compression") || slices.Contains(doc.ExtensionsUsed, "EXT_meshopt_compression")
	for i, a := range doc.Accessors {
		cs, tl := compSize[a.ComponentType], typeLen[a.Type]
		if cs == 0 || tl == 0 || a.Count < 0 {
			return fail("accessor %d has an unknown type", i)
		}
		if a.BufferView == nil || compressed {
			continue // sparse/zero-filled, or decoded by an extension
		}
		if *a.BufferView < 0 || *a.BufferView >= len(doc.BufferViews) {
			return fail("accessor %d points to a missing buffer view", i)
		}
		need := a.ByteOffset + cs*tl*max(a.Count, 1) // stride may be larger; this is the minimum
		if a.ByteOffset < 0 || need > doc.BufferViews[*a.BufferView].ByteLength {
			return fail("accessor %d reads past its buffer view", i)
		}
	}

	// Geometry: walk the scene, counting each mesh as often as it's placed,
	// and bound it in world space.
	scene := 0
	if doc.Scene != nil {
		scene = *doc.Scene
	}
	var roots []int
	switch {
	case scene >= 0 && scene < len(doc.Scenes):
		roots = doc.Scenes[scene].Nodes
	case len(doc.Scenes) == 0:
		for i := range doc.Nodes { // no scene: every node is a root (children are visited twice at worst)
			roots = append(roots, i)
		}
	}
	visits := 0
	var walk func(n int, parent mat4, depth int) error
	walk = func(n int, parent mat4, depth int) error {
		if n < 0 || n >= len(doc.Nodes) || depth > 64 {
			return fmt.Errorf("the node hierarchy is broken (node %d)", n)
		}
		if visits++; visits > maxGLBNodes {
			return errors.New("the node hierarchy is too deep or loops")
		}
		nd := doc.Nodes[n]
		world := parent.mul(localMatrix(nd.Matrix, nd.Translation, nd.Rotation, nd.Scale))
		if nd.Mesh != nil {
			if *nd.Mesh < 0 || *nd.Mesh >= len(doc.Meshes) {
				return fmt.Errorf("node %d points to a missing mesh", n)
			}
			for _, p := range doc.Meshes[*nd.Mesh].Primitives {
				pos, ok := p.Attributes["POSITION"]
				if !ok || pos < 0 || pos >= len(doc.Accessors) {
					continue
				}
				acc := doc.Accessors[pos]
				info.Vertices += acc.Count
				count := acc.Count
				if p.Indices != nil && *p.Indices >= 0 && *p.Indices < len(doc.Accessors) {
					count = doc.Accessors[*p.Indices].Count
				}
				mode := 4
				if p.Mode != nil {
					mode = *p.Mode
				}
				switch mode {
				case 4:
					info.Triangles += count / 3
				case 5, 6:
					info.Triangles += max(count-2, 0)
				}
				if len(acc.Min) == 3 && len(acc.Max) == 3 {
					info.extend(world, acc.Min, acc.Max)
				}
			}
		}
		for _, c := range nd.Children {
			if err := walk(c, world, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, r := range roots {
		if err := walk(r, identity(), 0); err != nil {
			return fail("%s", err.Error())
		}
	}
	if info.Vertices == 0 {
		return fail("the model has no geometry")
	}
	if info.Vertices > maxModelVertices {
		return fail("the model has %d vertices; the limit is %d: simplify it in your 3D software", info.Vertices, maxModelVertices)
	}
	if info.Vertices > warnModelVertices {
		info.Report.Warnings = append(info.Report.Warnings, fmt.Sprintf("%d vertices is a lot for phones: around %d or fewer loads faster", info.Vertices, warnModelVertices))
	}
	if info.bounds != nil {
		b := info.bounds
		d := [3]float64{}
		for i := range 3 {
			d[i] = math.Round((b[1][i]-b[0][i])*10000) / 10000
		}
		info.Dimensions = &d
		if m := max(d[0], d[1], d[2]); m > 100 || (m > 0 && m < 0.005) {
			info.Report.Warnings = append(info.Report.Warnings, fmt.Sprintf("the model is %.3g m across: AR shows it at real size, so check its units (glTF uses metres)", m))
		}
	}
	if len(doc.Animations) > 0 {
		info.Report.Warnings = append(info.Report.Warnings, "animations play in the viewer; iOS Quick Look may not show them")
	}
	info.Report.Valid = true
	return info, nil
}

func (m *ModelInfo) extend(world mat4, lo, hi []float64) {
	for c := range 8 {
		p := [3]float64{lo[0], lo[1], lo[2]}
		for i := range 3 {
			if c&(1<<i) != 0 {
				p[i] = hi[i]
			}
		}
		w := world.apply(p)
		if m.bounds == nil {
			m.bounds = &[2][3]float64{w, w}
			continue
		}
		for i := range 3 {
			m.bounds[0][i] = math.Min(m.bounds[0][i], w[i])
			m.bounds[1][i] = math.Max(m.bounds[1][i], w[i])
		}
	}
}

// mat4 is a column-major 4×4 matrix, as glTF stores them.
type mat4 [16]float64

func identity() mat4 { return mat4{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1} }

func (a mat4) mul(b mat4) mat4 {
	var r mat4
	for c := range 4 {
		for row := range 4 {
			var s float64
			for k := range 4 {
				s += a[k*4+row] * b[c*4+k]
			}
			r[c*4+row] = s
		}
	}
	return r
}

func (a mat4) apply(p [3]float64) [3]float64 {
	return [3]float64{
		a[0]*p[0] + a[4]*p[1] + a[8]*p[2] + a[12],
		a[1]*p[0] + a[5]*p[1] + a[9]*p[2] + a[13],
		a[2]*p[0] + a[6]*p[1] + a[10]*p[2] + a[14],
	}
}

// localMatrix is a node's transform: its matrix, or translation × rotation
// × scale.
func localMatrix(matrix, t, r, s []float64) mat4 {
	if len(matrix) == 16 {
		var m mat4
		copy(m[:], matrix)
		return m
	}
	m := identity()
	if len(r) == 4 {
		x, y, z, w := r[0], r[1], r[2], r[3]
		m = mat4{
			1 - 2*(y*y+z*z), 2 * (x*y + z*w), 2 * (x*z - y*w), 0,
			2 * (x*y - z*w), 1 - 2*(x*x+z*z), 2 * (y*z + x*w), 0,
			2 * (x*z + y*w), 2 * (y*z - x*w), 1 - 2*(x*x+y*y), 0,
			0, 0, 0, 1,
		}
	}
	if len(s) == 3 {
		for c := range 3 {
			for row := range 3 {
				m[c*4+row] *= s[c]
			}
		}
	}
	if len(t) == 3 {
		m[12], m[13], m[14] = t[0], t[1], t[2]
	}
	return m
}
