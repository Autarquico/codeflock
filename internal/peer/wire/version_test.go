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

func TestUpgradeHasAFrozenShapeThatCarriesNoVersion(t *testing.T) {
	var buf strings.Builder
	if err := WriteRequest(&buf, Request{Op: OpUpgrade, Release: "v0.6.1"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != `{"op":"upgrade","release":"v0.6.1"}`+"\n" {
		t.Errorf("the request of an upgrade is %q", got)
	}
	for name, header := range map[string]string{
		"a version":     `{"op":"upgrade","version":"0.6.0","release":"v0.6.1"}`,
		"no release":    `{"op":"upgrade"}`,
		"not a release": `{"op":"upgrade","release":"latest"}`,
		"another field": `{"op":"upgrade","release":"v0.6.1","job":"job-abcdefghij"}`,
	} {
		if _, _, err := ReadRequest(strings.NewReader(header + "\n")); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if _, _, err := ReadRequestAs(strings.NewReader(`{"op":"upgrade","release":"v0.7.0"}`+"\n"), "0.6.0"); err != nil {
		t.Errorf("an upgrade from another version: %v", err)
	}
	req := Request{Op: OpUpgrade, Release: "v0.6.1"}
	if (Response{Upgrade: &Upgrade{From: "0.6.0", To: "0.6.1"}}).Expect(req) != nil || (Response{Hello: &Hello{}}).Expect(req) == nil {
		t.Error("an upgrade expects its own answer")
	}
}
