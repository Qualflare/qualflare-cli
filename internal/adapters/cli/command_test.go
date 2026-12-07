package cli

import (
	"errors"
	"testing"

	"qualflare-cli/internal/oauth"
)

// An OAuth alias used against an endpoint other than its issuer is the same
// class of failure as a sign-in whose metadata names another issuer: both exit 3.
func TestCheckIssuerMismatchIsOriginMismatch(t *testing.T) {
	err := checkIssuer("a", "https://stage.example", "https://api.qualflare.com")
	if !errors.Is(err, oauth.ErrOriginMismatch) {
		t.Errorf("checkIssuer = %v, want an error that is oauth.ErrOriginMismatch", err)
	}
	if err := checkIssuer("a", "https://api.qualflare.com", "https://api.qualflare.com"); err != nil {
		t.Errorf("same origin: checkIssuer = %v, want nil", err)
	}
}
