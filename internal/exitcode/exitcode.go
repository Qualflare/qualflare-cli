// Package exitcode lists the process exit codes qf returns, so CI jobs and
// agents can tell a failure worth retrying from one that needs a person.
package exitcode

// The exit codes. An upload that exited Transient may already be recorded.
const (
	OK        = 0 // success
	Generic   = 1 // any other failure
	Auth      = 3 // token rejected (401), sign-in ended, issuer or endpoint mismatch
	Forbidden = 4 // plan limit or access denied (402/403)
	NotFound  = 5 // 404
	Transient = 7 // 429, 5xx, network error, timeout, lock wait, a 200 that is not JSON
)

// Entry describes one exit code. Retry is true only for a failure that may
// clear by itself, so trying again later can succeed.
type Entry struct {
	Code    int
	Meaning string
	Retry   bool
}

// Table returns one row per exit code, in ascending order.
func Table() []Entry {
	return []Entry{
		{Code: OK, Meaning: "Success"},
		{Code: Generic, Meaning: "Other failure"},
		{Code: Auth, Meaning: "Token rejected (401), sign-in ended, issuer or endpoint mismatch"},
		{Code: Forbidden, Meaning: "Plan limit or access denied (402/403)"},
		{Code: NotFound, Meaning: "Not found (404)"},
		{Code: Transient, Meaning: "Temporary, retry later: 429, 5xx, a network error or timeout, an answer that is not JSON. " +
			"A failed upload may already be recorded: check the project's launches before uploading again", Retry: true},
	}
}
