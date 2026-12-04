package domain

import (
	"encoding/json"
	"testing"
)

// TestSeverityToCasePriority guards the CLI half of the P0 fix: security parsers
// emit "info"/"unknown" severities, which the API's `priority` enum rejects.
// ToCasePriority must coerce every value to an enum-valid priority or "".
func TestSeverityToCasePriority(t *testing.T) {
	tests := []struct {
		in   Severity
		want Severity
	}{
		{SeverityCritical, SeverityCritical},
		{SeverityHigh, SeverityHigh},
		{SeverityMedium, SeverityMedium},
		{SeverityLow, SeverityLow},
		{SeverityInfo, SeverityLow},
		{SeverityUnknown, ""},
		{"", ""},
		{"garbage", ""},
	}
	for _, tt := range tests {
		if got := tt.in.ToCasePriority(); got != tt.want {
			t.Errorf("Severity(%q).ToCasePriority() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCaseWithRetryCount(t *testing.T) {
	testCase := Case{
		ID:         "test-1",
		Name:       "Test With Retry",
		RetryCount: IntPtr(3), // Test was retried 3 times before passing
		Status:     StatusPassed,
	}

	if testCase.RetryCount == nil || *testCase.RetryCount != 3 {
		t.Errorf("expected RetryCount 3, got %v", testCase.RetryCount)
	}
}

func TestCaseDefaultRetryCount(t *testing.T) {
	testCase := Case{
		ID:     "test-2",
		Name:   "Test Without Retry",
		Status: StatusPassed,
	}

	if testCase.RetryCount != nil {
		t.Errorf("expected default RetryCount nil, got %d", *testCase.RetryCount)
	}
}

func TestCaseWithIsFlaky(t *testing.T) {
	testCase := Case{
		ID:         "test-3",
		Name:       "Flaky Test",
		RetryCount: IntPtr(2),
		IsFlaky:    BoolPtr(true),
		Status:     StatusPassed,
	}

	if testCase.IsFlaky == nil || !*testCase.IsFlaky {
		t.Errorf("expected IsFlaky true, got false")
	}
}

func TestCaseDefaultIsFlaky(t *testing.T) {
	testCase := Case{
		ID:     "test-4",
		Name:   "Stable Test",
		Status: StatusPassed,
	}

	if testCase.IsFlaky != nil && *testCase.IsFlaky {
		t.Errorf("expected default IsFlaky nil/false, got true")
	}
}

// TestFrameworkGetCategory pins the framework->category mapping: every valid,
// specifically identified framework maps to a category named after itself, so a
// suite's category always says exactly which tool produced it. An
// unrecognized/invalid framework must NOT round-trip verbatim — that would fail
// the server's oneof validation and 400 the whole launch — so it degrades to
// CategoryGeneric instead.
func TestFrameworkGetCategory(t *testing.T) {
	tests := []struct {
		in   Framework
		want FrameworkCategory
	}{
		{FrameworkJUnit, FrameworkCategory(FrameworkJUnit)},
		{FrameworkPython, FrameworkCategory(FrameworkPython)},
		{FrameworkGolang, FrameworkCategory(FrameworkGolang)},
		{FrameworkTestNG, FrameworkCategory(FrameworkTestNG)},
		{FrameworkCucumber, FrameworkCategory(FrameworkCucumber)},
		{FrameworkKarate, FrameworkCategory(FrameworkKarate)},
		{FrameworkPlaywright, FrameworkCategory(FrameworkPlaywright)},
		{FrameworkEspresso, FrameworkCategory(FrameworkEspresso)},
		{FrameworkNewman, FrameworkCategory(FrameworkNewman)},
		{FrameworkK6, FrameworkCategory(FrameworkK6)},
		{FrameworkZAP, FrameworkCategory(FrameworkZAP)},
		{FrameworkSonarQube, FrameworkCategory(FrameworkSonarQube)},
		{FrameworkQualflareJSON, CategoryGeneric},
		// Detox is valid but has no category of its own: the server's oneof has
		// no "detox", so it borrows Jest's — see GetCategory's FrameworkDetox arm.
		{FrameworkDetox, FrameworkCategory(FrameworkJest)},
		{"nope", CategoryGeneric},
		{"", CategoryGeneric},
	}
	for _, tt := range tests {
		if got := tt.in.GetCategory(); got != tt.want {
			t.Errorf("Framework(%q).GetCategory() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestAllFrameworksAreValidAndCategorised guards the list itself: every framework
// AllFrameworks advertises must round-trip through IsValid, and (except for the
// qualflare-json passthrough, which deliberately maps to CategoryGeneric — see
// GetCategory's own comment) must categorise as itself, not fall back to
// CategoryGeneric. A framework added to the Framework constants but forgotten in
// AllFrameworks — or a typo in the constant itself — fails here.
func TestAllFrameworksAreValidAndCategorised(t *testing.T) {
	all := AllFrameworks()
	if len(all) == 0 {
		t.Fatal("AllFrameworks() returned nothing")
	}

	seen := make(map[Framework]bool, len(all))
	for _, f := range all {
		if seen[f] {
			t.Errorf("AllFrameworks() lists %q twice", f)
		}
		seen[f] = true

		if !f.IsValid() {
			t.Errorf("AllFrameworks() contains %q but IsValid() is false", f)
		}
		if f.String() != string(f) {
			t.Errorf("Framework(%q).String() = %q", f, f.String())
		}
		// The passthrough formats deliberately categorise as generic: their real
		// per-suite category comes from the file's own embedded producer
		// identity. For CTRF this is not merely a convention — categorising as
		// FrameworkCategory("ctrf") would fail the server's oneof and reject the
		// whole launch, so this expectation is what pins the safe behaviour.
		want := FrameworkCategory(f)
		// Allure is the same case as CTRF: "allure" is not in the server's oneof.
		if f == FrameworkQualflareJSON || f == FrameworkCTRF || f == FrameworkAllure {
			want = CategoryGeneric
		}
		// Detox is the third exception, and for the same reason as CTRF rather
		// than a different one: FrameworkCategory("detox") is not in the server's
		// oneof, so categorising as itself would 400 the launch. It borrows
		// Jest's category because Jest is what actually produced the report.
		if f == FrameworkDetox {
			want = FrameworkCategory(FrameworkJest)
		}
		if got := f.GetCategory(); got != want {
			t.Errorf("Framework(%q).GetCategory() = %q, want %q", f, got, want)
		}
	}
}

func TestFrameworkIsValid(t *testing.T) {
	for _, f := range []Framework{"", "junit-xml", "NOTAFRAMEWORK", "JUnit"} {
		if f.IsValid() {
			t.Errorf("Framework(%q).IsValid() = true, want false", f)
		}
	}
	if !FrameworkJUnit.IsValid() {
		t.Error("FrameworkJUnit.IsValid() = false, want true")
	}
}

func TestSuiteGetStatus(t *testing.T) {
	tests := []struct {
		name  string
		suite Suite
		want  Status
	}{
		{"failures win", Suite{Passed: 5, Failed: 1}, StatusFailed},
		{"errors win", Suite{Passed: 5, Errors: 1}, StatusFailed},
		{"errors win over skips", Suite{Skipped: 2, Errors: 1}, StatusFailed},
		{"all skipped", Suite{Skipped: 3}, StatusSkipped},
		{"passed", Suite{Passed: 3}, StatusPassed},
		{"passed alongside skips", Suite{Passed: 1, Skipped: 2}, StatusPassed},
		{"empty suite is passed", Suite{}, StatusPassed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.suite.GetStatus(); got != tt.want {
				t.Errorf("GetStatus() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestSuiteRecomputeCounts is the regression guard described on RecomputeCounts itself:
// counters built from a report header (or incremented independently of case status, the
// trivy/snyk suite.Failed++ bug) must never let a suite with real failures roll up green.
func TestSuiteRecomputeCounts(t *testing.T) {
	t.Run("overwrites disagreeing counters", func(t *testing.T) {
		// A suite whose header claims everything passed, but whose cases say otherwise.
		s := Suite{
			TotalTests: 99, Passed: 99, Failed: 0, Skipped: 0, Errors: 0,
			Cases: []Case{
				{Status: StatusPassed},
				{Status: StatusFailed},
				{Status: StatusError},
				{Status: StatusSkipped},
				{Status: StatusPending},
			},
		}
		s.RecomputeCounts()

		if s.TotalTests != 5 {
			t.Errorf("TotalTests = %d, want 5", s.TotalTests)
		}
		// Pending folds into Skipped, matching GetStatus.
		if s.Passed != 1 || s.Failed != 1 || s.Errors != 1 || s.Skipped != 2 {
			t.Errorf("got passed=%d failed=%d errors=%d skipped=%d; want 1/1/1/2",
				s.Passed, s.Failed, s.Errors, s.Skipped)
		}
		if got := s.GetStatus(); got != StatusFailed {
			t.Errorf("GetStatus() after recompute = %q, want %q", got, StatusFailed)
		}
	})

	t.Run("unknown status counts as an error", func(t *testing.T) {
		// An unrecognized status is a parser bug; it must surface red rather than
		// vanish from the totals.
		s := Suite{Cases: []Case{{Status: StatusPassed}, {Status: "weird"}}}
		s.RecomputeCounts()
		if s.Errors != 1 || s.Passed != 1 || s.TotalTests != 2 {
			t.Errorf("got passed=%d errors=%d total=%d; want 1/1/2", s.Passed, s.Errors, s.TotalTests)
		}
	})

	t.Run("leaves orthogonal counters alone", func(t *testing.T) {
		s := Suite{Flaky: 3, Assertions: 42, Retries: 7, Cases: []Case{{Status: StatusPassed}}}
		s.RecomputeCounts()
		if s.Flaky != 3 || s.Assertions != 42 || s.Retries != 7 {
			t.Errorf("flaky/assertions/retries changed: %d/%d/%d", s.Flaky, s.Assertions, s.Retries)
		}
	})

	t.Run("no cases zeroes the counters", func(t *testing.T) {
		s := Suite{TotalTests: 9, Passed: 9}
		s.RecomputeCounts()
		if s.TotalTests != 0 || s.Passed != 0 {
			t.Errorf("got total=%d passed=%d, want 0/0", s.TotalTests, s.Passed)
		}
	})
}

func TestFormatError(t *testing.T) {
	tests := []struct {
		name                          string
		message, stackTrace, errClass string
		want                          string
	}{
		{"all three", "boom", "at foo()", "AssertionError", "AssertionError: boom\n\nat foo()"},
		{"message only", "boom", "", "", "boom"},
		{"type prefixes message", "boom", "", "AssertionError", "AssertionError: boom"},
		{"stack only", "", "at foo()", "", "at foo()"},
		{"type with empty message still prefixes", "", "", "AssertionError", "AssertionError: "},
		{"all empty", "", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatError(tt.message, tt.stackTrace, tt.errClass); got != tt.want {
				t.Errorf("FormatError(%q, %q, %q) = %q, want %q",
					tt.message, tt.stackTrace, tt.errClass, got, tt.want)
			}
		})
	}
}

// SeverityFromString is the single mapping behind every security parser, so its
// fail-closed behaviour (CLI-H7) is asserted here rather than only through the parsers.
func TestSeverityFromString(t *testing.T) {
	tests := []struct {
		in   string
		want Severity
	}{
		// Trivy emits upper-case, Snyk lower-case; both must land the same way.
		{"CRITICAL", SeverityCritical},
		{"critical", SeverityCritical},
		{"High", SeverityHigh},
		{"MEDIUM", SeverityMedium},
		{"low", SeverityLow},
		{"  high  ", SeverityHigh},
		// Anything unrankable becomes unknown rather than guessing a severity.
		{"UNKNOWN", SeverityUnknown},
		{"", SeverityUnknown},
		{"catastrophic", SeverityUnknown},
		// "info" is deliberately not mapped: neither parser handled it before, so
		// folding it in here would silently start emitting a "low" priority.
		{"info", SeverityUnknown},
	}
	for _, tt := range tests {
		if got := SeverityFromString(tt.in); got != tt.want {
			t.Errorf("SeverityFromString(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// The composition the vulnerability parsers rely on: an unrankable severity must yield
// an empty priority, because the API rejects anything outside its enum.
func TestSeverityFromString_ToCasePriority(t *testing.T) {
	for _, in := range []string{"UNKNOWN", "", "nonsense", "info"} {
		if got := SeverityFromString(in).ToCasePriority(); got != "" {
			t.Errorf("SeverityFromString(%q).ToCasePriority() = %q, want empty", in, got)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"CRITICAL", "critical"}, {"high", "high"}, {"Medium", "medium"}, {"LOW", "low"},
	} {
		if got := SeverityFromString(tc.in).ToCasePriority(); string(got) != tc.want {
			t.Errorf("SeverityFromString(%q).ToCasePriority() = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPtrHelpers(t *testing.T) {
	if got := IntPtr(0); got == nil || *got != 0 {
		t.Errorf("IntPtr(0) = %v, want pointer to 0", got)
	}
	if got := BoolPtr(false); got == nil || *got != false {
		t.Errorf("BoolPtr(false) = %v, want pointer to false", got)
	}
}

func TestAttachmentLocalPathNeverSerializes(t *testing.T) {
	a := Attachment{Name: "clip", LocalPath: "/tmp/should-not-appear.mp4"}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	if got := string(b); containsSubstring(got, "should-not-appear") {
		t.Fatalf("LocalPath leaked into wire JSON: %s", got)
	}
}

func TestAttachmentStorageKeyAndFileSizeSerialize(t *testing.T) {
	a := Attachment{Name: "clip", StorageKey: "case-run-attachments/proj/1.mp4", FileSize: 12345}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	got := string(b)
	if !containsSubstring(got, `"storageKey":"case-run-attachments/proj/1.mp4"`) {
		t.Fatalf("storageKey missing from wire JSON: %s", got)
	}
	if !containsSubstring(got, `"fileSize":12345`) {
		t.Fatalf("fileSize missing from wire JSON: %s", got)
	}
}

func containsSubstring(s, substr string) bool {
	return len(s) >= len(substr) && (func() bool {
		for i := 0; i+len(substr) <= len(s); i++ {
			if s[i:i+len(substr)] == substr {
				return true
			}
		}
		return false
	})()
}

// domain.Status must cover everything the SERVER accepts and the @qualflare/*
// reporters emit. All three surfaces carried seven values; only this enum was
// short, which is why timeout and aborted used to be folded away by the parsers.
func TestStatusCoversTheFullServerSet(t *testing.T) {
	// Mirrors launch.Case.Status's oneof in api-service and the CaseStatus union
	// in frameworks/qualflare-*/src/shared/types.ts. A value present there and
	// missing here means a parser has to fold, and folding is silent data loss.
	want := []Status{
		StatusPassed, StatusFailed, StatusSkipped, StatusError,
		StatusTimeout, StatusAborted, StatusPending,
	}
	seen := make(map[Status]bool, len(want))
	for _, s := range want {
		if s == "" {
			t.Fatal("a status constant is empty")
		}
		if seen[s] {
			t.Errorf("duplicate status %q", s)
		}
		seen[s] = true
	}
	if len(seen) != 7 {
		t.Errorf("expected 7 distinct statuses, got %d", len(seen))
	}
}

// The four suite counters are a LOCAL rollup, so the three non-passing statuses
// that have no counter of their own fold into the nearest one. The case's own
// Status keeps the precise value and is what reaches the server.
func TestRecomputeCountsBucketsEveryStatus(t *testing.T) {
	suite := &Suite{Cases: []Case{
		{Status: StatusPassed},
		{Status: StatusFailed},
		{Status: StatusTimeout},
		{Status: StatusError},
		{Status: StatusAborted},
		{Status: StatusSkipped},
		{Status: StatusPending},
	}}
	suite.RecomputeCounts()

	if suite.TotalTests != 7 {
		t.Errorf("total = %d, want 7", suite.TotalTests)
	}
	if suite.Passed != 1 {
		t.Errorf("passed = %d, want 1", suite.Passed)
	}
	if suite.Failed != 2 {
		t.Errorf("failed = %d, want 2 (failed + timeout)", suite.Failed)
	}
	if suite.Errors != 2 {
		t.Errorf("errors = %d, want 2 (error + aborted)", suite.Errors)
	}
	if suite.Skipped != 2 {
		t.Errorf("skipped = %d, want 2 (skipped + pending)", suite.Skipped)
	}

	// Every case must land in exactly one bucket, or the rollup silently
	// under-reports.
	if got := suite.Passed + suite.Failed + suite.Errors + suite.Skipped; got != suite.TotalTests {
		t.Errorf("buckets total %d but there are %d cases; a status fell through", got, suite.TotalTests)
	}
}

// A timeout or an abort must never roll a suite up green.
func TestGetStatusTreatsTimeoutAndAbortAsNotPassing(t *testing.T) {
	for _, s := range []Status{StatusTimeout, StatusAborted} {
		suite := &Suite{Cases: []Case{{Status: StatusPassed}, {Status: s}}}
		suite.RecomputeCounts()
		if got := suite.GetStatus(); got == StatusPassed {
			t.Errorf("a suite containing %q reported %q; it must not read as a pass", s, got)
		}
	}
}

// serverAcceptedCategories is the api-service Suite.Category oneof, copied
// verbatim from internal/core/domain/launch/launch.go's validate tag.
//
// It is duplicated here on purpose. The category is the one field where the CLI
// can invent a value the server has never heard of: validation is a closed
// oneof, and an unrecognized non-empty category fails it, which is a 400 for the
// WHOLE launch rather than one dropped suite or a silent default. Every other
// cross-repo assumption in this package degrades; this one rejects.
//
// Keeping the list here turns that into a local test failure. Widening the
// server's enum means adding the value here in the same change — which is the
// reminder, not an inconvenience.
var serverAcceptedCategories = map[FrameworkCategory]bool{
	"unit": true, "bdd": true, "e2e": true, "api": true, "security": true,
	"generic": true, "junit": true, "python": true, "golang": true, "jest": true,
	"vitest": true, "mocha": true, "rspec": true, "phpunit": true, "testng": true,
	"cucumber": true, "karate": true, "playwright": true, "cypress": true,
	"selenium": true, "testcafe": true, "maestro": true, "xctest": true,
	"espresso": true, "webdriverio": true, "appium": true, "flutter": true, "newman": true, "k6": true, "zap": true, "trivy": true,
	"snyk": true, "sonarqube": true,
}

// TestEveryFrameworkCategoryIsAcceptedByTheServer is the guard the
// categorises-as-itself test above cannot be.
//
// That test asks whether GetCategory is self-consistent, and a framework added
// to AllFrameworks passes it by construction — which is exactly how detox was
// added with a category ("detox") the server rejects, on a branch whose whole
// suite was green. Self-consistency was never the property that mattered; being
// in the server's enum is.
func TestEveryFrameworkCategoryIsAcceptedByTheServer(t *testing.T) {
	for _, f := range AllFrameworks() {
		if got := f.GetCategory(); !serverAcceptedCategories[got] {
			t.Errorf("Framework(%q).GetCategory() = %q, which the server's Suite.Category oneof does not accept: "+
				"every suite in such a launch would 400. Either map this framework onto a category the server "+
				"knows (see GetCategory's FrameworkDetox arm) or widen the enum server-side first.", f, got)
		}
	}
}

// TestUnknownFrameworksStillCategoriseSafely covers the inputs that reach
// GetCategory from OUTSIDE AllFrameworks: the passthrough parsers read a
// framework name out of the report file, so the value is whatever a third-party
// reporter wrote. An unknown name must land on an accepted category, never
// round-trip verbatim into the payload.
func TestUnknownFrameworksStillCategoriseSafely(t *testing.T) {
	for _, name := range []string{"", "nope", "detox", "wdio", "jasmine", "Detox", "jest-circus", "../etc/passwd"} {
		if got := Framework(name).GetCategory(); !serverAcceptedCategories[got] {
			t.Errorf("Framework(%q).GetCategory() = %q, not accepted by the server", name, got)
		}
	}
}

// TestLaunch_CommitMessageJSON: the upload carries commitMessage only when one was found.
func TestLaunch_CommitMessageJSON(t *testing.T) {
	with, err := json.Marshal(Launch{CommitMessage: "fix: x\n\nbody"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(with, &got); err != nil {
		t.Fatal(err)
	}
	if got["commitMessage"] != "fix: x\n\nbody" {
		t.Errorf("commitMessage = %v, want the full message", got["commitMessage"])
	}

	without, err := json.Marshal(Launch{})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal(without, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["commitMessage"]; ok {
		t.Errorf("commitMessage present for an empty message: %s", without)
	}
}
