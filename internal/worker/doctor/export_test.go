package doctor

import (
	"context"
	"errors"
)

// What asks $SHELL or the claude CLI is never the real one in tests: each test
// that wants an answer says it.
func init() {
	sshdShell = func(context.Context, string, string) (string, bool) { return "", false }
	sshdCredential = func(context.Context) (bool, bool) { return false, false }
	defaultAuthStatus = func(context.Context) ([]byte, error) { return nil, errors.New("not asked") }
}
