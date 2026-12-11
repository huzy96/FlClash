package script

import (
	"testing"
	"time"
)

func local(y int, m time.Month, d, h, min, s int) time.Time {
	return time.Date(y, m, d, h, min, s, 0, time.Local)
}

func TestParseCronRejectsBadExpressions(t *testing.T) {
	for _, expr := range []string{
		"", "* * * *", "* * * * * * *", "61 * * * *", "* 25 * * *",
		"* * 0 * *", "* * * 13 *", "* * * * 8", "a * * * *", "*/0 * * * *",
		"5-1 * * * *", "1--2 * * * *",
	} {
		if _, err := ParseCron(expr); err == nil {
			t.Fatalf("ParseCron(%q) succeeded, want error", expr)
		}
	}
}

func TestCronNextFiveFields(t *testing.T) {
	schedule, err := ParseCron("0 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.Next(local(2026, 12, 7, 8, 0, 0)); !got.Equal(local(2026, 12, 7, 9, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
	// Strictly after: exactly on the fire time rolls to the next day.
	if got := schedule.Next(local(2026, 12, 7, 9, 0, 0)); !got.Equal(local(2026, 12, 8, 9, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
}

func TestCronNextSixFieldsWithSeconds(t *testing.T) {
	schedule, err := ParseCron("*/10 * * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.Next(local(2026, 12, 7, 10, 0, 5)); !got.Equal(local(2026, 12, 7, 10, 0, 10)) {
		t.Fatalf("next = %v", got)
	}
	if got := schedule.Next(local(2026, 12, 7, 10, 0, 59)); !got.Equal(local(2026, 12, 7, 10, 1, 0)) {
		t.Fatalf("next = %v", got)
	}
}

func TestCronStepsAndLists(t *testing.T) {
	schedule, err := ParseCron("0 8,20 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.Next(local(2026, 12, 7, 9, 0, 0)); !got.Equal(local(2026, 12, 7, 20, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
	stepped, err := ParseCron("0 */4 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := stepped.Next(local(2026, 12, 7, 1, 0, 0)); !got.Equal(local(2026, 12, 7, 4, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
}

func TestCronDomDowOrRule(t *testing.T) {
	// Both restricted: the 13th OR any Friday fires.
	schedule, err := ParseCron("0 0 13 * 5")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-07 is a Monday; Friday is the 11th, the 13th is a Sunday.
	if got := schedule.Next(local(2026, 12, 7, 1, 0, 0)); !got.Equal(local(2026, 12, 11, 0, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
	// Only dom restricted: dow is ignored.
	domOnly, err := ParseCron("0 0 13 * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := domOnly.Next(local(2026, 12, 7, 1, 0, 0)); !got.Equal(local(2026, 12, 13, 0, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
	// Sunday as 7 equals Sunday as 0.
	sunday, err := ParseCron("0 0 * * 7")
	if err != nil {
		t.Fatal(err)
	}
	if got := sunday.Next(local(2026, 12, 7, 1, 0, 0)); !got.Equal(local(2026, 12, 13, 0, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
}

func TestCronImpossibleExpressionTerminates(t *testing.T) {
	schedule, err := ParseCron("0 0 30 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.Next(local(2026, 12, 7, 1, 0, 0)); !got.IsZero() {
		t.Fatalf("next = %v, want zero", got)
	}
}

func TestCronYearBoundary(t *testing.T) {
	schedule, err := ParseCron("0 0 1 1 *")
	if err != nil {
		t.Fatal(err)
	}
	if got := schedule.Next(local(2026, 6, 15, 12, 0, 0)); !got.Equal(local(2027, 1, 1, 0, 0, 0)) {
		t.Fatalf("next = %v", got)
	}
}
