package httpserver

import (
	"sort"
	"strings"

	"github.com/philippdormann/splat/internal/traces"
)

// traceDuplicateThreshold is the repeated-shape cutoff: the same count the
// N+1 detector uses, so summary.repeated shows the detector's shapes.
const traceDuplicateThreshold = 3

type traceOpCount struct {
	op    string
	count int
}

type traceDBKey struct {
	op          string
	description string
}

type traceProcDBKey struct {
	procedure   string
	op          string
	description string
}

type traceProcCount struct {
	procedure string
	count     int
}

// traceSpanSummary computes server-side duplicate counts for a trace detail
// response, so callers (the get_trace MCP tool in particular) do not have to
// fetch every span and walk parentSpanId chains themselves. The raw spans
// array is unchanged; this block sits alongside it.
//
// DB spans (traces.IsDatabaseOp) are counted by exact (op, description) -
// the grouping key of traces.Store.NPlusOne, minus its per-transaction
// split. summary.repeated is the trace-wide subset of dbByDescription with
// count >= traceDuplicateThreshold, and both lists carry a byProcedure
// breakdown. summary.byProcedure groups the same counts per procedure,
// each with its own >= threshold subset. Procedure attribution walks
// parentSpanId to the first orpc.<procedure> ancestor (an op of "orpc" with
// the procedure as its description counts too), falling back to the owning
// transaction's name, then to the root span's op/description.
func traceSpanSummary(txns []traces.Transaction, spans []traces.Span) map[string]any {
	bySpanID := make(map[string]traces.Span, len(spans))
	for _, sp := range spans {
		if id := strings.TrimSpace(sp.SpanID); id != "" {
			if _, dup := bySpanID[id]; !dup {
				bySpanID[id] = sp
			}
		}
	}
	txnBySpanID := make(map[string]traces.Transaction, len(txns))
	txnByID := make(map[int64]traces.Transaction, len(txns))
	for _, t := range txns {
		if id := strings.TrimSpace(t.SpanID); id != "" {
			if _, dup := txnBySpanID[id]; !dup {
				txnBySpanID[id] = t
			}
		}
		if _, dup := txnByID[t.ID]; !dup {
			txnByID[t.ID] = t
		}
	}

	byOp := map[string]int{}
	dbTotal := map[traceDBKey]int{}
	dbByProc := map[traceProcDBKey]int{}
	procSpans := map[string]int{}
	procDB := map[string]int{}
	for _, sp := range spans {
		op := strings.TrimSpace(sp.Op)
		byOp[op]++
		procedure := traceSpanProcedure(sp, bySpanID, txnBySpanID, txnByID)
		procSpans[procedure]++
		if traces.IsDatabaseOp(sp.Op) {
			key := traceDBKey{op: op, description: sp.Description}
			dbTotal[key]++
			dbByProc[traceProcDBKey{procedure: procedure, op: op, description: sp.Description}]++
			procDB[procedure]++
		}
	}

	// Overall op counts, busiest first.
	opCounts := make([]traceOpCount, 0, len(byOp))
	for op, count := range byOp {
		opCounts = append(opCounts, traceOpCount{op: op, count: count})
	}
	sort.Slice(opCounts, func(i, j int) bool {
		if opCounts[i].count != opCounts[j].count {
			return opCounts[i].count > opCounts[j].count
		}
		return opCounts[i].op < opCounts[j].op
	})
	byOpJSON := make([]map[string]any, 0, len(opCounts))
	for _, o := range opCounts {
		byOpJSON = append(byOpJSON, map[string]any{"op": o.op, "count": o.count})
	}

	// Trace-wide DB counts by (op, description), split by procedure.
	type dbEntry struct {
		key   traceDBKey
		count int
		procs []traceProcCount
	}
	entries := make([]dbEntry, 0, len(dbTotal))
	procsByKey := map[traceDBKey][]traceProcCount{}
	for pk, count := range dbByProc {
		k := traceDBKey{op: pk.op, description: pk.description}
		procsByKey[k] = append(procsByKey[k], traceProcCount{procedure: pk.procedure, count: count})
	}
	for key, count := range dbTotal {
		procs := procsByKey[key]
		sort.Slice(procs, func(i, j int) bool {
			if procs[i].count != procs[j].count {
				return procs[i].count > procs[j].count
			}
			return procs[i].procedure < procs[j].procedure
		})
		entries = append(entries, dbEntry{key: key, count: count, procs: procs})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].count != entries[j].count {
			return entries[i].count > entries[j].count
		}
		if entries[i].key.description != entries[j].key.description {
			return entries[i].key.description < entries[j].key.description
		}
		return entries[i].key.op < entries[j].key.op
	})
	dbJSON := make([]map[string]any, 0, len(entries))
	repeatedJSON := make([]map[string]any, 0)
	for _, e := range entries {
		procsJSON := make([]map[string]any, 0, len(e.procs))
		for _, p := range e.procs {
			procsJSON = append(procsJSON, map[string]any{"procedure": p.procedure, "count": p.count})
		}
		entry := map[string]any{
			"op": e.key.op, "description": e.key.description, "count": e.count,
			"byProcedure": procsJSON,
		}
		dbJSON = append(dbJSON, entry)
		if e.count >= traceDuplicateThreshold {
			repeatedJSON = append(repeatedJSON, entry)
		}
	}

	// The same DB counts grouped per procedure, with a per-procedure
	// repeated subset judged within that procedure alone.
	procDBEntries := map[string][]dbEntry{}
	for pk, count := range dbByProc {
		procDBEntries[pk.procedure] = append(procDBEntries[pk.procedure], dbEntry{
			key:   traceDBKey{op: pk.op, description: pk.description},
			count: count,
		})
	}
	type procEntry struct {
		procedure string
		spanCount int
		dbCount   int
		descs     []map[string]any
		repeated  []map[string]any
	}
	procEntries := make([]procEntry, 0, len(procSpans))
	for procedure, spanCount := range procSpans {
		descs := procDBEntries[procedure]
		sort.Slice(descs, func(i, j int) bool {
			if descs[i].count != descs[j].count {
				return descs[i].count > descs[j].count
			}
			if descs[i].key.description != descs[j].key.description {
				return descs[i].key.description < descs[j].key.description
			}
			return descs[i].key.op < descs[j].key.op
		})
		descsJSON := make([]map[string]any, 0, len(descs))
		repeated := make([]map[string]any, 0)
		for _, d := range descs {
			entry := map[string]any{"op": d.key.op, "description": d.key.description, "count": d.count}
			descsJSON = append(descsJSON, entry)
			if d.count >= traceDuplicateThreshold {
				repeated = append(repeated, entry)
			}
		}
		procEntries = append(procEntries, procEntry{
			procedure: procedure, spanCount: spanCount, dbCount: procDB[procedure],
			descs: descsJSON, repeated: repeated,
		})
	}
	sort.Slice(procEntries, func(i, j int) bool {
		if procEntries[i].spanCount != procEntries[j].spanCount {
			return procEntries[i].spanCount > procEntries[j].spanCount
		}
		return procEntries[i].procedure < procEntries[j].procedure
	})
	byProcJSON := make([]map[string]any, 0, len(procEntries))
	for _, p := range procEntries {
		byProcJSON = append(byProcJSON, map[string]any{
			"procedure": p.procedure, "spanCount": p.spanCount, "dbCount": p.dbCount,
			"dbByDescription": p.descs, "repeated": p.repeated,
		})
	}

	return map[string]any{
		"spanCount": len(spans),
		"byOp":      byOpJSON,
		// dbByDescription counts DB spans by (op, description) across the
		// whole trace; repeated is its >= traceDuplicateThreshold subset.
		"dbByDescription": dbJSON,
		"repeated":        repeatedJSON,
		"byProcedure":     byProcJSON,
	}
}

