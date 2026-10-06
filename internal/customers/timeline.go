package customers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

var ErrCommentNotFound = errs.NotFound("comment_not_found", "Comment not found.")

type Author struct {
	Type string `json:"type"` // user | customer | system | api_client
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

type TimelineEntry struct {
	ID        uuid.UUID      `json:"id"`
	Kind      string         `json:"kind"` // event | comment
	Verb      string         `json:"verb"`
	Message   string         `json:"message"`
	Data      map[string]any `json:"data"`
	Author    Author         `json:"author"`
	CreatedAt time.Time      `json:"created_at"`
	EditedAt  *time.Time     `json:"edited_at"`
	Editable  bool           `json:"editable"`
}

type timelineCursor struct {
	At time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

func (s *Service) entryView(ctx context.Context, e customersdb.CustomerEvent) TimelineEntry {
	out := TimelineEntry{ID: e.ID, Kind: e.Kind, Verb: e.Verb, Message: e.Message, Data: map[string]any{},
		Author: Author{Type: e.AuthorType, ID: e.AuthorID, Name: e.AuthorName}, CreatedAt: e.CreatedAt, EditedAt: e.EditedAt}
	_ = json.Unmarshal(e.Data, &out.Data)
	a := audit.ActorFrom(ctx)
	out.Editable = e.Kind == "comment" && e.AuthorType == "user" && e.AuthorID == a.ID
	return out
}

// Timeline returns events and comments, newest first.
func (s *Service) Timeline(ctx context.Context, customerID uuid.UUID, after string, limit int) ([]TimelineEntry, PageInfo, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, PageInfo{}, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	p := customersdb.ListEventsParams{CustomerID: customerID, Lim: int32(limit + 1)} //nolint:gosec // bounded
	if after != "" {
		raw, err := base64.RawURLEncoding.DecodeString(after)
		var c timelineCursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return nil, PageInfo{}, errBadCursor
		}
		p.BeforeAt, p.BeforeID = &c.At, &c.ID
	}
	out := []TimelineEntry{}
	var info PageInfo
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		c, err := s.resolve(ctx, q, customerID)
		if err != nil {
			return err
		}
		p.CustomerID = c.ID
		rows, err := q.ListEvents(ctx, p)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows, info.HasNextPage = rows[:limit], true
			last := rows[limit-1]
			raw, _ := json.Marshal(timelineCursor{At: last.CreatedAt, ID: last.ID})
			info.EndCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		for _, e := range rows {
			out = append(out, s.entryView(ctx, e))
		}
		return nil
	})
	return out, info, err
}

func commentBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", fieldErr("body", "required", "Write a comment.")
	}
	if utf8.RuneCountInString(body) > 5000 {
		return "", fieldErr("body", "too_long", "Comments can be at most 5,000 characters.")
	}
	return body, nil
}

// AddComment posts a staff comment on the customer's timeline.
func (s *Service) AddComment(ctx context.Context, customerID uuid.UUID, body string) (TimelineEntry, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return TimelineEntry{}, err
	}
	body, err := commentBody(body)
	if err != nil {
		return TimelineEntry{}, err
	}
	var out TimelineEntry
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := mustGet(ctx, q, customerID); err != nil {
			return err
		}
		a := audit.ActorFrom(ctx)
		e, err := q.InsertEvent(ctx, customersdb.InsertEventParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: customerID, Kind: "comment",
			Verb: "comment", Message: body, Data: []byte("{}"), AuthorType: a.Type, AuthorID: a.ID, AuthorName: a.Name})
		if err != nil {
			return err
		}
		out = s.entryView(ctx, e)
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.comment_added", ResourceType: resourceCustomer, ResourceID: customerID.String(),
			Metadata: map[string]any{"comment_id": e.ID.String()}})
	})
	return out, err
}

// EditComment changes the author's own comment.
func (s *Service) EditComment(ctx context.Context, customerID, commentID uuid.UUID, body string) (TimelineEntry, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return TimelineEntry{}, err
	}
	body, err := commentBody(body)
	if err != nil {
		return TimelineEntry{}, err
	}
	var out TimelineEntry
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		cur, err := q.GetComment(ctx, customersdb.GetCommentParams{CustomerID: customerID, ID: commentID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCommentNotFound
		}
		if err != nil {
			return err
		}
		if a := audit.ActorFrom(ctx); cur.AuthorType != "user" || cur.AuthorID != a.ID {
			return errs.Forbidden("not_author", "Only the author can edit a comment.")
		}
		e, err := q.UpdateComment(ctx, customersdb.UpdateCommentParams{CustomerID: customerID, ID: commentID, Message: body})
		if err != nil {
			return err
		}
		out = s.entryView(ctx, e)
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.comment_edited", ResourceType: resourceCustomer, ResourceID: customerID.String(),
			Metadata: map[string]any{"comment_id": commentID.String()}})
	})
	return out, err
}

// DeleteComment removes a comment: the author's own, or any with customers.delete.
func (s *Service) DeleteComment(ctx context.Context, customerID, commentID uuid.UUID) error {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		cur, err := q.GetComment(ctx, customersdb.GetCommentParams{CustomerID: customerID, ID: commentID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCommentNotFound
		}
		if err != nil {
			return err
		}
		a := audit.ActorFrom(ctx)
		if (cur.AuthorType != "user" || cur.AuthorID != a.ID) && authz.Require(ctx, authz.CustomersDelete) != nil {
			return errs.Forbidden("not_author", "Only the author can delete this comment.")
		}
		if _, err := q.DeleteComment(ctx, customersdb.DeleteCommentParams{CustomerID: customerID, ID: commentID}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.comment_deleted", ResourceType: resourceCustomer, ResourceID: customerID.String(),
			Metadata: map[string]any{"comment_id": commentID.String()}})
	})
}
