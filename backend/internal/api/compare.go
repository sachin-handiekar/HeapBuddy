package api

import (
	"fmt"
	"sort"
	"time"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

const maxOwnerRows = 100

// Comparison is the response of GET /api/reports/:id/compare/:baseId: how the live
// heap changed from the base dump to the current one. Notes are reasons to read it
// with care. Owners and Classes are cut to the largest changes; TotalOwners and
// TotalClasses count all.
type Comparison struct {
	Base    HeapReportSummary `json:"base"`
	Current HeapReportSummary `json:"current"`
	Notes   []string          `json:"notes"`
	*types.HeapGrowth
	TotalOwners  int `json:"totalOwners"`
	TotalClasses int `json:"totalClasses"`
}

// Compare compares two analyzed dumps.
func Compare(base, current *Bundle) *Comparison {
	c := &Comparison{
		Base:       base.Report.Summary,
		Current:    current.Report.Summary,
		HeapGrowth: analysis.Compare(base.snapshot, current.snapshot),
	}
	c.Notes = compareNotes(&c.Base, &c.Current)
	c.TotalOwners, c.TotalClasses = len(c.Owners), len(c.Classes)
	c.Owners = largest(c.Owners, maxOwnerRows, func(o *types.OwnerGrowth) int64 { return o.CurrentBytes - o.BaseBytes })
	c.Classes = largest(c.Classes, maxHistogram, func(r *types.ClassGrowth) int64 { return r.CurrentBytes - r.BaseBytes })
	return c
}

// largest keeps the max rows that changed most, in their order.
func largest[T any](rows []T, max int, change func(*T) int64) []T {
	if len(rows) <= max {
		return rows
	}
	size := func(i int) int64 {
		c := change(&rows[i])
		if c < 0 {
			return -c
		}
		return c
	}
	idx := make([]int, len(rows))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return size(idx[i]) > size(idx[j]) })
	idx = idx[:max]
	sort.Ints(idx)
	out := make([]T, max)
	for i, from := range idx {
		out[i] = rows[from]
	}
	return out
}

func compareNotes(base, current *HeapReportSummary) []string {
	notes := []string{}
	b, errB := time.Parse(time.RFC3339, base.CreatedAt)
	c, errC := time.Parse(time.RFC3339, current.CreatedAt)
	if errB == nil && errC == nil && c.Before(b) {
		notes = append(notes, "The first dump was taken after the second one, so growth and shrinkage are reversed.")
	}
	if base.ObjectLayout != current.ObjectLayout {
		notes = append(notes, fmt.Sprintf("The JVMs lay out objects differently (%s and %s), so sizes differ even where nothing changed. Compare the instance counts.",
			base.ObjectLayout, current.ObjectLayout))
	}
	for _, s := range []*HeapReportSummary{base, current} {
		if len(s.Warnings) > 0 {
			notes = append(notes, fmt.Sprintf("%s was not read completely, so differences may come from what is missing.", s.Filename))
		}
	}
	return notes
}
