package traces

import (
	"time"
)

func nullFloat(v float64) any {
	if v == 0 {
		return nil
	}
	return v
}

// WebVitalsSummary aggregates p75 of each Core Web Vital over a window.
type WebVitalsSummary struct {
	LCP  float64 `json:"lcpP75"`
	INP  float64 `json:"inpP75"`
	CLS  float64 `json:"clsP75"`
	FCP  float64 `json:"fcpP75"`
	TTFB float64 `json:"ttfbP75"`
	Count int64  `json:"count"`
}

// WebVitals computes p75 of each vital from stored transactions that reported
// them, over the window since.
func (s *Store) WebVitals(projectID int64, since time.Time) (WebVitalsSummary, error) {
	// time import needed
	_ = time.Now
	var out WebVitalsSummary
	sinceStr := since.UTC().Format(time.RFC3339Nano)
	// count
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM transactions WHERE project_id = ? AND timestamp >= ? AND (lcp_ms IS NOT NULL OR inp_ms IS NOT NULL OR cls IS NOT NULL)`,
		projectID, sinceStr).Scan(&out.Count); err != nil {
		return out, err
	}
	// collect values
	collect := func(col string) []float64 {
		rows, err := s.db.Query(`SELECT `+col+` FROM transactions WHERE project_id = ? AND timestamp >= ? AND `+col+` IS NOT NULL`,
			projectID, sinceStr)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var vals []float64
		for rows.Next() {
			var v float64
			if err := rows.Scan(&v); err == nil {
				vals = append(vals, v)
			}
		}
		return vals
	}
	p75 := func(vals []float64) float64 {
		if len(vals) == 0 {
			return 0
		}
		sorted := append([]float64(nil), vals...)
		// simple sort
		for i := 1; i < len(sorted); i++ {
			for j := i; j > 0 && sorted[j-1] > sorted[j]; j-- {
				sorted[j-1], sorted[j] = sorted[j], sorted[j-1]
			}
		}
		return percentileNearestRank(sorted, 0.75)
	}
	out.LCP = p75(collect("lcp_ms"))
	out.INP = p75(collect("inp_ms"))
	out.CLS = p75(collect("cls"))
	out.FCP = p75(collect("fcp_ms"))
	out.TTFB = p75(collect("ttfb_ms"))
	return out, nil
}