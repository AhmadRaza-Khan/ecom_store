package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/ai/router"
	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Tools the model may call (brief section 4). Every tool runs server side
// with the merchant's own permissions, scoped to the session's store (the
// model never names a store), and write tools only touch the job's
// changeset. Inputs are decoded strictly: unknown fields are refused.

type toolKind int

const (
	readTool toolKind = iota
	writeTool
	controlTool
)

type tool struct {
	def   llm.Tool
	kind  toolKind
	theme bool // needs the picked theme
	code  bool // needs code editing permission
	run   func(tc *toolCtx, raw json.RawMessage) (any, error)
}

// toolCtx is one job's state as tools see it.
type toolCtx struct {
	s        *Service
	ctx      context.Context
	job      *Job
	themeID  *uuid.UUID
	csID     uuid.UUID
	profile  StoreProfile
	canCode  bool
	images   []imageRef // images to show the model with the next tool result
	asked    string     // ask_merchant question
	finished string     // finish summary
	planDone bool       // the model said its plan is done (de-escalation)
	// validation state for the router
	lastValidationFailed bool
}

type imageRef struct{ URL, Note string }

// toolError is what the model sees when a call fails: a message to act on.
type toolError struct{ Message string }

func (e toolError) Error() string { return e.Message }

func badInput(format string, a ...any) error { return toolError{Message: fmt.Sprintf(format, a...)} }

// decode reads tool input strictly into T.
func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, badInput("Invalid input: %v", err)
	}
	return v, nil
}

// obj is a JSON schema object with the given properties; every property
// in required must be present and no others are allowed.
func obj(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func integer(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func enum(desc string, vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": vals, "description": desc}
}
func anyObj(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc, "additionalProperties": true}
}

// registry is every tool, by name.
var registry = map[string]*tool{}

func register(t *tool) { registry[t.def.Name] = t }

// toolsFor picks the tools a job gets: reads and controls always, theme
// tools on theme jobs with a picked theme, content tools on content jobs.
// The list is in a fixed order so it's part of the cached prefix.
func toolsFor(task string, hasTheme, canCode bool) ([]*tool, []llm.Tool) {
	themeJob := task == router.ThemeSettings || task == router.CustomSection || task == router.Redesign || task == router.ShortAnswer || task == router.Content
	var out []*tool
	for _, name := range toolOrder {
		t := registry[name]
		if t == nil {
			continue
		}
		if t.theme && !(hasTheme && themeJob) || t.code && !canCode {
			continue
		}
		out = append(out, t)
	}
	defs := make([]llm.Tool, len(out))
	for i, t := range out {
		defs[i] = t.def
	}
	return out, defs
}

var toolOrder = []string{
	// read
	"get_store_profile", "get_theme_contract", "list_template_sections", "read_theme_file", "get_locale_strings",
	"list_products", "get_product", "list_collections", "get_collection", "list_pages", "get_page",
	"analyze_image", "run_seo_audit",
	// write: theme
	"set_theme_settings", "apply_preset", "add_section", "update_section_settings", "move_section", "remove_section",
	"add_block", "remove_block", "create_custom_section", "set_locale_strings",
	// write: content
	"update_product_content", "update_collection_content", "update_page_content", "update_image_alt", "update_home_seo",
	// control
	"validate_changeset", "render_preview", "ask_merchant", "finish",
}

// call runs one tool and turns its result into what the model reads.
func (tc *toolCtx) call(name string, raw json.RawMessage) (string, bool) {
	t := registry[name]
	if t == nil {
		return fmt.Sprintf("There is no tool %q.", name), true
	}
	res, err := t.run(tc, raw)
	isErr := err != nil
	var text string
	switch {
	case err == nil:
		switch v := res.(type) {
		case string:
			text = v
		default:
			b, _ := json.Marshal(v)
			text = string(b)
		}
	default:
		text = toolMessage(err)
	}
	_ = tc.s.inStore(tc.ctx, func(tx db.TenantTx) error {
		return recordToolCall(tc.ctx, tx, tc.job.ID, name, raw, json.RawMessage(safeJSON(text)), isErr)
	})
	return text, isErr
}

// toolMessage explains an error to the model without leaking internals.
func toolMessage(err error) string {
	var te toolError
	if errors.As(err, &te) {
		return te.Message
	}
	if e := errs.As(err); e.Kind != errs.KindInternal {
		msg := e.Message
		for _, f := range e.Fields {
			if f.Message != "" && !strings.Contains(msg, f.Message) {
				msg += "\n- " + f.Message
			} else {
				msg += " (" + f.Field + ": " + f.Code + ")"
			}
		}
		return msg
	}
	return "That didn't work because of an internal error. Try a different approach or finish and tell the merchant."
}

func safeJSON(text string) []byte {
	if json.Valid([]byte(text)) {
		return []byte(text)
	}
	b, _ := json.Marshal(map[string]string{"text": text})
	return b
}

// issuesText is validation output for the model.
func issuesText(is []validate.Issue) map[string]any {
	errsOnly := validate.Errors(is)
	return map[string]any{"ok": len(errsOnly) == 0, "errors": errsOnly, "warnings": len(is) - len(errsOnly),
		"next": map[bool]string{true: "All checks pass.", false: "Fix every error, then validate again."}[len(errsOnly) == 0]}
}

// labelOf is a short human label for an object ("Linen abaya").
func labelOf(kind, title string) string {
	if title == "" {
		return strings.ToUpper(kind[:1]) + kind[1:]
	}
	return truncate(title, 60)
}

type llmTool = llm.Tool
