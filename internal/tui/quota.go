package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Autarquico/codeflock/internal/cli"
)

// quotaWarn is the percent from which a quota is shown as a warning.
const quotaWarn = 80

// The panel needs a terminal of this size, and takes at most a quarter of the
// body (never less than panelMinRows) after leaving the list and the detail
// their reserve.
const (
	panelMinWidth  = 60
	panelMinHeight = 16
	panelMinRows   = 2
	listReserve    = 3
	detailReserve  = 6
)

// A bar is as wide as the terminal allows, within these.
const (
	minBar = 3
	maxBar = 10
)

const (
	harnessWidth = len("claude")
	resetText    = "reiniciada"
	percentWidth = len("100%")
	gap          = "  "
)

// The rank of a quota: what survives a cut first.
const (
	rankWarning = iota
	rankCurrent
	rankStale
	rankNoFigure
)

// quotaEntry is the quota of one harness of one peer.
type quotaEntry struct {
	peer, harness string
	rank          int
	used          float64           // of the fullest window
	windows       []cli.ShownWindow // none when there is no figure
	age           cli.ObservationAge
	figure        string // the one word for it: `85%`, `reiniciada`, `?`, `unsupported`
	why           string // why there is no figure
}

func newQuotaEntry(peer string, h cli.HarnessQuota, windows []cli.ShownWindow, age cli.ObservationAge) quotaEntry {
	e := quotaEntry{peer: clean(peer), harness: h.Harness, rank: rankNoFigure, figure: "?", why: clean(h.Reason)}
	switch {
	case h.Status == cli.QuotaUnsupported:
		e.figure = "unsupported"
	case h.Status != cli.QuotaOK:
	case len(windows) == 0:
		e.why = "sin ventanas abiertas"
	default:
		first := windows[0]
		e.windows, e.age, e.used, e.why = windows, age, first.Used, ""
		e.figure = first.Percent + "%"
		if first.Reset {
			e.figure = resetText
		}
		switch {
		case age.Stale:
			e.rank = rankStale
		case !first.Reset && first.Used >= quotaWarn:
			e.rank = rankWarning
		default:
			e.rank = rankCurrent
		}
	}
	return e
}

// quotaEntries is one entry per peer and harness, the ones that matter first: a
// warning, then the current, the old and the ones without a figure, each group
// the fullest first.
func (m *Model) quotaEntries() []quotaEntry {
	now := m.now()
	var entries []quotaEntry
	for _, p := range m.quota {
		if p.Quota == nil {
			continue
		}
		for _, h := range p.Quota.Harnesses {
			if h.Harness == "claude" || h.Harness == "codex" {
				entries = append(entries, newQuotaEntry(p.Name, h, h.ShownWindows(now), h.Age(now)))
			}
		}
	}
	slices.SortStableFunc(entries, func(a, b quotaEntry) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.used, a.used))
	})
	return entries
}

// style is the colour of the whole row: an old observation is faint even when
// it is full.
func (e quotaEntry) style(th Theme) lipgloss.Style {
	switch e.rank {
	case rankWarning:
		return th.Warning
	case rankCurrent:
		return th.Text
	}
	return th.Faint
}

// headerEntry is a quota in the header: in full, and what its short form is made
// of for a narrow terminal.
type headerEntry struct {
	full, name, figure string
	style              lipgloss.Style
}

// short is the name and the figure within width: the name is cut to leave the
// figure whole, and goes when there is no room for it.
func (e headerEntry) short(width int) string {
	text := e.figure
	if room := width - ansi.StringWidth(" "+e.figure); room > 0 {
		text = ansi.Truncate(e.name, room, "…") + " " + text
	}
	return e.style.Render(text)
}

// headerQuota is what the header says of the quota when there is no panel. The
// reading of a failed refresh is never shown as current.
func (m *Model) headerQuota() []headerEntry {
	th := m.theme
	if m.quotaErr != nil {
		return []headerEntry{{th.Faint.Render("quota ?"), "quota", "?", th.Faint}}
	}
	var out []headerEntry
	for _, e := range m.quotaEntries() {
		full := e.peer + " " + e.harness + " " + e.figure
		if e.rank == rankStale {
			full += " " + e.age.Text
		}
		style := e.style(th)
		out = append(out, headerEntry{style.Render(full), e.peer, e.figure, style})
	}
	return out
}

// fitQuota appends the entries that fit after the counts. The first one, the
// one that matters most, is always there: shortened if it must, and the counts
// give way to it.
func fitQuota(counts string, entries []headerEntry, width int) string {
	if len(entries) == 0 {
		return counts
	}
	first := entries[0]
	text := first.full
	if ansi.StringWidth(counts+gap+text) > width {
		text = first.short(width - len(gap))
	}
	if room := width - ansi.StringWidth(gap+text); ansi.StringWidth(counts) > room {
		counts = ansi.Truncate(counts, max(room, 0), "…")
	}
	out := counts + gap + text
	for _, e := range entries[1:] {
		if ansi.StringWidth(out+gap+e.full) > width {
			break
		}
		out += gap + e.full
	}
	return out
}

