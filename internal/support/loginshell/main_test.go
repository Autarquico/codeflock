package loginshell_test

import (
	"os"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/support/loginshell"
)

// A fake shell that answers at once can still take over a second to start on a
// loaded machine; the tests here are about what the shell says, not how fast.
func TestMain(m *testing.M) {
	loginshell.Timeout = 10 * time.Second
	os.Exit(m.Run())
}
