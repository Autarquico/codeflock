package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Autarquico/codeflock/internal/cli"
)

// View draws the header, the fleet list, the detail of the selected Job and
// the footer.
func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m *Model) render() string {
	th := m.theme
	rule := th.Rule.Render(strings.Repeat("─", max(m.width, 1)))

	listRows := m.listRows()

	// header + rule + list + rule + detail + footer
	body := max(m.height-4, 2)
	listH := min(len(listRows), max(body/2, 1))
	detailH := max(body-listH, 1)
	head, screen := m.detail(detailH)

	lines := []string{m.header(), rule}
	lines = append(lines, window(listRows, listH, m.cursorRow())...)
	lines = append(lines, rule)
	head = head[:min(len(head), detailH-min(minScreenRows, len(screen)))]
	lines = append(lines, head...)
	lines = append(lines, tail(screen, detailH-len(head))...)
	lines = append(lines, m.footer())
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, m.width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m *Model) header() string {
	th := m.theme
	waiting := 0
	for _, j := range m.list.Jobs {
		if j.State == "waiting" {
			waiting++
		}
	}
	h := th.Title.Render("CODE FLOCK") + th.Faint.Render(fmt.Sprintf("  %d jobs", len(m.list.Jobs)))
	if waiting > 0 {
		h += "  " + th.Warning.Render(fmt.Sprintf("%d waiting", waiting))
	}
	if n := len(m.list.Unreachable); n > 0 {
		h += "  " + th.Danger.Render(fmt.Sprintf("%d unreachable", n))
	}
	return fitQuota(h, m.quotaEntries(), m.width)
}

// quotaWarn is the percent from which a quota is shown as a warning.
const quotaWarn = 80

// quotaEntry is one peer's quota in the header: in full, and shortened for a
// narrow terminal.
type quotaEntry struct {
	rank        int // 0 warning, 1 current, 2 old, 3 no figure: what survives truncation first
	used        float64
	full, short string
}

// quotaEntries is one entry per peer with Codex, the ones that matter first: a
// warning, the fullest first, then the current, the old, and the ones without a
// figure. A quota that cannot be had is `?`, its reason in the detail; one
// observed long ago is faint, with its age; the reading of a failed refresh is
// never shown as current.
func (m *Model) quotaEntries() []quotaEntry {
	th := m.theme
	if m.quotaErr != nil {
		q := th.Faint.Render("quota ?")
		return []quotaEntry{{rank: 3, full: q, short: q}}
	}
	now := m.now()
	var entries []quotaEntry
	for _, p := range m.quota {
		h, ok := codexQuota(p)
		if !ok {
			continue
		}
		name := clean(p.Name)
		entry := func(style lipgloss.Style, rank int, used float64, figure string) quotaEntry {
			return quotaEntry{rank, used, style.Render(name + " codex " + figure), style.Render(name + " " + strings.Fields(figure)[0])}
		}
		head, usable := h.Headline(now)
		switch {
		case !usable && h.Status == cli.QuotaUnsupported:
			entries = append(entries, entry(th.Faint, 3, 0, "unsupported"))
		case !usable:
			entries = append(entries, entry(th.Faint, 3, 0, "?"))
		case head.Stale:
			entries = append(entries, entry(th.Faint, 2, head.Used, quotaFigure(head)+" "+clean(head.Age)))
		case !head.Reset && head.Used >= quotaWarn:
			entries = append(entries, entry(th.Warning, 0, head.Used, quotaFigure(head)))
		default:
			entries = append(entries, entry(th.Text, 1, head.Used, quotaFigure(head)))
		}
	}
	slices.SortStableFunc(entries, func(a, b quotaEntry) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.used, a.used))
	})
	return entries
}

