package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCron_ImpossibleExpressionRejected(t *testing.T) {
	for _, expr := range []string{"0 0 30 2 *", "0 0 31 4,6,9,11 *", "0 0 31 FEB *"} {
		if _, err := ParseCron(expr); err == nil || !strings.Contains(err.Error(), "never matches") {
			t.Fatalf("ParseCron(%q): expected never-matches error, got %v", expr, err)
		}
		c := NewCron(NewEngine(nil))
		if err := c.Add("x", "wf", expr, nil); err == nil {
			t.Fatalf("Add(%q) should fail", expr)
		}
	}
	// Feb 29 is possible: the next one after Dec 2026 is in 2028.
	e, err := ParseCron("0 0 29 2 *")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if got, want := e.Next(from), time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("Next = %v, want %v", got, want)
	}
}

func TestCron_ZeroNextRunNeverFires(t *testing.T) {
	c := NewCron(NewEngine(nil))
	parsed, _ := ParseCron("* * * * *")
	c.schedules["s"] = &Schedule{ID: "s", WorkflowName: "missing", Enabled: true, parsed: parsed}
	c.checkSchedules(t.Context(), time.Now())
	if !c.schedules["s"].LastRun.IsZero() {
		t.Fatal("schedule with zero NextRun must never fire")
	}
}

func TestCron_EveryIsExactAndAnchored(t *testing.T) {
	expr := Every(90 * time.Minute)
	parsed, err := ParseCron(expr)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Interval() != 90*time.Minute {
		t.Fatalf("Interval = %v", parsed.Interval())
	}

	c := NewCron(NewEngine(nil))
	if err := c.Add("s", "missing", expr, nil); err != nil {
		t.Fatal(err)
	}
	s := c.schedules["s"]
	if d := time.Until(s.NextRun); d < 89*time.Minute || d > 90*time.Minute {
		t.Fatalf("first run should be 90m after Add, got %v", d)
	}

	anchor := time.Date(2026, 1, 1, 10, 7, 13, 0, time.UTC)
	s.NextRun = anchor.Add(90 * time.Minute)
	c.checkSchedules(t.Context(), anchor.Add(90*time.Minute))
	if want := anchor.Add(180 * time.Minute); !s.NextRun.Equal(want) {
		t.Fatalf("NextRun = %v, want %v", s.NextRun, want)
	}
	// A late tick skips missed slots but stays on the anchored grid.
	c.checkSchedules(t.Context(), anchor.Add(5*time.Hour))
	if want := anchor.Add(6 * time.Hour); !s.NextRun.Equal(want) {
		t.Fatalf("NextRun = %v, want %v", s.NextRun, want)
	}

	if _, err := ParseCron("@every 500ms"); err == nil {
		t.Fatal("sub-second @every should be rejected")
	}
	if p, err := ParseCron("@every 36h"); err != nil || p.Interval() != 36*time.Hour {
		t.Fatalf("@every 36h: %v %v", p, err)
	}
}

func TestCron_DayOfMonthOrDayOfWeek(t *testing.T) {
	e, err := ParseCron("0 9 1 * MON")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) // Tuesday the 1st, after 09:00
	var got []string
	for i := 0; i < 6; i++ {
		from = e.Next(from)
		got = append(got, from.Format("2006-01-02 Mon"))
	}
	want := []string{"2026-12-07 Mon", "2026-12-14 Mon", "2026-12-21 Mon", "2026-12-28 Mon", "2027-01-01 Fri", "2027-01-04 Mon"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Only one day field restricted: both must match (trivially).
	e2, _ := ParseCron("0 0 * * 1")
	if n := e2.Next(from); n.Weekday() != time.Monday {
		t.Fatalf("expected Monday, got %v", n)
	}
}

func TestCron_SteppedRangesAndNames(t *testing.T) {
	cases := map[string][]int{
		"1-30/5":  {1, 6, 11, 16, 21, 26},
		"5/15":    {5, 20, 35, 50},
		"*/20":    {0, 20, 40},
		"0,30/15": {0, 30, 45},
	}
	for field, want := range cases {
		got, err := parseField(field, 0, 59, nil)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("parseField(%q) = %v, %v; want %v", field, got, err, want)
		}
	}

	e, err := ParseCron("0 0 * jan-MAR mon-fri")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.month, []int{1, 2, 3}) || !reflect.DeepEqual(e.dayOfWeek, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("names: month=%v dow=%v", e.month, e.dayOfWeek)
	}
	e, err = ParseCron("0 0 * * SUN,7")
	if err != nil || !reflect.DeepEqual(e.dayOfWeek, []int{0}) {
		t.Fatalf("7 should be Sunday: %v %v", e, err)
	}
	for _, bad := range []string{"0 0 * FOO *", "1-30/0 * * * *", "60/5 * * * *", "0 0 * * 8", ",5 * * * *"} {
		if _, err := ParseCron(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
