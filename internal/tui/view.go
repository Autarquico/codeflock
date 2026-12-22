package tui

import (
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

// render fills the terminal exactly: the footer stays at its bottom.
func (m *Model) render() string {
	th := m.theme
	rule := th.Rule.Render(strings.Repeat("─", max(m.width, 1)))

	listRows := m.listRows()

	// header + rule + [quota + rule] + list + rule + detail + footer
	body := max(m.height-4, 2)
	quota := m.quotaPanel(body)
	listMax := max(body/2, 1)
	if len(quota) > 0 {
		body -= len(quota) + 1
		listMax = min(max(body/2, 1), body-detailReserve)
	}
	listH := min(len(listRows), listMax)
	// The total of the usage keeps its row under the title and over the screen:
	// the list gives way to it.
	if m.usage != nil || m.usageErr != nil {
		need := usageHeadRows + min(minScreenRows, len(m.screenRows()))
		listH = max(min(listH, body-need), 1)
	}
	detailH := max(body-listH, 1)
	head, screen := m.detail(detailH)

	lines := []string{m.header(len(quota) == 0), rule}
	if len(quota) > 0 {
		lines = append(append(lines, quota...), rule)
	}
	lines = append(lines, window(listRows, listH, m.cursorRow())...)
	lines = append(lines, rule)
	head = head[:max(min(len(head), detailH-min(minScreenRows, len(screen))), 0)]
	detail := append(head, tail(screen, detailH-len(head))...)
	lines = append(lines, detail...)
	lines = append(lines, make([]string, max(detailH-len(detail), 0))...)
	lines = append(lines, m.footer())
	lines = lines[:min(len(lines), max(m.height, 0))]
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, m.width, "…")
	}
	return strings.Join(lines, "\n")
}

// header is the counts of the fleet and, when there is no panel to hold it, the
// quota.
func (m *Model) header(withQuota bool) string {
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
	if !withQuota {
		return h
	}
	return fitQuota(h, m.headerQuota(), m.width)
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

// usageHeadRows are the title and the total of the usage.
const usageHeadRows = 2

// screenRows are the lines of the screen of the selected Job.
func (m *Model) screenRows() []string {
	var rows []string
	for l := range strings.SplitSeq(strings.TrimRight(cleanScreen(m.screen), "\n"), "\n") {
		rows = append(rows, m.theme.Text.Render(l))
	}
	return rows
}

// detail is the detail of the selected Job in two parts: the head (title,
// problems, tokens, why a quota is `?`), which gives way to leave the screen
// minScreenRows, and the screen, of which only the last rows that fit are shown.
// When the head does not fit, the tokens table collapses to its total.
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
	screen = m.screenRows()
	budget := height - min(minScreenRows, len(screen))
	rest := m.quotaProblems(j)
	full := append(slices.Clone(head), append(m.usageRows(false), rest...)...)
	if len(full) <= budget {
		return full, screen
	}
	return append(head, append(m.usageRows(true), rest...)...), screen
}

// harnessQuota is the quota a peer says for a harness; false when the peer did
// not answer or does not have it.
func harnessQuota(p cli.PeerView, harness string) (cli.HarnessQuota, bool) {
	if p.Quota == nil {
		return cli.HarnessQuota{}, false
	}
	for _, h := range p.Quota.Harnesses {
		if h.Harness == harness {
			return h, true
		}
	}
	return cli.HarnessQuota{}, false
}

// quotaProblems say why the quota of the selected Job is `?`: the refresh
// failed, or its peer did not give one for its harness.
func (m *Model) quotaProblems(j cli.JobView) []string {
	th := m.theme
	if m.quotaErr != nil {
		return []string{th.Warning.Render("quota ?: " + clean(m.quotaErr.Error()))}
	}
	for _, p := range m.quota {
		if !strings.EqualFold(p.Name, j.Peer) {
			continue
		}
		h, ok := harnessQuota(p, j.Harness)
		if !ok {
			continue
		}
		if h.Status == cli.QuotaUnsupported || h.Status == cli.QuotaOK && len(h.ShownWindows(m.now())) > 0 {
			continue
		}
		if h.Status == cli.QuotaOK { // it answered, but with no window to read
			return []string{th.Warning.Render(clean("quota ?: " + h.Harness + ": sin ventanas abiertas"))}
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
