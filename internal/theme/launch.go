package theme

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Helpers for scheduled publishing and launch events (specs-v2/57), in the
// caller's transaction.

// MainIn is the live theme's id (uuid.Nil: none yet).
func (s *Service) MainIn(ctx context.Context, tx db.TenantTx) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM themes WHERE role = 'main'`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}

// ThemeIn is a theme (ErrNotFound when it isn't the store's).
func (s *Service) ThemeIn(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Theme, error) {
	return getTheme(ctx, tx, id, false)
}

// CheckIn lists a theme's errors (a theme with errors can't go live).
func (s *Service) CheckIn(ctx context.Context, tx db.TenantTx, id uuid.UUID) ([]themepkg.Problem, error) {
	files, err := s.files(ctx, tx, id, true)
	if err != nil {
		return nil, err
	}
	return themepkg.Errors(themepkg.Check(files)), nil
}

// FileIn reads a theme file (ok false: there's none).
func (s *Service) FileIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, path string) (content []byte, ok bool, err error) {
	b, _, err := s.Asset(ctx, tx, id, path)
	if errors.Is(err, ErrFileNotFound) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// WriteFileIn saves a theme's JSON file (a template, section group or
// settings_data). The live theme refuses files with errors; nil content
// removes the file (a revert of one that didn't exist).
func (s *Service) WriteFileIn(ctx context.Context, tx db.TenantTx, id uuid.UUID, path string, content []byte) error {
	if !themepkg.ValidPath(path) || themepkg.IsBinary(path) {
		return errs.Invalid("invalid_path", "This file can't be part of a theme.")
	}
	t, err := getTheme(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if content == nil {
		if err := s.removeRaw(ctx, tx, id, path); err != nil {
			return err
		}
		return s.changed(ctx, tx, id, "theme.file_deleted", map[string]any{"path": path, "launch": true})
	}
	probs, err := s.checkWith(ctx, tx, id, path, content)
	if err != nil {
		return err
	}
	if e := themepkg.Errors(probs); len(e) > 0 && t.Role == "main" {
		return InvalidTheme(e)
	}
	if err := s.putRaw(ctx, tx, id, path, content); err != nil {
		return err
	}
	if err := setProblems(ctx, tx, id, path, probs); err != nil {
		return err
	}
	return s.changed(ctx, tx, id, "theme.file_saved", map[string]any{"path": path, "launch": true})
}

// PurgePages drops the store's cached pages (after the caller's commit).
func (s *Service) PurgePages(ctx context.Context) { s.purgePages(ctx) }
