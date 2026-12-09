package remote

import "testing"

func TestCleanTextDropsBidiAndZeroWidthCharacters(t *testing.T) {
	if got := cleanText("mac\u200b-mini \u202eknil\u2066 down\n"); got != "mac-mini knil down" {
		t.Errorf("got %q", got)
	}
}
