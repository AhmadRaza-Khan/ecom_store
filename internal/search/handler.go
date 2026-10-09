package search

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts admin search (§7).
func (s *Service) StoreRoutes(rt *authz.Router) {
	member := authz.Decl{AnyMember: true} // each result type checks its own permission
	c := authz.Decl{Permission: authz.OnlineContent}
	rt.Get("/search", member, s.httpAdmin)
	rt.Post("/search/token", authz.Decl{AnyMember: true, NoAudit: true, Why: "issues a read-only, store-scoped search token"}, s.httpToken)
	rt.Get("/search/overview", c, s.httpOverview)
	rt.Get("/search/filters", c, s.httpFilters)
	rt.Put("/search/filters", c, s.httpSaveFilters)
	rt.Get("/search/filter-choices", c, s.httpFilterChoices)
	rt.Get("/search/synonyms", c, s.httpSynonyms)
	rt.Post("/search/synonyms", c, s.httpCreateSynonym)
	rt.Put("/search/synonyms/{id}", c, s.httpUpdateSynonym)
	rt.Delete("/search/synonyms/{id}", c, s.httpDeleteSynonym)
	rt.Post("/search/reindex", c, s.httpReindex)
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func (s *Service) httpAdmin(w http.ResponseWriter, r *http.Request) {
	var types []string
	if t := r.URL.Query().Get("types"); t != "" {
		types = strings.Split(t, ",")
	}
	out, err := s.Admin(r.Context(), r.URL.Query().Get("q"), types, 6)
	respond(w, r, http.StatusOK, map[string]any{"results": out}, err)
}

func (s *Service) httpToken(w http.ResponseWriter, r *http.Request) {
	t, err := s.Token(r.Context())
	respond(w, r, http.StatusOK, t, err)
}

type termStat struct {
	Term     string `json:"term"`
	Searches int    `json:"searches"`
	Results  int    `json:"results"`
}

// httpOverview: index status and the last 30 days' searches (top, and
// those that found nothing).
func (s *Service) httpOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{"enabled": s.Enabled(), "top": []termStat{}, "no_results": []termStat{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		for key, where := range map[string]string{"top": "results > 0", "no_results": "results = 0"} {
			rows, err := tx.Query(ctx, `SELECT term, sum(searches)::int, (array_agg(results ORDER BY day DESC))[1] FROM search_terms
				WHERE day > current_date - 30 AND `+where+` GROUP BY term ORDER BY 2 DESC, term LIMIT 20`)
			if err != nil {
				return err
			}
			list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (termStat, error) {
				var t termStat
				return t, row.Scan(&t.Term, &t.Searches, &t.Results)
			})
			if err != nil {
				return err
			}
			out[key] = list
		}
		return nil
	})
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpFilters(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListFilters(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpSaveFilters(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Filters []FilterSpec `json:"filters"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	list, err := s.SaveFilters(r.Context(), in.Filters)
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpFilterChoices(w http.ResponseWriter, r *http.Request) {
	list, err := s.FilterChoices(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpSynonyms(w http.ResponseWriter, r *http.Request) {
	list, err := s.Synonyms(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func decodeTerms(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	var in struct {
		Terms []string `json:"terms"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return nil, false
	}
	return in.Terms, true
}

func (s *Service) httpCreateSynonym(w http.ResponseWriter, r *http.Request) {
	terms, ok := decodeTerms(w, r)
	if !ok {
		return
	}
	x, err := s.SaveSynonym(r.Context(), nil, terms)
	respond(w, r, http.StatusCreated, x, err)
}

func synonymID(w http.ResponseWriter, r *http.Request) (*uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("synonym_not_found", "Synonym group not found."))
		return nil, false
	}
	return &id, true
}

func (s *Service) httpUpdateSynonym(w http.ResponseWriter, r *http.Request) {
	id, ok := synonymID(w, r)
	if !ok {
		return
	}
	terms, ok := decodeTerms(w, r)
	if !ok {
		return
	}
	x, err := s.SaveSynonym(r.Context(), id, terms)
	respond(w, r, http.StatusOK, x, err)
}

func (s *Service) httpDeleteSynonym(w http.ResponseWriter, r *http.Request) {
	id, ok := synonymID(w, r)
	if !ok {
		return
	}
	if _, err := s.SaveSynonym(r.Context(), id, nil); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpReindex(w http.ResponseWriter, r *http.Request) {
	respond(w, r, http.StatusAccepted, map[string]any{"queued": true}, s.Reindex(r.Context()))
}
