// Package functions runs apps' functions (specs-v2/43 §4): WebAssembly
// modules an app version ships, called at checkout's extension targets with
// a JSON input on stdin and a JSON answer on stdout (WASI preview 1, the
// convention of Rust's wasm32-wasip1, Javy, TinyGo and Go's wasip1).
//
// A function has no I/O but stdin, stdout and stderr: no files, no network,
// no environment. The clock and random source are fixed, so a function
// gives the same answer for the same input. Memory is capped and a run is
// cut off at its deadline, so an infinite loop can't hold up checkout.
package functions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// Limits of one run.
const (
	MaxInputBytes  = 128 << 10 // the input JSON
	MaxOutputBytes = 64 << 10  // the answer
	MaxModuleBytes = 2 << 20   // a function's .wasm file (the bundle's per-file cap)
	// MemoryPages caps linear memory: 64 KiB pages (spec: 10 MB; Go's
	// wasip1 runtime needs a little more to start, so 16 MB).
	MemoryPages = 256
	// TargetDuration is the budget a function should stay within; slower
	// runs are reported to the developer. Deadline cuts a run off.
	TargetDuration = 5 * time.Millisecond
	Deadline       = 50 * time.Millisecond
)

var (
	ErrTimeout   = errors.New("the function ran out of time")
	ErrTooLarge  = errors.New("the function's input or answer is too large")
	ErrNoAnswer  = errors.New("the function wrote no answer")
	ErrBadModule = errors.New("the module isn't a WASI command (it needs _start or a run export)")
)

// Runtime compiles modules once and runs them many times.
type Runtime struct {
	rt       wazero.Runtime
	mu       sync.Mutex
	compiled map[string]wazero.CompiledModule // by sha256 of the module
	deadline time.Duration
}

// NewRuntime starts a runtime. Close it when the process stops.
func NewRuntime(ctx context.Context) *Runtime {
	cfg := wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true). // the deadline interrupts loops
		WithMemoryLimitPages(MemoryPages).
		WithCompilationCache(wazero.NewCompilationCache())
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	wasi_snapshot_preview1.MustInstantiate(ctx, rt)
	return &Runtime{rt: rt, compiled: map[string]wazero.CompiledModule{}, deadline: Deadline}
}

// SetDeadline changes the cut-off (tests on slow machines).
func (r *Runtime) SetDeadline(d time.Duration) { r.deadline = d }

func (r *Runtime) Close(ctx context.Context) error { return r.rt.Close(ctx) }

// Hash names a module's bytes.
func Hash(wasm []byte) string {
	h := sha256.Sum256(wasm)
	return hex.EncodeToString(h[:])
}

const maxCompiled = 256

// Compile checks and compiles a module (cached by its hash).
func (r *Runtime) Compile(ctx context.Context, wasm []byte) (wazero.CompiledModule, error) {
	key := Hash(wasm)
	r.mu.Lock()
	m, ok := r.compiled[key]
	r.mu.Unlock()
	if ok {
		return m, nil
	}
	if len(wasm) > MaxModuleBytes {
		return nil, fmt.Errorf("the module is over %d MB", MaxModuleBytes>>20)
	}
	m, err := r.rt.CompileModule(ctx, wasm)
	if err != nil {
		return nil, err
	}
	exports := m.ExportedFunctions()
	if _, ok := exports["_start"]; !ok {
		if _, ok := exports["run"]; !ok {
			_ = m.Close(ctx)
			return nil, ErrBadModule
		}
	}
	for name, imp := range importsOf(m) {
		if imp != wasi_snapshot_preview1.ModuleName {
			_ = m.Close(ctx)
			return nil, fmt.Errorf("the module imports %s from %q: functions can only use WASI", name, imp)
		}
	}
	r.mu.Lock()
	if len(r.compiled) >= maxCompiled {
		for k, old := range r.compiled {
			_ = old.Close(ctx)
			delete(r.compiled, k)
			break
		}
	}
	r.compiled[key] = m
	r.mu.Unlock()
	return m, nil
}

func importsOf(m wazero.CompiledModule) map[string]string {
	out := map[string]string{}
	for _, f := range m.ImportedFunctions() {
		mod, name, _ := f.Import()
		out[name] = mod
	}
	return out
}

// Result is one run.
type Result struct {
	Output   []byte
	Logs     string // what the function wrote to stderr (truncated)
	Duration time.Duration
}

