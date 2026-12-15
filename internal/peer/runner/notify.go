package runner

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// turnComplete is the type of the notification Codex sends when a turn ends.
const turnComplete = "agent-turn-complete"

// HandleNotify is the program Codex runs with `notify`: payload is the JSON it
// passes as its last argument. It writes the waiting marker when the turn that
// ended is the one of the Job's session, and does nothing for any other
// notification: Codex also notifies for its internal threads (the one that
// writes the title), whose thread-id is not the Job's. The Job's session is in
// sessionFile, which the launch writes once it knows it; a turn that ends
// before that is kept (pendingSuffix) and the launch marks it waiting then.
func HandleNotify(markerPath, sessionFile, payload string) error {
	_, err := NotifyTurn(markerPath, sessionFile, payload)
	return err
}

// NotifyTurn is HandleNotify that also says which turn of the Job's session
// ended, when the marker was written for one: a key that is the same however
// many times Codex reports that turn.
func NotifyTurn(markerPath, sessionFile, payload string) (string, error) {
	var n struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread-id"`
		TurnID   string `json:"turn-id"`
	}
	if err := json.Unmarshal([]byte(payload), &n); err != nil {
		return "", fmt.Errorf("runner: notify payload: %w", err)
	}
	if n.Type != turnComplete || n.ThreadID == "" {
		return "", nil
	}
	known, err := sessionOf(sessionFile)
	if err != nil {
		return "", err
	}
	if known == "" {
		// The launch has not found its session yet (a first turn that ends before
		// Codex's rollout is seen): keep the turn, and look again, in this order so
		// that the launch either sees the turn or this sees the session.
		if err := recordTurn(sessionFile+pendingSuffix, n.ThreadID, turnKey(n.TurnID, payload)); err != nil {
			return "", err
		}
		if known, err = sessionOf(sessionFile); err != nil {
			return "", err
		}
	}
	if known != n.ThreadID {
		return "", nil
	}
	if err := atomicfile.Write(markerPath, nil, 0o600); err != nil {
		return "", err
	}
	return turnKey(n.TurnID, payload), nil
}

// FirstTurn is the turn key of a turn that ended before the launch knew its
// session, when the record of it has no key (a launch of an older cflk).
const FirstTurn = "first"

// turnKey names a turn safely as a file name: Codex's turn id, or the digest
// of the notification when it has none.
func turnKey(turnID, payload string) string {
	if ValidTurn(turnID) {
		return turnID
	}
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:8])
}

var turnPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ValidTurn says whether key can be the key of a turn: it names a file.
func ValidTurn(key string) bool { return turnPattern.MatchString(key) }

// MarkWaiting writes the waiting marker if it is not there, and says whether it
// wrote it: the one of two hooks that fire at once that did is the start of a turn.
func MarkWaiting(markerPath string) (bool, error) {
	f, err := os.OpenFile(markerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a file of the launch
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("runner: writing the waiting marker: %w", err)
	}
	return true, f.Close()
}

// pendingSuffix names, next to the session file, the threads whose turn ended
// before the session was known.
const pendingSuffix = ".turns"

// markTurnsEndedBefore writes the waiting marker if the turn of session ended
// before the launch knew it; the launch calls it right after recording the session.
func markTurnsEndedBefore(markerPath, sessionFile, session string, onWaiting func(launchDir, turn string)) error {
	raw, err := os.ReadFile(sessionFile + pendingSuffix) //nolint:gosec // a file of the launch
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("runner: reading the turns of the launch: %w", err)
	}
	for line := range strings.Lines(string(raw)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != session {
			continue
		}
		if err := atomicfile.Write(markerPath, nil, 0o600); err != nil {
			return err
		}
		if onWaiting != nil {
			// The key of the turn as Codex's notify computed it: whichever of the
			// two marks the turn, the notice is claimed once.
			onWaiting(filepath.Dir(markerPath), cmp.Or(strings.Join(fields[1:], ""), FirstTurn))
		}
		return nil
	}
	return nil
}

func recordTurn(path, threadID, turn string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // a file of the launch
	if err != nil {
		return fmt.Errorf("runner: recording the turn: %w", err)
	}
	_, werr := f.WriteString(threadID + " " + turn + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("runner: recording the turn: %w", werr)
	}
	return nil
}

// sessionOf is the session the launch recorded; empty if it has not yet.
func sessionOf(sessionFile string) (string, error) {
	raw, err := os.ReadFile(sessionFile) //nolint:gosec // a file of the launch
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("runner: reading the session of the Job: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}