// traceSpanProcedure attributes a span to its procedure: the first
// orpc.<procedure> ancestor found walking parentSpanId, else the owning
// transaction's name, else the root span reached. Cycles and missing
// parents stop the walk.
func traceSpanProcedure(sp traces.Span, bySpanID map[string]traces.Span, txnBySpanID map[string]traces.Transaction, txnByID map[int64]traces.Transaction) string {
	seen := map[string]bool{}
	if id := strings.TrimSpace(sp.SpanID); id != "" {
		seen[id] = true
	}
	cur := sp
	top := sp
	for i := 0; i <= len(bySpanID); i++ {
		if isOrpcProcedureSpan(cur) {
			return orpcProcedureLabel(cur)
		}
		parentID := strings.TrimSpace(cur.ParentSpanID)
		if parentID == "" {
			break
		}
		parent, ok := bySpanID[parentID]
		if !ok {
			break
		}
		top = parent
		if seen[strings.TrimSpace(parent.SpanID)] {
			break
		}
		seen[strings.TrimSpace(parent.SpanID)] = true
		cur = parent
	}
	if id := strings.TrimSpace(top.ParentSpanID); id != "" {
		if t, ok := txnBySpanID[id]; ok {
			if name := strings.TrimSpace(t.Name); name != "" {
				return name
			}
		}
	}
	if t, ok := txnByID[sp.TransactionID]; ok {
		if name := strings.TrimSpace(t.Name); name != "" {
			return name
		}
	}
	if t, ok := txnByID[top.TransactionID]; ok {
		if name := strings.TrimSpace(t.Name); name != "" {
			return name
		}
	}
	// Equivalent root operation: the topmost ancestor the walk reached.
	if top.SpanID != sp.SpanID || top.ID != sp.ID {
		if op := strings.TrimSpace(top.Op); op != "" {
			return op
		}
		if desc := strings.TrimSpace(top.Description); desc != "" {
			return desc
		}
	}
	return ""
}

func isOrpcProcedureSpan(sp traces.Span) bool {
	op := strings.ToLower(strings.TrimSpace(sp.Op))
	return op == "orpc" || strings.HasPrefix(op, "orpc.")
}

func orpcProcedureLabel(sp traces.Span) string {
	op := strings.TrimSpace(sp.Op)
	if strings.EqualFold(op, "orpc") {
		if desc := strings.TrimSpace(sp.Description); desc != "" {
			return "orpc." + desc
		}
	}
	return op
}
