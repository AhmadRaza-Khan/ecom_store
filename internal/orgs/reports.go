package orgs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/authz"
)

// Cross-store reports: the same report runs in each store, through that
// store's own report (and the viewer's permissions there), and the rows are
// merged. Counts add up; money is converted into the reporting currency at
// the org's rates and adds up; rates and averages can't be added, so the
// merged report leaves them out (each store's own report keeps them). The
// totals are therefore exactly the sum of the stores' totals.

type StoreReport struct {
	StoreID  uuid.UUID `json:"store_id"`
	Name     string    `json:"name"`
	Currency string    `json:"currency"`
	Included bool      `json:"included"`
	Reason   string    `json:"reason,omitempty"` // no_access | no_rate
	Totals   []any     `json:"totals"`           // in the store's currency
}

type CrossReport struct {
	Report   analytics.ReportDef `json:"report"`
	Currency string              `json:"currency"`
	Range    analytics.Range     `json:"range"`
	Rows     [][]any             `json:"rows"`
	Totals   []any               `json:"totals"`
	Stores   []StoreReport       `json:"stores"`
}

func summable(t string) bool { return t == "money" || t == "int" }

// Report runs key in every org store the viewer can read.
func (s *Service) Report(ctx context.Context, a Actor, orgID uuid.UUID, key string, from, to time.Time) (CrossReport, error) {
	st, err := s.Settings(ctx, a, orgID)
	if err != nil {
		return CrossReport{}, err
	}
	out := CrossReport{Currency: st.ReportingCurrency, Range: analytics.Range{From: from, To: to}, Rows: [][]any{}}
	merged := map[string][]any{}
	var order []string
	for _, store := range st.Stores {
		sr := StoreReport{StoreID: store.ID, Name: store.Name, Currency: store.Currency}
		r := rate(st, store.Currency)
		var res analytics.Result
		ok, err := s.inStore(ctx, a, store.ID, func(ctx context.Context, eff authz.Effective) error {
			if !eff.Has(authz.AnalyticsView) {
				return nil
			}
			var err error
			res, err = s.analytics.RunReport(ctx, key, analytics.Range{From: from, To: to}, "", 5000)
			return err
		})
		var fe interface{ Error() string }
		if errors.As(err, &fe) && errors.Is(err, analytics.ErrNotFound) {
			return out, err
		}
		if err != nil && !isForbidden(err) {
			return out, err
		}
		switch {
		case !ok || err != nil || res.Report.Key == "":
			sr.Reason = "no_access"
		case r == nil:
			sr.Reason = "no_rate"
		default:
			sr.Included, sr.Totals = true, res.Totals
			out.Report = res.Report
			for _, row := range res.Rows {
				k := fmt.Sprint(row[0])
				cur, seen := merged[k]
				if !seen {
					cur = make([]any, len(row))
					cur[0] = row[0]
					order = append(order, k)
				}
				for i := 1; i < len(row) && i < len(res.Report.Columns); i++ {
					switch res.Report.Columns[i].Type {
					case "money":
						cur[i] = round3(toF(cur[i]) + convert(toF(row[i]), r))
					case "int":
						cur[i] = int64(toF(cur[i]) + toF(row[i]))
					default:
						if !seen && res.Report.Columns[i].Type == "text" {
							cur[i] = row[i]
						} else {
							cur[i] = nil // a rate or average: not addable
						}
					}
				}
				merged[k] = cur
			}
		}
		out.Stores = append(out.Stores, sr)
	}
	for _, k := range order {
		out.Rows = append(out.Rows, merged[k])
	}
	out.Totals = make([]any, len(out.Report.Columns))
	for i, c := range out.Report.Columns {
		if !summable(c.Type) {
			continue
		}
		var sum float64
		for _, sr := range out.Stores {
			if !sr.Included || i >= len(sr.Totals) {
				continue
			}
			v := toF(sr.Totals[i])
			if c.Type == "money" {
				v = convert(v, rate(st, sr.Currency))
			}
			sum += v
		}
		if c.Type == "int" {
			out.Totals[i] = int64(sum)
		} else {
			out.Totals[i] = round3(sum)
		}
	}
	return out, nil
}

func isForbidden(err error) bool {
	return errors.Is(err, authz.ErrForbidden)
}

func toF(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	}
	return 0
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