// limitedBuffer keeps at most max bytes and remembers it overflowed.
type limitedBuffer struct {
	bytes.Buffer
	max  int
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		b.over = true
		p = p[:max(0, b.max-b.Len())]
	}
	b.Buffer.Write(p)
	return len(p), nil
}

// zeroReader is the random source: deterministic.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// Run runs a compiled module with input on stdin.
func (r *Runtime) Run(ctx context.Context, m wazero.CompiledModule, input []byte) (Result, error) {
	if len(input) > MaxInputBytes {
		return Result{}, ErrTooLarge
	}
	ctx, cancel := context.WithTimeout(ctx, r.deadline)
	defer cancel()
	stdout := &limitedBuffer{max: MaxOutputBytes}
	stderr := &limitedBuffer{max: 4 << 10}
	cfg := wazero.NewModuleConfig().
		WithName(""). // anonymous: many instances at once
		WithStdin(bytes.NewReader(input)).
		WithStdout(stdout).
		WithStderr(stderr).
		WithRandSource(zeroReader{}).
		WithArgs("function")
	// No WithSysWalltime/WithSysNanotime: wazero's clocks are fixed by
	// default; no FS, no environment.
	if _, ok := m.ExportedFunctions()["_start"]; !ok {
		cfg = cfg.WithStartFunctions("run")
	}
	start := time.Now()
	mod, err := r.rt.InstantiateModule(ctx, m, cfg)
	res := Result{Duration: time.Since(start), Logs: stderr.String()}
	if mod != nil {
		_ = mod.Close(context.WithoutCancel(ctx))
	}
	if err != nil {
		var exit *sys.ExitError
		switch {
		case errors.As(err, &exit) && exit.ExitCode() == 0:
			// proc_exit(0): a normal end
		case ctx.Err() != nil:
			return res, ErrTimeout
		case errors.As(err, &exit):
			return res, fmt.Errorf("the function exited with code %d", exit.ExitCode())
		default:
			return res, err
		}
	}
	if stdout.over {
		return res, ErrTooLarge
	}
	res.Output = bytes.TrimSpace(stdout.Bytes())
	if len(res.Output) == 0 {
		return res, ErrNoAnswer
	}
	return res, nil
}

// RunWASM compiles (cached) and runs.
func (r *Runtime) RunWASM(ctx context.Context, wasm, input []byte) (Result, error) {
	m, err := r.Compile(ctx, wasm)
	if err != nil {
		return Result{}, err
	}
	return r.Run(ctx, m, input)
}

var _ io.Writer = (*limitedBuffer)(nil)

// ---------- running a target's functions ----------

// Function is an enabled function of an installed app.
type Function struct {
	AppID        uuid.UUID // the store's installation
	PartnerAppID uuid.UUID
	VersionID    uuid.UUID
	App          string // the app's name
	Handle       string
	Name         string
	Target       string
	Query        Query
	Settings     map[string]any
	// FailClosed: a validation function that fails blocks checkout instead
	// of being skipped.
	FailClosed bool
	Module     []byte
}

// Outcome is one function's run.
type Outcome struct {
	Function *Function
	Answer   any // the target's answer type; nil on error
	Err      error
	Duration time.Duration
	Logs     string
	Input    int // bytes
}

// MaxPerTarget caps the functions run at one target.
const MaxPerTarget = 25

// RunAll runs fns in order on the snapshot: each gets what its query asks
// for, with its own settings. A function that fails or times out has Err set
// and no answer; the others still run.
func (r *Runtime) RunAll(ctx context.Context, fns []Function, snapshot Node) []Outcome {
	out := make([]Outcome, 0, len(fns))
	for i := range fns {
		if i >= MaxPerTarget {
			break
		}
		f := &fns[i]
		root := make(Node, len(snapshot)+1)
		for k, v := range snapshot {
			root[k] = v
		}
		settings := f.Settings
		if settings == nil {
			settings = map[string]any{}
		}
		root["settings"] = settings
		input, err := json.Marshal(f.Query.Project(root))
		o := Outcome{Function: f, Input: len(input)}
		if err != nil {
			o.Err = err
			out = append(out, o)
			continue
		}
		res, err := r.RunWASM(ctx, f.Module, input)
		o.Duration, o.Logs = res.Duration, res.Logs
		if err == nil {
			o.Answer, err = ParseAnswer(f.Target, res.Output)
		}
		o.Err = err
		out = append(out, o)
	}
	return out
}
