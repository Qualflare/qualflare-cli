package services

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"qualflare-cli/internal/adapters/parsers/factory"
	"qualflare-cli/internal/config"
	"qualflare-cli/internal/core/domain"
)

// The run qf uploads from reaches the launch for a format that can't name one, and never
// replaces what a report says about another run.
func TestLaunchCI_FilledFromTheRunOfTheUpload(t *testing.T) {
	const run = "https://github.com/acme/shop/actions/runs/123"
	const junit = `<testsuite name="cart" tests="1"><testcase name="adds" classname="cart" time="0.1"/></testsuite>`
	report := func(ci string) string {
		return `{"framework":"maestro","metadata":{"reporterVersion":"0.1.0"},` + ci +
			`"suites":[{"name":"flows","cases":[{"name":"a","status":"passed","duration":1}]}]}`
	}
	rerun := domain.CIRun{URL: run, Attempt: "2", PRNumber: 27, Job: "e2e (webkit)"}
	for name, tc := range map[string]struct {
		files map[string]string
		run   domain.CIRun
		url   string
		pr    int32
	}{
		"JUnit":                             {files: map[string]string{"a.xml": junit}, run: domain.CIRun{URL: run, PRNumber: 27}, url: run, pr: 27},
		"JUnit in a re-run":                 {files: map[string]string{"a.xml": junit}, run: rerun, url: run + "/attempts/2", pr: 27},
		"JUnit of a push":                   {files: map[string]string{"a.xml": junit}, run: domain.CIRun{URL: run}, url: run},
		"JUnit outside of CI":               {files: map[string]string{"a.xml": junit}},
		"a reporter that found no CI":       {files: map[string]string{"a.json": report("")}, run: rerun, url: run + "/attempts/2", pr: 27},
		"a reporter in the same run":        {files: map[string]string{"a.json": report(`"ciRunUrl":"` + run + `",`)}, run: rerun, url: run + "/attempts/2", pr: 27},
		"its own pull request number stays": {files: map[string]string{"a.json": report(`"ciRunUrl":"` + run + `","ciPrNumber":5,`)}, run: rerun, url: run + "/attempts/2", pr: 5},
		"its own attempt stays":             {files: map[string]string{"a.json": report(`"ciRunUrl":"` + run + `/attempts/1",`)}, run: rerun, url: run + "/attempts/1", pr: 27},
		"a report of another run":           {files: map[string]string{"a.json": report(`"ciRunUrl":"` + run + `4",`)}, run: rerun, url: run + "4"},
		"a report of another CI":            {files: map[string]string{"a.json": report(`"ciProvider":"gitlab",`)}, run: rerun},
		"reports of two runs": {files: map[string]string{
			"a.json": report(`"ciRunUrl":"` + run + `4",`), "b.json": report(`"ciRunUrl":"` + run + `5",`),
		}, run: rerun},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.CIRun = tc.run
			dir := t.TempDir()
			paths := make([]string, 0, len(tc.files))
			for file, body := range tc.files {
				paths = append(paths, writeFile(t, dir, file, body))
			}
			launch, err := NewReportService(factory.NewParserFactory(), nil, cfg).ParseTestResults(context.Background(), paths, "")
			if err != nil {
				t.Fatalf("ParseTestResults() = %v", err)
			}
			pr := int32(0)
			if launch.CIPRNumber != nil {
				pr = *launch.CIPRNumber
			}
			if got, want := fmt.Sprint(launch.CIRunURL, " ", pr), fmt.Sprint(tc.url, " ", tc.pr); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
			job := ""
			if strings.TrimSuffix(strings.TrimSuffix(tc.url, "/attempts/1"), "/attempts/2") == tc.run.URL {
				job = tc.run.Job
			}
			if launch.CIJob != job {
				t.Errorf("job = %q, want %q: only a launch of the run it is uploaded from has its job", launch.CIJob, job)
			}
		})
	}
}
