package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// semverPattern is a release version, with or without its "v": the major and
// the minor are what peers compare.
var semverPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// MinorVersion is the major and minor of a release: what peers compare.
type MinorVersion struct{ Major, Minor int }

// MinorOf is the minor version of a release, and false for a version that is
// not one (a local build, "dev").
func MinorOf(version string) (MinorVersion, bool) {
	m := semverPattern.FindStringSubmatch(version)
	if m == nil {
		return MinorVersion{}, false
	}
	major, errMajor := strconv.Atoi(m[1])
	minor, errMinor := strconv.Atoi(m[2])
	return MinorVersion{major, minor}, errMajor == nil && errMinor == nil
}

// Before reports whether v is an earlier minor version than w.
func (v MinorVersion) Before(w MinorVersion) bool {
	return v.Major < w.Major || v.Major == w.Major && v.Minor < w.Minor
}

// Compatible reports whether peers that run versions a and b talk to each
// other: the same major and minor. A version that is not a release is
// compatible with every other, so that a local build reaches the fleet.
func Compatible(a, b string) bool {
	ma, okA := MinorOf(a)
	mb, okB := MinorOf(b)
	return !okA || !okB || ma == mb
}

// versionFree are the ops whose shape never changes, which a peer of any
// version answers: they carry no version.
var versionFree = map[Op]bool{OpHello: true, OpUpgrade: true}

// CarriesVersion reports whether a request of op says the version of its sender.
func CarriesVersion(op Op) bool { return !versionFree[op] }

// IncompatibleError is a request from a peer of another minor version, or from
// one that does not say its version (a 0.5).
type IncompatibleError struct {
	// Theirs is the version of the sender, empty when it sent none.
	Theirs string
}

func (e *IncompatibleError) Error() string {
	if e.Theirs == "" {
		return "the request carries no version (the sender runs cflk 0.5 or older)"
	}
	return fmt.Sprintf("the request comes from cflk %s", e.Theirs)
}

// checkVersion looks at the version of a header before anything else is
// checked, so that a sender of another minor version learns that, and not
// which of its fields or ops this peer does not know. A header that is not a
// JSON object is left to the strict decoding.
func checkVersion(line []byte, ours string) error {
	var peek struct {
		Op      Op     `json:"op"`
		Version string `json:"version"`
	}
	if json.NewDecoder(bytes.NewReader(line)).Decode(&peek) != nil || versionFree[peek.Op] {
		return nil
	}
	if peek.Version == "" || !Compatible(peek.Version, ours) {
		return &IncompatibleError{Theirs: peek.Version}
	}
	return nil
}
