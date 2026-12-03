package cronsched

import (
	"testing"
	"time"
)

func TestParseAndNext(t *testing.T) {
	s, err := Parse("0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	ref := time.Date(2026, 12, 3, 2, 30, 0, 0, time.UTC)
	got, err := s.NextAfter(ref, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("NextAfter = %v, want %v", got, want)
	}
	next, err := s.NextAfter(want, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if !next.Equal(want.Add(24 * time.Hour)) {
		t.Fatalf("second NextAfter = %v, want %v", next, want.Add(24*time.Hour))
	}
}

func TestAliasesAndNames(t *testing.T) {
	for _, expr := range []string{"@hourly", "@daily", "@midnight", "@weekly", "@monthly", "*/5 * * * *", "30 9 * jan-dec mon-fri", "0 0 * * 7"} {
		if _, err := Parse(expr); err != nil {
			t.Fatalf("Parse(%q) failed: %v", expr, err)
		}
	}
	for _, bad := range []string{"", "@reboot", "* * *", "* * * * * *", "60 * * * *", "* 24 * * *", "*/0 * * * *", "5-2 * * * *"} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("Parse(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestTimezoneAndDST(t *testing.T) {
	loc, err := LoadTimezone("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Parse("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	// Fall-back day in Europe/Rome: 2026-10-25 (02:30 occurs twice, should run once).
	ref := time.Date(2026, 10, 25, 0, 0, 0, 0, loc)
	runs, err := s.NextN(ref, loc, 2)
	if err != nil {
		t.Fatal(err)
	}
	if runs[0].In(loc).Day() != 25 || runs[1].In(loc).Day() != 26 {
		t.Fatalf("fall-back runs = %v, %v (expected Oct 25 once then Oct 26)", runs[0].In(loc), runs[1].In(loc))
	}
	if _, err := LoadTimezone("Local"); err == nil {
		t.Fatal("Local timezone must be rejected")
	}
	if _, err := LoadTimezone("../Etc/UTC"); err == nil {
		t.Fatal("path traversal timezone must be rejected")
	}
}

func TestMinInterval(t *testing.T) {
	ref := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	s1, _ := Parse("* * * * *")
	if d, err := s1.MinInterval(ref, time.UTC); err != nil || d != time.Minute {
		t.Fatalf("* * * * * MinInterval = %v, %v", d, err)
	}
	s5, _ := Parse("*/5 * * * *")
	if d, err := s5.MinInterval(ref, time.UTC); err != nil || d != 5*time.Minute {
		t.Fatalf("*/5 * * * * MinInterval = %v, %v", d, err)
	}
}
