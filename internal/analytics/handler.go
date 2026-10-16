package analytics

import (
	"bytes"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts the Analytics section and Settings › Customer events.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/analytics/dashboard", authz.Decl{Permission: authz.AnalyticsView}, s.httpDashboard)
	rt.Get("/analytics/live", authz.Decl{Permission: authz.AnalyticsView}, s.httpLive)
	rt.Get("/analytics/reports", authz.Decl{Permission: authz.AnalyticsView}, s.httpReports)
	rt.Get("/analytics/reports/{key}", authz.Decl{Permission: authz.AnalyticsView}, s.httpReport)
	rt.Get("/analytics/reports/{key}/export", authz.Decl{Permission: authz.AnalyticsView}, s.httpExport)
	rt.Get("/analytics/schedules", authz.Decl{Permission: authz.AnalyticsView}, s.httpSchedules)
	rt.Post("/analytics/schedules", authz.Decl{Permission: authz.AnalyticsView}, s.httpCreateSchedule)
	rt.Delete("/analytics/schedules/{id}", authz.Decl{Permission: authz.AnalyticsView}, s.httpDeleteSchedule)
	rt.Get("/analytics/settings", authz.Decl{Permission: authz.AnalyticsView}, s.httpSettings)
	rt.Put("/analytics/settings", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdateSettings)
	rt.Get("/customer-events/integrations", authz.Decl{Permission: authz.MarketingView}, s.httpIntegrations)
	rt.Put("/customer-events/integrations/{provider}", authz.Decl{Permission: authz.MarketingManage}, s.httpUpdateIntegration)
	rt.Get("/customer-events/custom-pixels", authz.Decl{Permission: authz.MarketingView}, s.httpCustomPixels)
	rt.Post("/customer-events/custom-pixels", authz.Decl{Permission: authz.MarketingManage}, s.httpSaveCustomPixel)
	rt.Put("/customer-events/custom-pixels/{id}", authz.Decl{Permission: authz.MarketingManage}, s.httpSaveCustomPixel)
	rt.Delete("/customer-events/custom-pixels/{id}", authz.Decl{Permission: authz.MarketingManage}, s.httpDeleteCustomPixel)
}

func reply(w http.ResponseWriter, r *http.Request, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Service) rangeOf(r *http.Request) (Range, error) {
	return ParseRange(r.Context(), r.URL.Query().Get("from"), r.URL.Query().Get("to"))
}

func (s *Service) httpDashboard(w http.ResponseWriter, r *http.Request) {
	rg, err := s.rangeOf(r)
	if err != nil {
		reply(w, r, nil, err)
		return
	}
	d, err := s.Dashboard(r.Context(), rg)
	reply(w, r, d, err)
}

func (s *Service) httpLive(w http.ResponseWriter, r *http.Request) {
	l, err := s.LiveView(r.Context())
	reply(w, r, l, err)
}

func (s *Service) httpReports(w http.ResponseWriter, r *http.Request) {
	reply(w, r, map[string]any{"data": Reports(r.Context())}, nil)
}

func (s *Service) runFrom(r *http.Request, limit int) (Result, error) {
	rg, err := s.rangeOf(r)
	if err != nil {
		return Result{}, err
	}
	return s.RunReport(r.Context(), chi.URLParam(r, "key"), rg, r.URL.Query().Get("group_by"), limit)
}

func (s *Service) httpReport(w http.ResponseWriter, r *http.Request) {
	res, err := s.runFrom(r, 1000)
	reply(w, r, res, err)
}

func (s *Service) httpExport(w http.ResponseWriter, r *http.Request) {
	res, err := s.runFrom(r, 5000)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	headers := make([]string, len(res.Report.Columns))
	for i, c := range res.Report.Columns {
		headers[i] = c.Key
	}
	name := res.Report.Key + "_" + res.Range.From.Format("20060102") + "_" + res.Range.To.Format("20060102")
	var buf bytes.Buffer
	if r.URL.Query().Get("format") == "xlsx" {
		if err := WriteXLSX(&buf, res, headers, res.Report.Key); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.xlsx"`)
	} else {
		buf.WriteString("\xef\xbb\xbf") // Excel opens UTF-8 (Arabic) correctly with a BOM
		if err := WriteCSV(&buf, res, headers); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.csv"`)
	}
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	_, _ = w.Write(buf.Bytes())
}

func (s *Service) httpSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.Schedules(r.Context())
	reply(w, r, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateSchedule(w http.ResponseWriter, r *http.Request) {
	var in Schedule
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		reply(w, r, nil, err)
		return
	}
	out, err := s.CreateSchedule(r.Context(), in)
	if err != nil {
		reply(w, r, nil, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func (s *Service) httpDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		reply(w, r, nil, ErrNotFound)
		return
	}
	reply(w, r, nil, s.DeleteSchedule(r.Context(), id))
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.Settings(r.Context())
	reply(w, r, st, err)
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in Settings
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		reply(w, r, nil, err)
		return
	}
	st, err := s.UpdateSettings(r.Context(), in)
	if err == nil {
		s.purgePixels(r.Context(), current(r.Context()).ID)
		if s.rc != nil {
			_ = s.rc.Del(r.Context(), consentKey(current(r.Context()).ID)).Err()
		}
	}
	reply(w, r, st, err)
}

func (s *Service) httpIntegrations(w http.ResponseWriter, r *http.Request) {
	list, err := s.Integrations(r.Context())
	reply(w, r, map[string]any{"data": list}, err)
}

func (s *Service) httpUpdateIntegration(w http.ResponseWriter, r *http.Request) {
	var in IntegrationInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		reply(w, r, nil, err)
		return
	}
	out, err := s.UpdateIntegration(r.Context(), chi.URLParam(r, "provider"), in)
	reply(w, r, out, err)
}

func (s *Service) httpCustomPixels(w http.ResponseWriter, r *http.Request) {
	list, err := s.CustomPixels(r.Context())
	reply(w, r, map[string]any{"data": list}, err)
}

func (s *Service) httpSaveCustomPixel(w http.ResponseWriter, r *http.Request) {
	var in CustomPixel
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		reply(w, r, nil, err)
		return
	}
	var id *uuid.UUID
	if v := chi.URLParam(r, "id"); v != "" {
		pid, err := uuid.Parse(v)
		if err != nil {
			reply(w, r, nil, ErrNotFound)
			return
		}
		id = &pid
	}
	out, err := s.SaveCustomPixel(r.Context(), id, in)
	reply(w, r, out, err)
}

func (s *Service) httpDeleteCustomPixel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		reply(w, r, nil, ErrNotFound)
		return
	}
	reply(w, r, nil, s.DeleteCustomPixel(r.Context(), id))
}
