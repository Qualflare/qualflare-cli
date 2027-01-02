package config

import (
	"errors"
	"testing"

	"qualflare-cli/internal/core/domain"
)

func TestDetectCIRun(t *testing.T) {
	const url = "https://github.com/acme/shop/actions/runs/123"
	actions := map[string]string{
		"GITHUB_ACTIONS": "true", "GITHUB_SERVER_URL": "https://github.com",
		"GITHUB_REPOSITORY": "acme/shop", "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1", "GITHUB_JOB": "e2e",
	}
	for name, tc := range map[string]struct {
		set   map[string]string
		event string
		want  domain.CIRun
	}{
		"a push":                   {want: domain.CIRun{Job: "e2e", URL: url}},
		"a pull request":           {event: `{"pull_request":{"number":27,"title":"Add"}}`, want: domain.CIRun{Job: "e2e", URL: url, PRNumber: 27}},
		"a re-run":                 {set: map[string]string{"GITHUB_RUN_ATTEMPT": "3"}, want: domain.CIRun{Job: "e2e", URL: url, Attempt: "3"}},
		"no event file":            {set: map[string]string{"GITHUB_REF": "refs/pull/27/merge"}, want: domain.CIRun{Job: "e2e", URL: url, PRNumber: 27}},
		"a branch named like one":  {set: map[string]string{"GITHUB_REF": "refs/heads/refs/pull/27/merge"}, want: domain.CIRun{Job: "e2e", URL: url}},
		"a number out of range":    {set: map[string]string{"GITHUB_REF": "refs/pull/99999999999/merge"}, want: domain.CIRun{Job: "e2e", URL: url}},
		"a broken event file":      {event: `{"pull_request":`, want: domain.CIRun{Job: "e2e", URL: url}},
		"no attempt":               {set: map[string]string{"GITHUB_RUN_ATTEMPT": ""}, want: domain.CIRun{Job: "e2e", URL: url}},
		"not a GitHub job":         {set: map[string]string{"GITHUB_ACTIONS": ""}},
		"another server":           {set: map[string]string{"GITHUB_SERVER_URL": "https://git.acme.test"}},
		"no run id":                {set: map[string]string{"GITHUB_RUN_ID": ""}},
		"a path in the repository": {set: map[string]string{"GITHUB_REPOSITORY": "acme/shop/../x"}},
	} {
		t.Run(name, func(t *testing.T) {
			env := func(k string) string {
				if v, ok := tc.set[k]; ok {
					return v
				}
				if k == "GITHUB_EVENT_PATH" && tc.event != "" {
					return "event.json"
				}
				return actions[k]
			}
			got := DetectCIRun(env, func(path string) ([]byte, error) {
				if path != "event.json" {
					return nil, errors.New("no file")
				}
				return []byte(tc.event), nil
			})
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDetectCIRun_Job(t *testing.T) {
	for name, tc := range map[string]struct {
		job, name, matrix string
		want              string
	}{
		"no matrix":                 {job: "e2e", want: "e2e"},
		"a job outside of a matrix": {job: "e2e", matrix: "null", want: "e2e"},
		"a matrix":                  {job: "e2e", matrix: `{"browser":"webkit"}`, want: "e2e (webkit)"},
		"the order of the workflow": {job: "e2e", matrix: "{\n  \"os\": \"ubuntu-latest\",\n  \"browser\": \"webkit\"\n}", want: "e2e (ubuntu-latest, webkit)"},
		"numbers and booleans":      {job: "e2e", matrix: `{"node":22.10,"shard":1,"headed":false}`, want: "e2e (22.10, 1, false)"},
		"values that are not simple": {
			job: "e2e", matrix: `{"project":{"name":"a"},"tags":["x"],"extra":null,"empty":" ","browser":"webkit"}`, want: "e2e (webkit)",
		},
		"only values that are not simple": {job: "e2e", matrix: `{"project":{"name":"a"}}`, want: "e2e"},
		"no object":                       {job: "e2e", matrix: `["webkit"]`, want: "e2e"},
		"broken text":                     {job: "e2e", matrix: `{"browser":"webkit","shard":`, want: "e2e"},
		"a name of its own":               {job: "e2e", name: " E2E on WebKit ", matrix: `{"browser":"webkit"}`, want: "E2E on WebKit"},
		"a blank name":                    {job: "e2e", name: " ", want: "e2e"},
		"no job":                          {matrix: `{"browser":"webkit"}`},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{
				"GITHUB_ACTIONS": "true", "GITHUB_SERVER_URL": "https://github.com", "GITHUB_REPOSITORY": "acme/shop",
				"GITHUB_RUN_ID": "123", "GITHUB_JOB": tc.job, "QF_JOB_NAME": tc.name, "QF_MATRIX": tc.matrix,
			}
			got := DetectCIRun(func(k string) string { return env[k] }, func(string) ([]byte, error) { return nil, errors.New("no file") })
			if got.Job != tc.want {
				t.Errorf("got %q, want %q", got.Job, tc.want)
			}
		})
	}
}
