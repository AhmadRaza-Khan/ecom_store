package apps

// App functions (specs-v2/43 §4): an app version's WebAssembly modules,
// checked when the version is uploaded, switched on per store, and run by
// checkout at their target through RunFunctions.
//
//	extensions/functions/<handle>/
//	  function.wasm    the module (WASI: JSON on stdin, answer on stdout)
//	  function.json    {"name", "target", "description", "settings", "default_on", "on_error"}
//	  input.graphql    the input query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/functions"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

var fnFileRe = regexp.MustCompile(`^extensions/functions/([a-z0-9][a-z0-9_-]{0,48})/(function\.wasm|function\.json|input\.graphql)$`)

const maxFunctions = 10

// functionSpec is function.json.
type functionSpec struct {
	Name        string             `json:"name"`
	Target      string             `json:"target"`
	Description string             `json:"description"`
	Settings    []themepkg.Setting `json:"settings"`
	DefaultOn   bool               `json:"default_on"`
	// OnError: "skip" (default) runs checkout without the function when it
	// fails; "block" (validation only) stops checkout instead.
	OnError string `json:"on_error"`
}

// runtime is the process's function runtime (made on first use; it
// outlives the request that makes it).
func (s *Service) runtime(ctx context.Context) *functions.Runtime {
	s.fnOnce.Do(func() {
		if s.fnRuntime == nil {
			s.fnRuntime = functions.NewRuntime(context.WithoutCancel(ctx))
		}
	})
	return s.fnRuntime
}

// SetFunctionDeadline changes how long a function may run (tests).
func (s *Service) SetFunctionDeadline(d time.Duration) {
	s.runtime(context.Background()).SetDeadline(d)
}

