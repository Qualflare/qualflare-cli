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
		"GITHUB_REPOSITORY": "acme/shop", "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1",
	}
	for name, tc := range map[string]struct {
		set   map[string]string
		event string
		want  domain.CIRun
	}{
		"a push":                   {want: domain.CIRun{URL: url}},
		"a pull request":           {event: `{"pull_request":{"number":27,"title":"Add"}}`, want: domain.CIRun{URL: url, PRNumber: 27}},
		"a re-run":                 {set: map[string]string{"GITHUB_RUN_ATTEMPT": "3"}, want: domain.CIRun{URL: url, Attempt: "3"}},
		"no event file":            {set: map[string]string{"GITHUB_REF": "refs/pull/27/merge"}, want: domain.CIRun{URL: url, PRNumber: 27}},
		"a branch named like one":  {set: map[string]string{"GITHUB_REF": "refs/heads/refs/pull/27/merge"}, want: domain.CIRun{URL: url}},
		"a number out of range":    {set: map[string]string{"GITHUB_REF": "refs/pull/99999999999/merge"}, want: domain.CIRun{URL: url}},
		"a broken event file":      {event: `{"pull_request":`, want: domain.CIRun{URL: url}},
		"no attempt":               {set: map[string]string{"GITHUB_RUN_ATTEMPT": ""}, want: domain.CIRun{URL: url}},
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
			got := detectCIRun(env, func(path string) ([]byte, error) {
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
