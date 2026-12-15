package wire

import (
	"errors"
	"strings"
	"testing"
)

func TestCompatibleIsTheSameMinorVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.6.0", "0.6.0", true},
		{"0.6.0", "v0.6.2-beta.1", true},
		{"0.6.0+build.7", "0.6.9", true},
		{"0.6.0", "0.5.0", false},
		{"0.6.0", "0.7.0", false},
		{"1.6.0", "0.6.0", false},
		{"dev", "0.5.0", true},
		{"0.6.0", "", true},
		{"0.6", "0.7.0", true},
	} {
		if got := Compatible(c.a, c.b); got != c.want {
			t.Errorf("Compatible(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestAPeerReadsOnlyRequestsOfItsMinorVersion(t *testing.T) {
	for name, c := range map[string]struct {
		header       string
		incompatible bool
	}{
		"hello without a version":            {`{"op":"hello"}`, false},
		"the same minor":                     {`{"op":"ps","version":"0.6.3"}`, false},
		"a local build":                      {`{"op":"ps","version":"dev"}`, false},
		"no version: a 0.5":                  {`{"op":"ps"}`, true},
		"an older minor":                     {`{"op":"ps","version":"0.5.0"}`, true},
		"an op and a field it does not know": {`{"op":"eval","version":"0.7.0","argv":["make"]}`, true},
		"not JSON":                           {`ps`, false},
	} {
		_, _, err := ReadRequestAs(strings.NewReader(c.header+"\n"), "0.6.0")
		var incompatible *IncompatibleError
		if errors.As(err, &incompatible) != c.incompatible {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHelloCarriesNoVersion(t *testing.T) {
	if err := (Request{Op: OpHello, Version: "0.6.0"}).Validate(); err == nil {
		t.Error("a hello with a version must be refused: its shape never changes")
	}
}
