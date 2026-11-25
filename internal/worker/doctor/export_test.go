package doctor

import "context"

// The checks that ask $SHELL are never the real ones in tests: each test that
// wants them says what the shell answers.
func init() {
	defaultShellPath = func(context.Context, string) string { return "" }
}
