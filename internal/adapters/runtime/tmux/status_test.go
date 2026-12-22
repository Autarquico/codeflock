package tmux

import "testing"

func TestStatusFormat_EscapesTheText(t *testing.T) {
	got := statusFormat(StatusLine{Job: "j#(x)", Peer: "p%H", From: "q\x1b\n\t\x7f\u009b", Harness: "#[h]"})
	if want := "cflk j##(x) · p%%H <- q · ##[h]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestStatusFormat_LeavesOutWhatIsEmpty(t *testing.T) {
	if got, want := statusFormat(StatusLine{Job: "j", Harness: "claude", From: "q"}), "cflk j · claude"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := statusFormat(StatusLine{Job: "j"}), "cflk j"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestStatusFormat_AsksForTheStateOnlyWithASafeAbsolutePath(t *testing.T) {
	const bare = "cflk j"
	safe := "/home/a/.local/state/cflk/jobs/job-a_b/waiting"
	if got, want := statusFormat(StatusLine{Job: "j", WaitingMarker: safe}), bare+" · #([ -e "+safe+" ] && echo waiting || echo running)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, path := range []string{"", "rel/waiting", "/a b", "/a'b", `/a"b`, "/a#b", "/a%b", "/a;b", "/a$b", "/a`b", "/a)b", "/a\nb", "/a\n", "/á"} {
		if got := statusFormat(StatusLine{Job: "j", WaitingMarker: path}); got != bare {
			t.Errorf("%q: got %q", path, got)
		}
	}
}
