package claude

import (
	"encoding/json"
	"fmt"
	"time"
)

// AuthStatusArgv is the official, local check of the login: `claude auth status`
// answers from what is stored (and the token in the environment) without calling
// the service, so it proves that a login is there and not expired by its own
// date, never that the service still accepts it.
var AuthStatusArgv = []string{"claude", "auth", "status", "--json"}

// LoginState is what `claude auth status` says about the login.
type LoginState int

const (
	// LoginUnverified is no answer worth believing: the command is missing, timed
	// out, failed or printed something else. Nothing is claimed about the login.
	LoginUnverified LoginState = iota
	// LoginPresent is a login the CLI reports as active and not expired.
	LoginPresent
	// LoginRejected is a login the CLI itself reports as closed or expired.
	LoginRejected
)

// ParseAuthStatus judges the stdout of AuthStatusArgv at now. The reason of a
// rejection is fit to show; no field of the output but its verdict and expiry
// is ever returned, so nothing about the account leaks.
func ParseAuthStatus(stdout []byte, now time.Time) (LoginState, string) {
	var s struct {
		LoggedIn  *bool   `json:"loggedIn"`
		ExpiresAt *string `json:"loginExpiresAt"`
	}
	if json.Unmarshal(stdout, &s) != nil || s.LoggedIn == nil {
		return LoginUnverified, ""
	}
	if !*s.LoggedIn {
		return LoginRejected, "claude auth status: sin sesión iniciada"
	}
	if s.ExpiresAt != nil {
		if at, err := time.Parse(time.RFC3339, *s.ExpiresAt); err == nil && !at.After(now) {
			return LoginRejected, fmt.Sprintf("claude: el login caducó el %s", at.UTC().Format("2006-01-02"))
		}
	}
	return LoginPresent, ""
}