// fitQuota appends the entries that fit after the counts. The first one, the
// one that matters most, is always there: shortened if it must, and the counts
// give way to it.
func fitQuota(counts string, entries []quotaEntry, width int) string {
	if len(entries) == 0 {
		return counts
	}
	const gap = "  "
	first := entries[0]
	text := first.full
	if ansi.StringWidth(counts+gap+text) > width {
		text = first.short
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

func quotaFigure(h cli.QuotaHeadline) string {
	if h.Reset {
		return "reiniciada"
	}
	return h.Percent() + "%"
}

// codexQuota is the quota a peer says for Codex; false when the peer did not
// answer or has no Codex.
func codexQuota(p cli.PeerView) (cli.HarnessQuota, bool) {
	if p.Quota == nil {
		return cli.HarnessQuota{}, false
	}
	for _, h := range p.Quota.Harnesses {
		if h.Harness == "codex" {
			return h, true
		}
	}
	return cli.HarnessQuota{}, false
}

// cursorRow is the index of the selected Job among the list rows.
func (m *Model) cursorRow() int { return m.cursor }

func (m *Model) listRows() []string {
	th := m.theme
	switch {
	case !m.loaded:
		return []string{th.Faint.Render("reading the fleet…")}
	case m.listErr != nil && len(m.list.Jobs) == 0:
		return []string{th.Danger.Render("cannot list: " + clean(m.listErr.Error()))}
	}
	jobs := m.list.Jobs
	w := func(get func(cli.JobView) string) int {
		n := 0
		for _, j := range jobs {
			n = max(n, ansi.StringWidth(clean(get(j))))
		}
		return n
	}
	wPeer := w(func(j cli.JobView) string { return j.Peer })
	wRepo := w(func(j cli.JobView) string { return j.Repo })
	wBranch := w(func(j cli.JobView) string { return j.Branch })
	wHarness := w(func(j cli.JobView) string { return j.Harness })

	var rows []string
	if m.listErr != nil {
		rows = append(rows, th.Danger.Render("cannot list (stale, read-only): "+clean(m.listErr.Error())))
	}
	for i, j := range jobs {
		marker := "  "
		if i == m.cursor && m.listErr == nil {
			marker = th.Accent.Render("▸ ")
		}
		state := clean(j.State)
		if j.Problem != "" {
			state += "?"
		}
		cells := []string{
			m.stateStyle(j.State).Render(pad(state, 9)),
			th.Text.Render(pad(clean(j.Peer), wPeer)),
			th.Text.Render(pad(dash(clean(j.Repo)), wRepo)),
			th.Faint.Render(pad(dash(clean(j.Branch)), wBranch)),
			th.Faint.Render(pad(dash(clean(j.Harness)), wHarness)),
			th.Faint.Render(clean(j.ID)),
		}
		rows = append(rows, marker+strings.Join(cells, "  "))
	}
	if len(jobs) == 0 {
		rows = append(rows, th.Faint.Render("no Jobs"))
	}
	for _, u := range m.list.Unreachable {
		rows = append(rows, "  "+th.Danger.Render("unreachable")+"  "+th.Text.Render(clean(u.Peer))+th.Faint.Render("  "+clean(u.Problem)))
	}
	return rows
}

func (m *Model) stateStyle(state string) lipgloss.Style {
	th := m.theme
	switch state {
	case "waiting":
		return th.Warning.Bold(true)
	case "running":
		return th.Success
	case "lost", "failed":
		return th.Danger
	}
	return th.Faint
}

// minScreenRows is what the screen keeps of the detail when the head wants more:
// enough for a question and its options.
const minScreenRows = 3

// detail is the detail of the selected Job in two parts: the head (title,
// problems, tokens, why a quota is `?`), which gives way to leave the screen
// minScreenRows, and the screen, of which only the last rows that fit are shown.
// When the head does not fit, tokens collapse to their total.
func (m *Model) detail(height int) (head, screen []string) {
	th := m.theme
	j, ok := m.selected()
	if !ok {
		return []string{th.Faint.Render("select a Job to see its screen")}, nil
	}
	head = []string{th.Title.Render(clean(j.ID)) + th.Faint.Render(fmt.Sprintf("  %s on %s · gen %d", clean(j.State), clean(j.Peer), j.Gen))}
	if j.Problem != "" {
		head = append(head, th.Warning.Render("problem: "+clean(j.Problem)))
	}
	if m.screenErr != nil {
		head = append(head, th.Danger.Render("no screen: "+clean(m.screenErr.Error())))
	}
	for l := range strings.SplitSeq(strings.TrimRight(cleanScreen(m.screen), "\n"), "\n") {
		screen = append(screen, th.Text.Render(l))
	}
	budget := height - min(minScreenRows, len(screen))
	rest := m.quotaProblems(j)
	full := append(slices.Clone(head), append(m.usageRows(false), rest...)...)
	if len(full) <= budget {
		return full, screen
	}
	return append(head, append(m.usageRows(true), rest...)...), screen
}

// usageRows are the `tokens` rows of the selected Job: what `cflk show` prints,
// labels with their colon and aligned, or why there is nothing yet.
// With compact it is the total only.
func (m *Model) usageRows(compact bool) []string {
	th := m.theme
	var pairs [][2]string
	switch {
	case m.usageErr != nil:
		pairs = [][2]string{{"tokens", "error (" + m.usageErr.Error() + ")"}}
	case m.usage == nil:
		return []string{th.Faint.Render("tokens …")}
	default:
		pairs = cli.UsageRows(*m.usage)
		if compact {
			pairs = pairs[:1]
		}
	}
	w, wide := 0, 0
	for _, r := range pairs {
		w = max(w, ansi.StringWidth(clean(r[0]))+1)
		wide = max(wide, ansi.StringWidth(clean(r[1])))
	}
	if w+2+wide > m.width { // aligned it would cut the numbers: drop the padding
		w = 0
	}
	rows := make([]string, len(pairs))
	for i, r := range pairs {
		rows[i] = th.Faint.Render(pad(clean(r[0])+":", w)) + "  " + th.Text.Render(clean(r[1]))
	}
	return rows
}

// quotaProblems say why a quota is `?` in the header: the refresh failed, or the
// Codex of the Job's peer did not give one.
func (m *Model) quotaProblems(j cli.JobView) []string {
	th := m.theme
	if m.quotaErr != nil {
		return []string{th.Warning.Render("quota ?: " + clean(m.quotaErr.Error()))}
	}
	for _, p := range m.quota {
		if !strings.EqualFold(p.Name, j.Peer) {
			continue
		}
		h, ok := codexQuota(p)
		if !ok {
			continue
		}
		if _, usable := h.Headline(m.now()); usable || h.Status == cli.QuotaUnsupported {
			continue
		}
		if h.Status == cli.QuotaOK { // it answered, but with no window to read
			return []string{th.Warning.Render("quota ?: codex has not reported any window yet")}
		}
		return []string{th.Warning.Render(clean(fmt.Sprintf("quota ? (%s): %s", h.Status, h.Reason)))}
	}
	return nil
}

func (m *Model) footer() string {
	th := m.theme
	if m.typing {
		return th.Accent.Render("send› ") + th.Text.Render(string(m.input)) + th.Faint.Render("▏  enter sends · esc cancels")
	}
	keys := [][2]string{{"j/k", "move"}, {"s", "send"}, {"a", "attach"}, {"x", "stop"}, {"u", "resume"}, {"r", "refresh"}, {"q", "quit"}}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = th.Accent.Render(k[0]) + " " + th.Faint.Render(k[1])
	}
	f := strings.Join(parts, th.Faint.Render(" · "))
	if m.status != "" {
		f = th.Text.Render(clean(m.status)) + th.Faint.Render("  |  ") + f
	}
	return f
}

// window is height rows of rows that include the one at cursor.
func window(rows []string, height, cursor int) []string {
	if len(rows) <= height {
		return rows
	}
	start := min(max(cursor-height+1, 0), len(rows)-height)
	return rows[start : start+height]
}

// tail is the last height rows: a terminal's news is at its bottom.
func tail(rows []string, height int) []string {
	return rows[max(len(rows)-max(height, 0), 0):]
}

func pad(s string, w int) string {
	if gap := w - ansi.StringWidth(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// clean is s without escape sequences or control characters: what a peer or an
// agent wrote must not drive our terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}

// cleanScreen is clean for a screen: line breaks stay, tabs become spaces.
func cleanScreen(s string) string {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\t", "    "), "\n")
	for i, l := range lines {
		lines[i] = clean(l)
	}
	return strings.Join(lines, "\n")
}
