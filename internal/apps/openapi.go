package apps

// The public Admin API's OpenAPI 3.1 document, generated from the routes the
// version mounts and the scope catalog. It is served at
// /admin/api/{version}/openapi.json and committed as
// api/public-admin-{version}.json (a test fails when the surface changes
// and the snapshot wasn't updated).

import (
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

// appRouteTags: public routes that aren't store resources.
var appRouteTags = map[string]string{"/shop": "shop", "/access_scopes": "access_scopes", "/webhooks": "webhooks", "/bulk-operations": "bulk_operations"}

// actionSegments end POST routes that act on a resource (200) rather than
// create one (201).
var actionSegments = map[string]bool{"activate": true, "deactivate": true, "bulk": true, "calculate": true, "complete": true,
	"adjust": true, "disable": true, "enable": true, "receive": true, "ship": true, "move": true, "close": true, "edits": true,
	"mark-paid": true, "reopen": true, "order": true, "delete": true, "check": true, "cancel": true, "cod-confirm": true,
	"hold": true, "ready-for-pickup": true, "release-hold": true, "publish": true, "restore": true, "test": true,
	"resend": true, "track": true, "payment-link": true, "send-invoice": true, "remove": true, "default": true, "rename": true, "file": true, "quotes": true,
	// Launch events (specs-v2/57).
	"schedule": true, "unschedule": true, "start": true, "end": true, "retry": true, "skip": true,
	// Theme files in batches (specs-v2/47).
	"batch": true}

// successExceptions are the routes whose success status the rules in
// successStatuses don't give (checked against real responses by
// internal/adminapi TestAPIResponsesMatchOpenAPI).
var successExceptions = map[string][]string{
	"PATCH /inventory/items/{id}":                         {"204"},
	"PUT /collections/{id}/products/order":                {"204"},
	"POST /collections/{id}/products":                     {"204"},
	"POST /collections/{id}/products/remove":              {"204"},
	"POST /customers/{id}/addresses/{address_id}/default": {"204"},
	"POST /customers/{id}/send-invite":                    {"204"},
	"POST /themes/{id}/code/rename":                       {"204"},
	"POST /themes/{id}/snapshots/{sid}/restore":           {"204"},
	"POST /discounts/{id}/codes/generate":                 {"201"},
	"POST /files/uploads/{id}/complete":                   {"201"},
	"POST /files/imports":                                 {"202"},
	"POST /products/bulk":                                 {"200", "202"}, // 202: large batches run in the background
}

// successStatuses: deletes answer 204, creates 201, everything else 200.
func successStatuses(method, p string) []string {
	if s, ok := successExceptions[method+" "+p]; ok {
		return s
	}
	switch method {
	case http.MethodDelete:
		return []string{"204"}
	case http.MethodPost:
		last := p[strings.LastIndexByte(p, '/')+1:]
		if !strings.HasPrefix(last, "{") && !actionSegments[last] {
			return []string{"201"}
		}
	}
	return []string{"200"}
}

var statusText = map[string]string{"200": "OK", "201": "Created", "202": "Accepted", "204": "No Content"}

// OpenAPI builds the document for a version from the mounted routes
// (prefix is where the public API is mounted, with {version}).
func OpenAPI(reg *authz.Registry, prefix, version, serverURL string) map[string]any {
	paths := map[string]map[string]any{}
	tags := map[string]bool{}
	for _, rt := range reg.Routes() {
		method, full, _ := strings.Cut(rt, " ")
		if !strings.HasPrefix(full, prefix+"/") {
			continue
		}
		p := strings.TrimPrefix(full, prefix)
		tag, scope := "", ""
		if res, ok := RouteResource(method, p); ok {
			tag = res
			if method == http.MethodGet {
				scope = "read_" + res
			} else {
				scope = "write_" + res
			}
		} else {
			for pre, t := range appRouteTags {
				if hasPrefixSegments(p, pre) {
					tag = t
				}
			}
			if tag == "" {
				continue
			}
		}
		tags[tag] = true
		op := map[string]any{
			"operationId": operationID(method, p),
			"summary":     method + " " + p,
			"tags":        []string{tag},
			"responses": map[string]any{
				"401": map[string]any{"$ref": "#/components/responses/Unauthorized"},
				"403": map[string]any{"$ref": "#/components/responses/Forbidden"},
				"404": map[string]any{"$ref": "#/components/responses/NotFound"},
				"422": map[string]any{"$ref": "#/components/responses/Invalid"},
				"429": map[string]any{"$ref": "#/components/responses/RateLimited"},
			},
			"security": []any{map[string]any{"accessToken": []string{}}},
		}
		responses := op["responses"].(map[string]any)
		for _, code := range successStatuses(method, p) {
			if code == "204" {
				responses[code] = map[string]any{"description": statusText[code]}
				continue
			}
			responses[code] = map[string]any{"description": statusText[code], "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}}}
		}
		if scope != "" {
			op["x-sooquna-scope"] = scope
			op["description"] = "Needs the " + scope + " scope (write_ includes read_)."
		}
		var params []any
		for _, m := range pathParam.FindAllStringSubmatch(p, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]any{"type": "string"}})
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
			op["requestBody"] = map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}}}
		}
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		paths[p][strings.ToLower(method)] = op
	}
	tagList := make([]string, 0, len(tags))
	for t := range tags {
		tagList = append(tagList, t)
	}
	sort.Strings(tagList)
	tagDocs := make([]any, 0, len(tagList))
	for _, t := range tagList {
		d := map[string]any{"name": t}
		if sc, ok := authz.ScopeResource(t); ok {
			d["description"] = sc.Description
		}
		tagDocs = append(tagDocs, d)
	}
	problem := map[string]any{"content": map[string]any{"application/problem+json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Problem"}}}}
	resp := func(desc string) map[string]any {
		out := map[string]any{"description": desc}
		for k, v := range problem {
			out[k] = v
		}
		return out
	}
	keys := authz.ScopeKeys()
	scopes := make([]any, 0, len(keys))
	for _, k := range keys {
		scopes = append(scopes, k)
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Sooquna Admin API",
			"version": version,
			"description": "The public Admin API. Authenticate with an app's access token in the X-Sooquna-Access-Token header (or as a bearer " +
				"token). Each app has a bucket of 40 requests that refills at the store plan's rate; see the X-RateLimit-* headers. Lists " +
				"paginate with ?limit= and ?after=<page_info.end_cursor>.",
		},
		"servers":          []any{map[string]any{"url": strings.TrimRight(serverURL, "/") + "/admin/api/" + version}},
		"tags":             tagDocs,
		"paths":            paths,
		"x-scopes":         scopes,
		"x-webhook-topics": topicNames(),
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"accessToken": map[string]any{"type": "apiKey", "in": "header", "name": "X-Sooquna-Access-Token"},
			},
			"schemas": map[string]any{
				"Problem": map[string]any{"type": "object", "properties": map[string]any{
					"type": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"}, "status": map[string]any{"type": "integer"},
					"code": map[string]any{"type": "string"}, "detail": map[string]any{"type": "string"},
					"errors": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
						"field": map[string]any{"type": "string"}, "code": map[string]any{"type": "string"}, "message": map[string]any{"type": "string"}}}},
				}},
			},
			"responses": map[string]any{
				"Unauthorized": resp("Missing, invalid or revoked access token."),
				"Forbidden":    resp("The app lacks the scope this needs."),
				"NotFound":     resp("Not found (or outside the app's access)."),
				"Invalid":      resp("The request didn't pass validation."),
				"RateLimited":  resp("Too many requests; retry after the Retry-After seconds."),
			},
		},
	}
}

func topicNames() []string {
	out := make([]string, len(Topics))
	for i, t := range Topics {
		out[i] = t.Name
	}
	return out
}

func operationID(method, p string) string {
	clean := pathParam.ReplaceAllString(p, "by_$1")
	clean = strings.NewReplacer("/", "_", "-", "_").Replace(strings.Trim(clean, "/"))
	return strings.ToLower(method) + "_" + clean
}

// OpenAPIHandler serves the document for the URL's version.
func (s *Service) OpenAPIHandler(reg *authz.Registry, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, ok := s.versionHeaders(w, r)
		if !ok {
			return
		}
		_ = chi.URLParam(r, "version")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		httpx.WriteJSON(w, http.StatusOK, OpenAPI(reg, prefix, v.Name, s.cfg.APIURL))
	}
}
