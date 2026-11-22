package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestPostingLogFiltersApplyBeforePagination(t *testing.T) {
	s := &GroupsService{postingRunID: 7}
	for i := range 125 {
		s.appendPostingLogLocked("info", fmt.Sprintf("Published group %d", i))
	}
	s.appendPostingLogLocked("error", "Group Nairobi: pending content limit")
	s.postingLogs[125].Outcome = "failed"
	s.postingLogs[125].Diagnostic = "API code 1357006"
	s.postingLogs[125].response = "private raw response"
	s.appendPostingLogLocked("warning", "Retrying request")
	s.appendPostingLogLocked("info", "Awaiting approval")
	s.postingLogs[127].Outcome = "pending"

	for _, test := range []struct {
		filter, query  string
		count, firstID int
	}{
		{"all", "", 128, 1}, {"issues", "", 2, 126},
		{"error", "", 1, 126}, {"failed", "", 1, 126},
		{"all", " NAIROBI ", 1, 126}, {"all", "1357006", 1, 126},
		{"pending", "", 1, 128}, {"pending", "Nairobi", 0, 0},
		{"all", "private raw response", 0, 0},
	} {
		page := s.GetFilteredPostingLogs(1, 50, test.filter, test.query)
		if page.Total != test.count || test.count > 0 && page.Entries[0].ID != test.firstID {
			t.Fatalf("filter=%s query=%s: %#v", test.filter, test.query, page)
		}
	}
	last := s.GetFilteredPostingLogs(999, 1, "issues", "")
	if last.Page != 2 || last.Entries[0].ID != 127 {
		t.Fatal("filtered pagination incorrect", last)
	}
	last.Entries[0].Message = "changed"
	if s.postingLogs[126].Message == "changed" {
		t.Fatal("filter exposed mutable log history")
	}
}

func TestCopyPostingDebugDetailsPreservesContextWithoutRawResponse(t *testing.T) {
	s := &GroupsService{postingRunID: 7}
	s.appendPostingLogLocked("error", "Nairobi: invalid parameter (Code 1349016)")
	s.postingLogs[0].Outcome = "failed"
	s.postingLogs[0].Diagnostic = "HTTP 200 · API code 100"
	s.postingLogs[0].response = "private raw response"
	details, err := s.postingDebugDetails(7, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{s.postingLogs[0].Timestamp, "ERROR", "Nairobi", "1349016", "Outcome: failed", "HTTP 200", "API code 100"} {
		if !strings.Contains(details, part) {
			t.Fatalf("missing %q in %s", part, details)
		}
	}
	if strings.Contains(details, "private raw response") {
		t.Fatal("debug copy included raw response")
	}
	for _, id := range []int{0, 2} {
		if _, err := s.postingDebugDetails(7, id); err == nil {
			t.Fatal("invalid ID accepted")
		}
	}
	if _, err := s.postingDebugDetails(6, 1); err == nil {
		t.Fatal("stale run accepted")
	}
}