// checkFunctions checks the bundle's functions: their files, target, input
// query, settings, and a run on a sample cart (the benchmark).
func (s *Service) checkFunctions(ctx context.Context, b *Bundle) {
	handles := map[string]map[string][]byte{}
	for p, data := range b.Files {
		if m := fnFileRe.FindStringSubmatch(p); m != nil {
			if handles[m[1]] == nil {
				handles[m[1]] = map[string][]byte{}
			}
			handles[m[1]][m[2]] = data
		}
	}
	if len(handles) == 0 {
		return
	}
	names := make([]string, 0, len(handles))
	for h := range handles {
		names = append(names, h)
	}
	slices.Sort(names)
	var fails, warns, ok []string
	if len(names) > maxFunctions {
		fails = append(fails, fmt.Sprintf("at most %d functions", maxFunctions))
	}
	rt := s.runtime(ctx)
	for _, h := range names {
		files := handles[h]
		at := "extensions/functions/" + h
		var spec functionSpec
		switch {
		case files["function.wasm"] == nil || files["function.json"] == nil || files["input.graphql"] == nil:
			fails = append(fails, at+": needs function.wasm, function.json and input.graphql")
			continue
		case json.Unmarshal(files["function.json"], &spec) != nil:
			fails = append(fails, at+"/function.json: invalid JSON")
			continue
		case !functions.IsTarget(spec.Target):
			fails = append(fails, fmt.Sprintf("%s: target %q isn't one of %s", at, spec.Target, strings.Join(functions.Targets, ", ")))
			continue
		case spec.OnError != "" && spec.OnError != "skip" && spec.OnError != "block":
			fails = append(fails, at+`: on_error is "skip" or "block"`)
			continue
		case spec.OnError == "block" && spec.Target != functions.TargetValidation:
			fails = append(fails, at+`: only cart.validation functions can block checkout on error`)
			continue
		case !utf8.Valid(files["input.graphql"]):
			fails = append(fails, at+"/input.graphql: not UTF-8")
			continue
		}
		for _, st := range spec.Settings {
			if st.ID == "" || st.Type == "" {
				fails = append(fails, at+"/function.json: every setting needs an id and a type")
				break
			}
		}
		q, err := functions.ParseQuery(string(files["input.graphql"]))
		if err == nil {
			err = q.Check(functions.InputSchema(spec.Target))
		}
		if err != nil {
			fails = append(fails, at+": "+err.Error())
			continue
		}
		mod, err := rt.Compile(ctx, files["function.wasm"])
		if err != nil {
			fails = append(fails, at+"/function.wasm: "+err.Error())
			continue
		}
		// The benchmark: a run on a sample cart.
		input, _ := json.Marshal(q.Project(withSettings(functions.SampleInput(), defaultSettings(spec.Settings))))
		res, err := rt.Run(ctx, mod, input)
		switch {
		case errors.Is(err, functions.ErrTimeout):
			fails = append(fails, fmt.Sprintf("%s: ran past %s on a sample cart", at, functions.Deadline))
		case err != nil:
			warns = append(warns, at+": on a sample cart, "+err.Error())
		default:
			if _, perr := functions.ParseAnswer(spec.Target, res.Output); perr != nil {
				warns = append(warns, at+": on a sample cart, "+perr.Error())
			} else if res.Duration > functions.TargetDuration {
				warns = append(warns, fmt.Sprintf("%s: took %s on a sample cart (aim for under %s)", at, res.Duration.Round(100*time.Microsecond),
					functions.TargetDuration))
			} else {
				ok = append(ok, fmt.Sprintf("%s %s", h, res.Duration.Round(10*time.Microsecond)))
			}
		}
		name := spec.Name
		if name == "" {
			name = h
		}
		onError := spec.OnError
		if onError == "" {
			onError = "skip"
		}
		settings := spec.Settings
		if settings == nil {
			settings = []themepkg.Setting{}
		}
		b.Extensions = append(b.Extensions, Extension{Kind: "function", Handle: h, Name: name, Target: spec.Target, Config: map[string]any{
			"settings": settings, "default_on": spec.DefaultOn, "on_error": onError, "description": spec.Description,
			"query": string(files["input.graphql"]), "module_sha256": functions.Hash(files["function.wasm"]),
		}})
	}
	switch {
	case len(fails) > 0:
		b.Checks = append(b.Checks, Check{Key: "functions", Status: "fail", Detail: strings.Join(first(fails, 5), "; ") + "."})
	case len(warns) > 0:
		b.Checks = append(b.Checks, Check{Key: "functions", Status: "warn", Detail: strings.Join(first(warns, 5), "; ") + "."})
	default:
		b.Checks = append(b.Checks, Check{Key: "functions", Status: "pass", Detail: strings.Join(ok, ", ")})
	}
}

func withSettings(n functions.Node, settings map[string]any) functions.Node {
	n["settings"] = settings
	return n
}

// defaultSettings is each setting's default.
func defaultSettings(defs []themepkg.Setting) map[string]any {
	out := map[string]any{}
	for _, d := range defs {
		if d.ID != "" && d.Default != nil {
			out[d.ID] = d.Default
		}
	}
	return out
}

// ---------- loading a store's functions ----------

type loadedFn struct {
	ext    Extension
	query  functions.Query
	module []byte
	onErr  string
	defs   []themepkg.Setting
}

// fnCache holds functions by version and handle (versions never change).
type fnCache struct {
	mu sync.Mutex
	m  map[string]*loadedFn
}

const maxCachedFns = 512