// quotaPanel is the rows of the quota panel for a body of that many rows; none
// when the terminal is too small for it or there is no current reading.
func (m *Model) quotaPanel(body int) []string {
	if m.quotaErr != nil || m.width < panelMinWidth || m.height < panelMinHeight {
		return nil
	}
	entries := m.quotaEntries()
	room := min(max(body/4, panelMinRows), body-1-listReserve-detailReserve) // 1: its rule
	more := 0
	if len(entries) > room {
		more = len(entries) - (room - 1)
		entries = entries[:room-1]
	}
	cols := quotaColumnsFor(entries, m.width)
	var rows []string
	for _, e := range entries {
		rows = append(rows, m.quotaRow(e, cols))
	}
	if more > 0 {
		rows = append(rows, m.theme.Faint.Render(fmt.Sprintf("%s+%d más", gap, more)))
	}
	return rows
}

// quotaColumns are the widths every row of the panel shares.
type quotaColumns struct {
	name, label, windows, bar int
	reset                     bool // some window shown says `reiniciada`
	compact                   bool // no `hace` in the age, no space before a bar
	more                      int  // the column of the `+N` of dropped windows
}

// cell is the width of one window: label, bar and percent.
func (c quotaColumns) cell(bar int) int {
	figure := bar + 1 + percentWidth
	if !c.compact {
		figure++ // the space after the label
	}
	if c.reset {
		figure = max(figure, 1+len(resetText))
	}
	return c.label + figure
}

// age is the age of an observation as the panel writes it.
func (c quotaColumns) age(a cli.ObservationAge) string {
	if c.compact {
		return strings.Replace(a.Text, "hace ", "", 1)
	}
	return a.Text
}

// quotaColumnsFor makes the bars fit the width: the age and the labels are
// compacted, then the least full windows are dropped and counted, the peer names
// are cut and the bars shrink.
func quotaColumnsFor(entries []quotaEntry, width int) quotaColumns {
	var c quotaColumns
	for _, e := range entries {
		c.name = max(c.name, ansi.StringWidth(e.peer))
		c.windows = max(c.windows, len(e.windows))
		for _, w := range e.windows {
			c.label = max(c.label, len(w.Label))
			c.reset = c.reset || w.Reset
		}
	}
	const minName = 4
	most := c.windows
	need := func(bar int) int {
		age := 0
		for _, e := range entries {
			age = max(age, ansi.StringWidth(c.age(e.age)))
		}
		fixed := 4*len(gap) + harnessWidth + age // indent and the gaps around the columns
		return fixed + c.windows*c.cell(bar) + max(c.windows-1, 0)*len(gap) + c.more
	}
	c.compact = minName+need(minBar) > width
	for c.windows > 1 && minName+need(minBar) > width {
		c.windows--
		c.more = len(gap) + len(fmt.Sprintf("+%d", most-c.windows))
	}
	c.name = min(c.name, width/4, max(minName, width-need(minBar)))
	for c.bar = maxBar; c.bar > minBar && c.name+need(c.bar) > width; {
		c.bar--
	}
	return c
}

func (m *Model) quotaRow(e quotaEntry, c quotaColumns) string {
	th := m.theme
	style := e.style(th)
	row := gap + style.Render(pad(ansi.Truncate(e.peer, c.name, "…"), c.name)) +
		gap + style.Render(pad(e.harness, harnessWidth)) + gap
	if len(e.windows) == 0 {
		text := e.figure
		if e.why != "" {
			text += " · " + e.why
		}
		return row + style.Render(text)
	}
	cells := make([]string, c.windows)
	for i := range cells {
		var cell string
		if i < len(e.windows) {
			w := e.windows[i]
			label := pad(w.Label, c.label)
			if w.Reset {
				cell = th.Faint.Render(label + " " + resetText)
			} else {
				if !c.compact {
					label += " "
				}
				cell = style.Render(fmt.Sprintf("%s%s %*s", label, bar(w.Used, c.bar), percentWidth, w.Percent+"%"))
			}
		}
		cells[i] = pad(cell, c.cell(c.bar))
	}
	age := th.Faint
	if e.rank == rankWarning {
		age = style
	}
	row += strings.Join(cells, gap)
	if c.more > 0 {
		var more string
		if n := len(e.windows) - c.windows; n > 0 {
			more = gap + th.Faint.Render(fmt.Sprintf("+%d", n))
		}
		row += pad(more, c.more)
	}
	return row + gap + age.Render(c.age(e.age))
}

// bar is used percent of width cells, rounded down like the figure next to it.
func bar(used float64, width int) string {
	full := max(0, min(width, int(used*float64(width)/100)))
	return strings.Repeat("█", full) + strings.Repeat("░", width-full)
}
