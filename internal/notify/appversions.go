package notify

// GET /public/v1/app/version?platform=ios&version=1.2.0 (specs-v2/44 §4):
// the merchant app asks at start whether it must update (a release below
// the platform's minimum, e.g. a broken one) or may.

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// semver compares "1.2.10" style versions (missing parts are 0).
func semver(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func (s *Service) AppVersionHandler(w http.ResponseWriter, r *http.Request) {
	platform, version := r.URL.Query().Get("platform"), r.URL.Query().Get("version")
	if platform != "ios" && platform != "android" {
		httpx.WriteError(w, r, errs.Invalid("invalid_platform", "platform is ios or android."))
		return
	}
	rows, err := s.platform.Query(r.Context(), `SELECT version, min_supported, notes FROM mobile_app_versions WHERE platform = $1`, platform)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defer rows.Close()
	minV, latest, notes := "", "", ""
	for rows.Next() {
		var v, n string
		var min bool
		if err := rows.Scan(&v, &min, &n); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if min && (minV == "" || semver(v, minV) > 0) {
			minV = v
		}
		if latest == "" || semver(v, latest) > 0 {
			latest, notes = v, n
		}
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"min_version": minV, "latest_version": latest, "notes": notes,
		"update_required":  version != "" && minV != "" && semver(version, minV) < 0,
		"update_available": version != "" && latest != "" && semver(version, latest) < 0,
	})
}