func (s *Service) loadFunction(ctx context.Context, versionID uuid.UUID, e Extension) (*loadedFn, error) {
	key := versionID.String() + "/" + e.Handle
	s.fns.mu.Lock()
	f := s.fns.m[key]
	s.fns.mu.Unlock()
	if f != nil {
		return f, nil
	}
	var mod []byte
	if err := s.platform.QueryRow(ctx, `SELECT content FROM app_version_files WHERE version_id = $1 AND path = $2`, versionID,
		"extensions/functions/"+e.Handle+"/function.wasm").Scan(&mod); err != nil {
		return nil, err
	}
	src, _ := e.Config["query"].(string)
	q, err := functions.ParseQuery(src)
	if err != nil {
		return nil, err
	}
	onErr, _ := e.Config["on_error"].(string)
	f = &loadedFn{ext: e, query: q, module: mod, onErr: onErr, defs: schemaSettings(e.Config)}
	s.fns.mu.Lock()
	if s.fns.m == nil || len(s.fns.m) >= maxCachedFns {
		s.fns.m = map[string]*loadedFn{}
	}
	s.fns.m[key] = f
	s.fns.mu.Unlock()
	return f, nil
}

type fnConfig struct {
	enabled  bool
	settings map[string]any
	priority int
}

func fnConfigs(ctx context.Context, tx db.TenantTx) (map[string]fnConfig, error) {
	rows, err := tx.Query(ctx, `SELECT app_id, handle, enabled, settings, priority FROM store_function_configs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]fnConfig{}
	for rows.Next() {
		var app uuid.UUID
		var h string
		var c fnConfig
		var raw []byte
		if err := rows.Scan(&app, &h, &c.enabled, &raw, &c.priority); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &c.settings)
		out[app.String()+"/"+h] = c
	}
	return out, rows.Err()
}

// enabledFunctions lists the store's functions at target that are on, in
// the order they run (priority, then app and handle).
func (s *Service) enabledFunctions(ctx context.Context, tx db.TenantTx, target string) ([]functions.Function, error) {
	installs, err := s.themeInstalls(ctx, tx) // active partner apps not switched off by Sooquna
	if err != nil || len(installs) == 0 {
		return nil, err
	}
	var cfgs map[string]fnConfig
	type ranked struct {
		f        functions.Function
		priority int
	}
	var list []ranked
	for _, in := range installs {
		exts, err := s.extensions(ctx, in.versionID)
		if err != nil {
			return nil, err
		}
		for _, e := range exts {
			if e.Kind != "function" || e.Target != target {
				continue
			}
			if cfgs == nil {
				if cfgs, err = fnConfigs(ctx, tx); err != nil {
					return nil, err
				}
			}
			on, _ := e.Config["default_on"].(bool)
			c, has := cfgs[in.appID.String()+"/"+e.Handle]
			if has {
				on = c.enabled
			}
			if !on {
				continue
			}
			lf, err := s.loadFunction(ctx, in.versionID, e)
			if err != nil {
				return nil, err
			}
			settings := defaultSettings(lf.defs)
			for k, v := range c.settings {
				settings[k] = v
			}
			list = append(list, ranked{priority: c.priority, f: functions.Function{AppID: in.appID, PartnerAppID: in.partner, VersionID: in.versionID,
				App: in.name, Handle: e.Handle, Name: e.Name, Target: target, Query: lf.query, Settings: settings,
				FailClosed: lf.onErr == "block", Module: lf.module}})
		}
	}
	slices.SortStableFunc(list, func(a, b ranked) int {
		if a.priority != b.priority {
			return a.priority - b.priority
		}
		if c := strings.Compare(a.f.App, b.f.App); c != 0 {
			return c
		}
		return strings.Compare(a.f.Handle, b.f.Handle)
	})
	out := make([]functions.Function, len(list))
	for i, r := range list {
		out[i] = r.f
	}
	return out, nil
}

// RunFunctions runs the store's functions at target. build makes the
// snapshot, loading only what they need; it isn't called when no function
// is on. Failures are skipped by the caller (or block, for FailClosed) and
// logged for the app's developer.
func (s *Service) RunFunctions(ctx context.Context, tx db.TenantTx, target string, build func(functions.Need) (functions.Node, error)) ([]functions.Outcome, error) {
	fns, err := s.enabledFunctions(ctx, tx, target)
	if err != nil || len(fns) == 0 {
		return nil, err
	}
	snap, err := build(functions.NeedOf(fns))
	if err != nil {
		return nil, err
	}
	outs := s.runtime(ctx).RunAll(ctx, fns, snap)
	for _, o := range outs {
		s.logRun(ctx, tx.StoreID(), o)
	}
	return outs, nil
}

// ---------- the developer's log ----------

// runLogEvery: at most one logged run per function and outcome in this time.
const runLogEvery = time.Minute

func (s *Service) logRun(ctx context.Context, storeID uuid.UUID, o functions.Outcome) {
	var outcome string
	switch {
	case errors.Is(o.Err, functions.ErrTimeout):
		outcome = "timeout"
	case o.Err != nil && strings.HasPrefix(o.Err.Error(), "answer:"), o.Err != nil && strings.Contains(o.Err.Error(), "isn't valid for"):
		outcome = "invalid_answer"
	case o.Err != nil:
		outcome = "error"
	case o.Duration > functions.TargetDuration:
		outcome = "slow"
	default:
		return
	}
	f := o.Function
	key := f.VersionID.String() + "/" + f.Handle + "/" + storeID.String() + "/" + outcome
	now := s.now()
	s.runLogMu.Lock()
	if s.runLogged == nil || len(s.runLogged) > 10000 {
		s.runLogged = map[string]time.Time{}
	}
	if last, ok := s.runLogged[key]; ok && now.Sub(last) < runLogEvery {
		s.runLogMu.Unlock()
		return
	}
	s.runLogged[key] = now
	s.runLogMu.Unlock()
	detail := ""
	if o.Err != nil {
		detail = o.Err.Error()
	}
	if _, err := s.platform.Exec(context.WithoutCancel(ctx), `INSERT INTO app_function_runs (id, partner_app_id, version_id, store_id, handle, target, outcome,
		duration_us, input_bytes, detail, logs) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		ids.New(), f.PartnerAppID, f.VersionID, storeID, f.Handle, f.Target, outcome, o.Duration.Microseconds(), o.Input,
		truncate(detail, 1000), truncate(o.Logs, 4096)); err != nil {
		s.log.WarnContext(ctx, "function run log", "error", err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// FunctionRun is a logged run, for the partner dashboard.
type FunctionRun struct {
	ID         uuid.UUID `json:"id"`
	Version    string    `json:"version"`
	Store      string    `json:"store"`
	Handle     string    `json:"handle"`
	Target     string    `json:"target"`
	Outcome    string    `json:"outcome"`
	DurationUS int       `json:"duration_us"`
	InputBytes int       `json:"input_bytes"`
	Detail     string    `json:"detail"`
	Logs       string    `json:"logs"`
	CreatedAt  time.Time `json:"created_at"`
}

// FunctionRuns lists an app's failed and slow function runs (newest first).
func (s *Service) FunctionRuns(ctx context.Context, userID, orgID, appID uuid.UUID) ([]FunctionRun, error) {
	if err := s.requireOrg(ctx, userID, orgID, partnerBuildRoles...); err != nil {
		return nil, err
	}
	if _, err := s.partnerApp(ctx, orgID, appID); err != nil {
		return nil, err
	}
	rows, err := s.platform.Query(ctx, `SELECT r.id, v.version, st.handle, r.handle, r.target, r.outcome, r.duration_us, r.input_bytes, r.detail, r.logs,
		r.created_at FROM app_function_runs r JOIN app_versions v ON v.id = r.version_id JOIN stores st ON st.id = r.store_id
		WHERE r.partner_app_id = $1 ORDER BY r.created_at DESC LIMIT 200`, appID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (FunctionRun, error) {
		var f FunctionRun
		err := r.Scan(&f.ID, &f.Version, &f.Store, &f.Handle, &f.Target, &f.Outcome, &f.DurationUS, &f.InputBytes, &f.Detail, &f.Logs, &f.CreatedAt)
		return f, err
	})
}

// ---------- the store's switches ----------

// FunctionState is a function of an installed app and the store's choice.
type FunctionState struct {
	Handle      string             `json:"handle"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Target      string             `json:"target"`
	Enabled     bool               `json:"enabled"`
	Priority    int                `json:"priority"`
	Settings    map[string]any     `json:"settings"`
	Schema      []themepkg.Setting `json:"schema"`
	OnError     string             `json:"on_error"`
}

func functionState(e Extension, cfgs map[string]fnConfig, appID uuid.UUID) FunctionState {
	fs := FunctionState{Handle: e.Handle, Name: e.Name, Target: e.Target, Settings: map[string]any{}, Schema: schemaSettings(e.Config)}
	fs.Description, _ = e.Config["description"].(string)
	fs.OnError, _ = e.Config["on_error"].(string)
	fs.Enabled, _ = e.Config["default_on"].(bool)
	if c, ok := cfgs[appID.String()+"/"+e.Handle]; ok {
		fs.Enabled, fs.Priority = c.enabled, c.priority
		if c.settings != nil {
			fs.Settings = c.settings
		}
	}
	return fs
}

// FunctionInput switches a function on or off, with its settings and order.
type FunctionInput struct {
	Enabled  bool           `json:"enabled"`
	Settings map[string]any `json:"settings"`
	Priority int            `json:"priority"`
}

// SetFunction saves a store's choice for an app's function.
func (s *Service) SetFunction(ctx context.Context, appID uuid.UUID, handle string, in FunctionInput) (FunctionState, error) {
	if err := authz.Require(ctx, authz.AppsManage); err != nil {
		return FunctionState{}, err
	}
	if in.Priority < -1000 || in.Priority > 1000 {
		return FunctionState{}, fieldErr("priority", "out_of_range", "Use a number from -1000 to 1000.")
	}
	var out FunctionState
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var version *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT app_version_id FROM apps WHERE id = $1 AND status = 'active'`, appID).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && version == nil) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		exts, err := s.extensions(ctx, *version)
		if err != nil {
			return err
		}
		var ext *Extension
		for i := range exts {
			if exts[i].Kind == "function" && exts[i].Handle == handle {
				ext = &exts[i]
			}
		}
		if ext == nil {
			return errs.NotFound("function_not_found", "This app has no such function.")
		}
		if in.Settings == nil {
			in.Settings = map[string]any{}
		}
		if probs := themepkg.CheckSettingValues(schemaSettings(ext.Config), in.Settings); len(probs) > 0 {
			return errs.Invalid("invalid_settings", probs[0])
		}
		settings, _ := json.Marshal(in.Settings)
		if _, err := tx.Exec(ctx, `INSERT INTO store_function_configs (store_id, app_id, handle, enabled, settings, priority) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (store_id, app_id, handle) DO UPDATE SET enabled = EXCLUDED.enabled, settings = EXCLUDED.settings, priority = EXCLUDED.priority`,
			tx.StoreID(), appID, handle, in.Enabled, settings, in.Priority); err != nil {
			return err
		}
		out = functionState(*ext, map[string]fnConfig{appID.String() + "/" + handle: {enabled: in.Enabled, settings: in.Settings, priority: in.Priority}}, appID)
		action := "app.function_disabled"
		if in.Enabled {
			action = "app.function_enabled"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "app", ResourceID: appID.String(),
			Metadata: map[string]any{"function": handle, "target": ext.Target}})
	})
	return out, err
}

func (s *Service) httpSetFunction(w http.ResponseWriter, r *http.Request) {
	id, err := param(r, "id")
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[FunctionInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.SetFunction(r.Context(), id, chi.URLParam(r, "handle"), in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpFunctionRuns(w http.ResponseWriter, r *http.Request) {
	org, app, ok := orgApp(w, r)
	if !ok {
		return
	}
	out, err := s.FunctionRuns(r.Context(), userID(r), org, app)
	if out == nil {
		out = []FunctionRun{}
	}
	reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
}
