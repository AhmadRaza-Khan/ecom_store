// Package fntest builds tiny WebAssembly functions for tests: no compiler
// needed, and they run in microseconds.
package fntest

import "encoding/binary"

func uleb(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func vec(items ...[]byte) []byte {
	out := uleb(u32(len(items)))
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

func name(s string) []byte { return append(uleb(u32(len(s))), s...) }

func section(id byte, content []byte) []byte {
	return append(append([]byte{id}, uleb(u32(len(content)))...), content...)
}

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// module: one import (wasi fd_write), a memory, _start with body, and data at 0.
func module(body []byte, data []byte) []byte {
	types := section(1, vec(
		[]byte{0x60, 4, 0x7f, 0x7f, 0x7f, 0x7f, 1, 0x7f}, // (i32 i32 i32 i32) -> i32
		[]byte{0x60, 0, 0}, // () -> ()
	))
	imports := section(2, vec(cat(name("wasi_snapshot_preview1"), name("fd_write"), []byte{0x00, 0x00})))
	funcs := section(3, vec([]byte{0x01}))
	mem := section(5, vec([]byte{0x00, 0x01})) // min 1 page
	exports := section(7, vec(cat(name("memory"), []byte{0x02, 0x00}), cat(name("_start"), []byte{0x00, 0x01})))
	fn := append([]byte{0x00}, body...) // no locals
	code := section(10, vec(append(uleb(u32(len(fn))), fn...)))
	var datas []byte
	if data != nil {
		datas = section(11, vec(cat([]byte{0x00, 0x41, 0x00, 0x0b}, uleb(u32(len(data))), data)))
	}
	return cat([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, types, imports, funcs, mem, exports, code, datas)
}

// Const is a function that ignores its input and answers output.
func Const(output string) []byte {
	data := make([]byte, 32, 32+len(output))
	binary.LittleEndian.PutUint32(data[0:], 32)               // iovec.buf
	binary.LittleEndian.PutUint32(data[4:], u32(len(output))) // iovec.len
	data = append(data, output...)
	body := []byte{
		0x41, 0x01, // i32.const 1 (stdout)
		0x41, 0x00, // i32.const 0 (iovs)
		0x41, 0x01, // i32.const 1 (one iovec)
		0x41, 0x10, // i32.const 16 (nwritten)
		0x10, 0x00, // call fd_write
		0x1a, // drop
		0x0b, // end
	}
	return module(body, data)
}

// Loop is a function that never ends.
func Loop() []byte {
	return module([]byte{0x03, 0x40, 0x0c, 0x00, 0x0b, 0x0b}, nil) // loop br 0 end end
}

// Trap is a function that fails (unreachable).
func Trap() []byte {
	return module([]byte{0x00, 0x0b}, nil)
}

// u32 is a length in a test module (always tiny).
func u32(n int) uint32 { return uint32(n) } //nolint:gosec // test modules are a few hundred bytes
