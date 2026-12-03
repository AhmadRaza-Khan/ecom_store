package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Theme is a store's theme.
type Theme struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"` // main | unpublished | development
	UpdatedAt time.Time `json:"updated_at"`
}

type remoteFile struct {
	Path string `json:"path"`
	Sha  string `json:"sha"`
	Size int    `json:"size"`
}

func (c *Client) Themes(ctx context.Context) ([]Theme, error) {
	var r struct {
		Data []Theme `json:"data"`
	}
	err := c.Do(ctx, http.MethodGet, c.S("/themes"), nil, &r)
	return r.Data, err
}

// FindTheme: an id, a name, or "live" (the published theme).
func (c *Client) FindTheme(ctx context.Context, ref string) (Theme, error) {
	list, err := c.Themes(ctx)
	if err != nil {
		return Theme{}, err
	}
	for _, t := range list {
		if t.ID == ref || strings.EqualFold(t.Name, ref) || ref == "live" && t.Role == "main" {
			return t, nil
		}
	}
	return Theme{}, fmt.Errorf("no theme %q in this store (sooquna theme list shows them)", ref)
}

func (c *Client) remoteFiles(ctx context.Context, themeID string) (map[string]remoteFile, error) {
	var r struct {
		Data []remoteFile `json:"data"`
	}
	if err := c.Do(ctx, http.MethodGet, c.S("/themes/"+themeID+"/files"), nil, &r); err != nil {
		return nil, err
	}
	out := make(map[string]remoteFile, len(r.Data))
	for _, f := range r.Data {
		out[f.Path] = f
	}
	return out, nil
}

func (c *Client) rawFile(ctx context.Context, themeID, p string) ([]byte, error) {
	var b []byte
	err := c.Do(ctx, http.MethodGet, c.S("/themes/"+themeID+"/files/raw?path="+url.QueryEscape(p)), nil, &b)
	return b, err
}

