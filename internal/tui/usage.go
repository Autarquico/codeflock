package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/Autarquico/codeflock/internal/cli"
)

// usageRows is what the detail says of the tokens of the selected Job: a table
// by model or, with compact or when the table is wider than the terminal, the
// total as `cflk show` prints it. While there is no usage, why.
func (m *Model) usageRows(compact bool) []string {
	th := m.theme
	var value string
	switch {
	case m.usageErr != nil:
		value = "error (" + m.usageErr.Error() + ")"
	case m.usage == nil:
		return []string{th.Faint.Render("tokens …")}
	default:
		if !compact && m.usage.Status == cli.UsageOK {
			if table := m.usageTable(m.usage.Models); table != nil {
				return table
			}
		}
		value = cli.UsageRows(*m.usage)[0][1]
	}
	return []string{th.Faint.Render("tokens:") + "  " + th.Text.Render(clean(value))}
}

// usageTable is a row per model and the total one. The bar of a model is its
// share of the known tokens of all; there are none when there are no tokens.
// Nil when it does not fit the width.
func (m *Model) usageTable(models []cli.ModelUsage) []string {
	th := m.theme
	total := cli.SumTokens(models)
	names := []string{"tokens"}
	cells := [][]string{{"input", "output", "cache read", "cache write"}}
	for _, u := range models {
		names = append(names, clean(u.Model))
		cells = append(cells, figures(u.Tokens))
	}
	names = append(names, "total")
	cells = append(cells, figures(total))

	nameWidth := 0
	widths := make([]int, len(cells[0]))
	for i, row := range cells {
		nameWidth = max(nameWidth, ansi.StringWidth(names[i]))
		for c, cell := range row {
			widths[c] = max(widths[c], len(cell))
		}
	}
	width := nameWidth
	for _, w := range widths {
		width += len(gap) + w
	}
	all := known(total)
	need := width
	if all > 0 {
		need += len(gap) + minBar
	}
	if need > m.width {
		return nil
	}

	rows := make([]string, len(cells))
	for i, row := range cells {
		figure := th.Text
		if i == 0 {
			figure = th.Faint
		}
		var line strings.Builder
		line.WriteString(th.Faint.Render(pad(names[i], nameWidth)))
		for c, cell := range row {
			line.WriteString(gap + figure.Render(fmt.Sprintf("%*s", widths[c], cell)))
		}
		if isModel := i > 0 && i <= len(models); isModel && all > 0 {
			share := float64(known(models[i-1].Tokens)) * 100 / float64(all)
			line.WriteString(gap + th.Text.Render(bar(share, min(maxBar, m.width-width-len(gap)))))
		}
		rows[i] = line.String()
	}
	return rows
}

// counts are the figures of t in the order of the columns.
func counts(t cli.Tokens) []*int64 {
	return []*int64{t.Input, t.Output, t.CacheRead, t.CacheWrite}
}

// figures are the counts of t as `cflk show` writes them; "-" is a figure the
// harness did not give.
func figures(t cli.Tokens) []string {
	var out []string
	for _, n := range counts(t) {
		if n == nil {
			out = append(out, "-")
		} else {
			out = append(out, strconv.FormatInt(*n, 10))
		}
	}
	return out
}

// known is the sum of the figures of t that are there.
func known(t cli.Tokens) int64 {
	var sum int64
	for _, n := range counts(t) {
		if n != nil {
			sum += *n
		}
	}
	return sum
}
