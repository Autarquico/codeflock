package cli

import "testing"

// Text from outside cannot drive the terminal nor reorder what is printed.
func TestPrintableDropsWhatATerminalWouldActOn(t *testing.T) {
	for in, want := range map[string]string{
		"a\x1b[31mb":         "a[31mb",
		"line\nfake":         "linefake",
		"ok‮gnp.exe":         "okgnp.exe",
		"x⁦y⁩z":              "xyz",
		"plain text, ñ y 日本": "plain text, ñ y 日本",
	} {
		if got := printable(in); got != want {
			t.Errorf("printable(%q) = %q, want %q", in, got, want)
		}
	}
}