// Pull writes the theme's files that differ from the local ones; with
// clean, local theme files the theme doesn't have are removed.
func (c *Client) Pull(ctx context.Context, themeID, dir string, f Filter, clean bool, out io.Writer) (changed int, err error) {
	remote, err := c.remoteFiles(ctx, themeID)
	if err != nil {
		return 0, err
	}
	local, err := ReadLocal(dir, f)
	if err != nil {
		return 0, err
	}
	paths := make([]string, 0, len(remote))
	for p := range remote {
		if f.Keep(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		if l, ok := local[p]; ok && l.Sha == remote[p].Sha {
			continue
		}
		b, err := c.rawFile(ctx, themeID, p)
		if err != nil {
			return changed, fmt.Errorf("%s: %w", p, err)
		}
		if err := writeLocal(dir, p, b); err != nil {
			return changed, err
		}
		fmt.Fprintln(out, "  ↓ "+p)
		changed++
	}
	if clean {
		for p := range local {
			if _, ok := remote[p]; !ok {
				if err := removeLocal(dir, p); err != nil {
					return changed, err
				}
				fmt.Fprintln(out, "  ✕ "+p)
				changed++
			}
		}
	}
	return changed, nil
}

// batchFile is one entry of POST /themes/{id}/files/batch.
type batchFile struct {
	Path          string  `json:"path"`
	Content       *string `json:"content,omitempty"`
	ContentBase64 *string `json:"content_base64,omitempty"`
	Delete        bool    `json:"delete,omitempty"`
}

type batchResult struct {
	Path     string             `json:"path"`
	Status   string             `json:"status"`
	Errors   []themepkg.Problem `json:"errors"`
	Warnings []themepkg.Problem `json:"warnings"`
}

// PushResult says what a push did.
type PushResult struct {
	Saved, Deleted int
	Failed         []batchResult
}

// Push uploads the local files that differ (by checksum), 50 at a time;
// with clean, theme files missing locally are deleted.
func (c *Client) Push(ctx context.Context, themeID, dir string, f Filter, clean bool, out io.Writer) (PushResult, error) {
	var res PushResult
	remote, err := c.remoteFiles(ctx, themeID)
	if err != nil {
		return res, err
	}
	local, err := ReadLocal(dir, f)
	if err != nil {
		return res, err
	}
	var todo []batchFile
	for _, p := range sortedKeys(local) {
		if r, ok := remote[p]; ok && r.Sha == local[p].Sha {
			continue
		}
		todo = append(todo, fileEntry(local[p]))
	}
	if clean {
		for p := range remote {
			if _, ok := local[p]; !ok && f.Keep(p) {
				todo = append(todo, batchFile{Path: p, Delete: true})
			}
		}
	}
	return res, c.sendBatches(ctx, themeID, todo, &res, out)
}

func fileEntry(l LocalFile) batchFile {
	if themepkg.IsBinary(l.Path) {
		s := base64.StdEncoding.EncodeToString(l.Data)
		return batchFile{Path: l.Path, ContentBase64: &s}
	}
	s := string(l.Data)
	return batchFile{Path: l.Path, Content: &s}
}

func (c *Client) sendBatches(ctx context.Context, themeID string, todo []batchFile, res *PushResult, out io.Writer) error {
	// Layout and config files reference the rest: send them last, so the
	// files they need are there when they're checked.
	sort.SliceStable(todo, func(i, j int) bool { return weight(todo[i].Path) < weight(todo[j].Path) })
	for start := 0; start < len(todo); start += 50 {
		end := min(start+50, len(todo))
		var r struct {
			Files []batchResult `json:"files"`
		}
		if err := c.Do(ctx, http.MethodPost, c.S("/themes/"+themeID+"/files/batch"), map[string]any{"files": todo[start:end]}, &r); err != nil {
			return err
		}
		for _, f := range r.Files {
			switch f.Status {
			case "saved":
				res.Saved++
				fmt.Fprintln(out, "  ↑ "+f.Path)
			case "deleted":
				res.Deleted++
				fmt.Fprintln(out, "  ✕ "+f.Path)
			case "failed":
				res.Failed = append(res.Failed, f)
				for _, e := range f.Errors {
					fmt.Fprintf(out, "  ✗ %s%s: %s\n", f.Path, lineOf(e.Line), e.Message)
				}
			}
			for _, w := range f.Warnings {
				fmt.Fprintf(out, "  ! %s%s: %s\n", f.Path, lineOf(w.Line), w.Message)
			}
		}
	}
	return nil
}

func weight(p string) int {
	switch {
	case strings.HasPrefix(p, "config/"), strings.HasPrefix(p, "templates/"), strings.HasPrefix(p, "layout/"):
		return 2
	case strings.HasPrefix(p, "sections/"):
		return 1
	}
	return 0
}

func lineOf(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(":%d", n)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Check runs the theme check on local files (the same package as the
// platform's): problems, and whether any is an error.
func Check(files themepkg.Files) ([]themepkg.Problem, bool) {
	probs := themepkg.Check(files)
	sort.SliceStable(probs, func(i, j int) bool {
		if probs[i].Path != probs[j].Path {
			return probs[i].Path < probs[j].Path
		}
		return probs[i].Line < probs[j].Line
	})
	return probs, len(themepkg.Errors(probs)) > 0
}

// CreateUnpublished uploads the folder as a new unpublished theme.
func (c *Client) CreateUnpublished(ctx context.Context, files themepkg.Files) (Theme, error) {
	z, err := Zip(files)
	if err != nil {
		return Theme{}, err
	}
	var t Theme
	err = c.Do(ctx, http.MethodPost, c.S("/themes/upload"), z, &t)
	return t, err
}

// Development finds the user's development theme for this computer, or
// makes one from the folder.
func (c *Client) Development(ctx context.Context, name string, files themepkg.Files) (Theme, bool, error) {
	list, err := c.Themes(ctx)
	if err != nil {
		return Theme{}, false, err
	}
	for _, t := range list {
		if t.Role == "development" && t.Name == name {
			return t, false, nil
		}
	}
	z, err := Zip(files)
	if err != nil {
		return Theme{}, false, err
	}
	var t Theme
	err = c.Do(ctx, http.MethodPost, c.S("/themes/development?name="+url.QueryEscape(name)), z, &t)
	return t, true, err
}

func (c *Client) Publish(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, c.S("/themes/"+id+"/publish"), map[string]any{}, nil)
}

func (c *Client) DeleteTheme(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, c.S("/themes/"+id), nil, nil)
}

// Share is a preview link anyone can open (no sign-in) for a while.
func (c *Client) Share(ctx context.Context, id string) (string, error) {
	var p struct {
		URL string `json:"url"`
	}
	err := c.Do(ctx, http.MethodPost, c.S("/themes/"+id+"/preview"), map[string]any{}, &p)
	if err == nil && p.URL == "" {
		err = errors.New("no preview link")
	}
	return p.URL, err
}
