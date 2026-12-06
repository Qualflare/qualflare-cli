package jest

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseVitestFractionalReport(t *testing.T) {
	// Captured from Vitest 5.0.5's JSON reporter; only file paths were shortened.
	file, err := os.Open("../../../../../examples/unit/vitest-fractional-example.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()

	suite, err := New().Parse(file)
	if err != nil {
		t.Fatalf("parse Vitest report: %v", err)
	}
	if suite.TotalTests != 3 || suite.Passed != 3 || len(suite.Cases) != 3 {
		t.Fatalf("expected three passed cases, got %+v", suite)
	}
	want := []time.Duration{1107250, 1340417, 131582}
	for i, duration := range want {
		if suite.Cases[i].Duration != duration {
			t.Errorf("case %q duration = %s, want %s", suite.Cases[i].Name, suite.Cases[i].Duration, duration)
		}
	}
	// Sum each file's fractional endTime-startTime, converted to nanoseconds.
	if suite.Duration != 2447509*time.Nanosecond {
		t.Errorf("suite duration = %s, want 2.447509ms", suite.Duration)
	}
}

func TestParseAssertionDurationMilliseconds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		want  time.Duration
	}{
		{name: "integer Jest duration", field: `,"duration":12`, want: 12 * time.Millisecond},
		{name: "fractional milliseconds", field: `,"duration":1.125`, want: 1125 * time.Microsecond},
		{name: "submillisecond duration", field: `,"duration":0.0625`, want: 62500 * time.Nanosecond},
		{name: "zero duration", field: `,"duration":0`, want: 0},
		{name: "null duration", field: `,"duration":null`, want: 0},
		{name: "absent duration", field: "", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := `{"success":true,"testResults":[{"startTime":1000,"endTime":1012,"assertionResults":[{"title":"example","fullName":"example","status":"passed"` + tc.field + `}]}]}`
			suite, err := New().Parse(strings.NewReader(report))
			if err != nil {
				t.Fatal(err)
			}
			if len(suite.Cases) != 1 {
				t.Fatalf("expected one case, got %d", len(suite.Cases))
			}
			if suite.Cases[0].Duration != tc.want {
				t.Errorf("case duration = %s, want %s", suite.Cases[0].Duration, tc.want)
			}
			if suite.Duration != 12*time.Millisecond {
				t.Errorf("integer suite duration = %s, want 12ms", suite.Duration)
			}
		})
	}
}
