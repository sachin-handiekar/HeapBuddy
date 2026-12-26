package api

import (
	"reflect"
	"testing"
)

func TestLargest(t *testing.T) {
	id := func(v *int64) int64 { return *v }
	if got, want := largest([]int64{9, 5, 1, 0, -2, -7}, 3, id), []int64{9, 5, -7}; !reflect.DeepEqual(got, want) {
		t.Errorf("largest = %v, want %v", got, want)
	}
}

func TestCompareNotes(t *testing.T) {
	early := HeapReportSummary{Filename: "a", CreatedAt: "2026-01-01T10:00:00Z", ObjectLayout: "x"}
	late := HeapReportSummary{Filename: "b", CreatedAt: "2026-01-01T11:00:00Z", ObjectLayout: "x"}
	if n := compareNotes(&early, &late); len(n) != 0 {
		t.Errorf("notes = %q, want none", n)
	}
	late.ObjectLayout, late.Warnings = "y", []string{"cut off"}
	if n := compareNotes(&late, &early); len(n) != 3 {
		t.Errorf("notes = %q, want one each for order, layout and missing data", n)
	}
}
