package store

import (
	"testing"
	"time"
)

func TestLabelAgeText(t *testing.T) {
	utc := time.UTC
	at := func(s string) time.Time {
		tm, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	cases := []struct {
		birth, taken, want string
	}{
		{"", "2026-03-01 10:00", "Sam"},
		{"2026-01-01", "2025-12-31 10:00", "Sam"},
		{"2026-01-01", "2026-01-01 23:00", "Sam newborn"},
		{"2026-01-01", "2026-01-02 00:30", "Sam aged 1 day"},
		{"2026-01-01", "2026-01-03 00:30", "Sam aged 2 days"},
		{"2026-01-01", "2026-01-14 00:30", "Sam aged 13 days"},
		{"2026-01-01", "2026-01-15 00:30", "Sam aged 2 weeks"},
		{"2026-01-01", "2026-02-12 00:30", "Sam aged 6 weeks"},
		{"2026-01-01", "2026-03-25 00:30", "Sam aged 11 weeks"}, // 83 days
		{"2026-01-01", "2026-04-01 00:30", "Sam aged 12 weeks"}, // 90 days
		{"2026-01-01", "2026-04-02 00:30", "Sam aged 3 months"}, // 91 days
		{"2026-01-01", "2026-05-01 00:30", "Sam aged 4 months"},
		{"2026-01-01", "2027-12-01 00:30", "Sam aged 23 months"},
		{"2026-01-01", "2028-01-01 00:30", "Sam aged 2 years"},
		{"2026-01-01", "2029-06-01 00:30", "Sam aged 3 years"},
		{"2024-01-31", "2024-02-29 00:30", "Sam aged 4 weeks"},
		{"2023-11-30", "2024-02-29 00:30", "Sam aged 3 months"}, // 91 days
		{"2020-02-29", "2022-02-28 00:30", "Sam aged 2 years"},
	}
	for _, c := range cases {
		if got := LabelAgeText("Sam", c.birth, at(c.taken), utc); got != c.want {
			t.Errorf("birth %s taken %s: got %q want %q", c.birth, c.taken, got, c.want)
		}
	}
}

func TestLabelAgeTextUsesLocation(t *testing.T) {
	adl, err := time.LoadLocation("Australia/Adelaide")
	if err != nil {
		t.Skip(err)
	}
	// 2026-01-01 20:00 UTC is 2026-01-02 in Adelaide: 1 day old there, newborn in UTC.
	taken := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
	if got := LabelAgeText("Sam", "2026-01-01", taken, adl); got != "Sam aged 1 day" {
		t.Errorf("Adelaide: got %q", got)
	}
	if got := LabelAgeText("Sam", "2026-01-01", taken, time.UTC); got != "Sam newborn" {
		t.Errorf("UTC: got %q", got)
	}
}
