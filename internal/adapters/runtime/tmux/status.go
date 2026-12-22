package tmux

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	cfruntime "github.com/Autarquico/codeflock/internal/adapters/runtime"
)

// StatusLine is what the second status line of the session of a Job says.
type StatusLine struct {
	Job, Peer, From, Harness string
	// WaitingMarker is the file that exists while the agent waits for a person.
	WaitingMarker string
}

// shellSafePath is a path that neither tmux nor /bin/sh reads anything into.
var shellSafePath = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)

// statusEscaper makes text mean itself in a status line, which tmux expands as
// a format and, before that, with strftime.
var statusEscaper = strings.NewReplacer("#", "##", "%", "%%")

func statusText(s string) string {
	return statusEscaper.Replace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}
		return c
	}, s))
}

// statusFormat is the line as a tmux format: the text, escaped, and the command
// that tells the state, only for a marker whose path is safe to run it with.
func statusFormat(line StatusLine) string {
	machine := line.Peer
	if machine != "" && line.From != "" {
		machine += " <- " + line.From
	}
	parts := []string{statusText("cflk " + line.Job)}
	for _, part := range []string{machine, line.Harness} {
		if part != "" {
			parts = append(parts, statusText(part))
		}
	}
	if filepath.IsAbs(line.WaitingMarker) && shellSafePath.MatchString(line.WaitingMarker) {
		parts = append(parts, "#([ -e "+line.WaitingMarker+" ] && echo waiting || echo running)")
	}
	return strings.Join(parts, " · ")
}

// SetStatusLine gives the session of h, and no other, a second status line. It
// can be repeated. If a step fails the session is left with no line of its own.
func (r *Runtime) SetStatusLine(ctx context.Context, h cfruntime.Handle, line StatusLine) error {
	session, err := r.session(h)
	if err != nil {
		return err
	}
	first, stderr, err := r.exec(ctx, "show-options", "-gv", "status-format[0]")
	if err != nil {
		return fmt.Errorf("tmux: reading the status line: %w (%s)", err, strings.TrimSpace(stderr))
	}
	target := "=" + session + ":"
	// A session with any status-format of its own no longer inherits the first
	// line, so it is copied. `status 2` goes last: it is what shows the second.
	for _, option := range [][2]string{
		{"status-format[0]", strings.TrimSuffix(first, "\n")},
		{"status-format[1]", statusFormat(line)},
		{"status-interval", "5"},
		{"status", "2"},
	} {
		value := option[1]
		// tmux reads a ';' that ends an argument as the end of the command.
		if head, ok := strings.CutSuffix(value, ";"); ok {
			value = head + `\;`
		}
		if _, stderr, err := r.exec(ctx, "set-option", "-t", target, option[0], value); err != nil {
			r.unsetStatusLine(context.WithoutCancel(ctx), target)
			return fmt.Errorf("tmux: setting %s of %s: %w (%s)", option[0], session, err, strings.TrimSpace(stderr))
		}
	}
	return nil
}

// unsetStatusLine returns a session to the global options, as far as tmux lets
// it. status-format is unset whole: unsetting its elements leaves an empty
// array, which still hides the global one.
func (r *Runtime) unsetStatusLine(ctx context.Context, target string) {
	ctx, cancel := context.WithTimeout(ctx, waitDelay)
	defer cancel()
	for _, option := range []string{"status", "status-interval", "status-format"} {
		_, _, _ = r.exec(ctx, "set-option", "-u", "-t", target, option)
	}
}
