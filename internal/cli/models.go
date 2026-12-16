package cli

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/providers/status"
	"github.com/Autarquico/codeflock/internal/providers/usage"
)

// modelsStatus reads the status of the providers; Options.ModelsStatus
// replaces it, nil reads the public status pages.
func modelsStatus(ctx context.Context, opts Options) status.Report {
	if opts.ModelsStatus != nil {
		return opts.ModelsStatus(ctx)
	}
	return status.NewClient().Fetch(ctx)
}

// modelsUsage reads the usage of the organization at each provider;
// Options.ModelsUsage replaces it, nil reads it with the admin keys of the
// environment.
func modelsUsage(ctx context.Context, opts Options, since time.Duration) usage.Report {
	if opts.ModelsUsage != nil {
		return opts.ModelsUsage(ctx, since)
	}
	return usage.NewClient().Fetch(ctx, since)
}

// modelsView is what `cflk models --json` prints: the two sources apart.
type modelsView struct {
	Status status.Report `json:"status"`
	Usage  usage.Report  `json:"usage"`
}

const defaultSince = "7d"

var sinceRe = regexp.MustCompile(`^([0-9]{1,4})([hd])$`)

// parseSince reads 24h or 7d. No more than usage.MaxSince: Anthropic answers
// 31 days at most per request, and the range is not split.
func parseSince(s string) (time.Duration, error) {
	m := sinceRe.FindStringSubmatch(s)
	if m == nil {
		return 0, domain.NewError(domain.CodeInvalidRequest, "--since is a number of hours or days, like 24h or 7d", nil)
	}
	n, _ := strconv.Atoi(m[1])
	unit := time.Hour
	if m[2] == "d" {
		unit = 24 * time.Hour
	}
	d := time.Duration(n) * unit
	switch {
	case d <= 0:
		return 0, domain.NewError(domain.CodeInvalidRequest, "--since must be more than zero", nil)
	case d > usage.MaxSince:
		return 0, domain.NewError(domain.CodeInvalidRequest, "--since is at most 31d, the range Anthropic answers in one request", nil)
	}
	return d, nil
}

func newModelsCmd(opts Options) *cobra.Command {
	models := &cobra.Command{
		Use:   "models [--since 7d]",
		Short: "What the model providers report: their status and what your organization used",
		Long: "Shows the status of Anthropic and OpenAI as `cflk models status` does and, apart, the usage of your organization " +
			"that each provider reports for --since (24h, 7d; at most 31d): tokens per model and cost. " +
			"The usage needs an admin key in the environment (" + usage.AnthropicKeyEnv + ", " + usage.OpenAIKeyEnv + "); " +
			"the keys are never stored, sent to peers or passed to agents, and a provider without its key is unsupported, not zero. " +
			"Anthropic reports the cost per model; OpenAI only the total. These tokens are the organization's, not those of your Jobs. " +
			"Every source has 5 seconds. It fails (exit 8) only if no provider's status could be read.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			raw, _ := cmd.Flags().GetString("since")
			since, err := parseSince(raw)
			if err != nil {
				return err
			}
			var urep usage.Report
			done := make(chan struct{})
			go func() {
				defer close(done)
				urep = modelsUsage(cmd.Context(), opts, since)
			}()
			srep := modelsStatus(cmd.Context(), opts)
			<-done
			view := modelsView{Status: srep, Usage: urep}
			return finishModels(cmd, srep, view, func(w io.Writer) error {
				if err := printModelsStatus(w, srep); err != nil {
					return err
				}
				return printModelsUsage(w, urep)
			})
		},
	}
	models.Flags().String("since", defaultSince, "the range of the usage, ending now: 24h, 7d (at most 31d)")
	models.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Status of Anthropic and OpenAI from their public status pages",
		Long: "Reads the public status page of each provider, in parallel and without credentials, " +
			"and shows operational, degraded, outage or unknown, with the open incidents and the components that are not operational. " +
			"A page that does not answer in 5 seconds is unknown, with the reason. " +
			"It fails (exit 8) only if no provider could be read.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep := modelsStatus(cmd.Context(), opts)
			return finishModels(cmd, rep, rep, func(w io.Writer) error { return printModelsStatus(w, rep) })
		},
	})
	return models
}

// finishModels prints result, and fails only if no provider status was read;
// even then, with --json, the error carries the whole result: a source that
// failed hides no other.
func finishModels(cmd *cobra.Command, rep status.Report, result any, human func(io.Writer) error) error {
	if rep.AnyRead() {
		return emit(cmd, result, human)
	}
	failure := domain.NewError(domain.CodeProviderUsageUnavailable, "no provider status could be read", nil)
	if asJSON, _ := cmd.Flags().GetBool(flagJSON); asJSON {
		failure.Details = map[string]any{"result": result}
		return failure
	}
	if err := human(cmd.OutOrStdout()); err != nil {
		return err
	}
	return failure
}

func printModelsStatus(w io.Writer, rep status.Report) error {
	var b strings.Builder
	for _, p := range rep.Providers {
		fmt.Fprintf(&b, "%s: %s", printable(p.Name), printable(string(p.Status)))
		if p.Reason != "" {
			fmt.Fprintf(&b, " (%s)", printable(p.Reason))
		}
		b.WriteByte('\n')
		for _, i := range p.Incidents {
			fmt.Fprintf(&b, "  incident: %s [%s]", printable(i.Title), printable(i.Status))
			if i.Link != "" {
				fmt.Fprintf(&b, " %s", printable(i.Link))
			}
			b.WriteByte('\n')
		}
		for _, c := range p.Components {
			fmt.Fprintf(&b, "  component: %s [%s]\n", printable(c.Name), printable(c.Status))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func printModelsUsage(w io.Writer, rep usage.Report) error {
	var b strings.Builder
	fmt.Fprintf(&b, "\norganization usage, %s to %s (what each provider reports; not the tokens of your Jobs)\n",
		rep.From.Format(time.RFC3339), rep.To.Format(time.RFC3339))
	for _, p := range rep.Providers {
		fmt.Fprintf(&b, "%s: %s", printable(p.Name), printable(string(p.State)))
		if p.State != usage.OK {
			fmt.Fprintf(&b, " (%s)\n", printable(p.Reason))
			continue
		}
		b.WriteByte('\n')
		if len(p.Models) == 0 {
			b.WriteString("  no usage in the range\n")
		}
		for _, m := range p.Models {
			fmt.Fprintf(&b, "  %s: input %d, output %d, cache read %d, cache write %d", printable(m.Name), m.Input, m.Output, m.CacheRead, m.CacheWrite)
			if m.CostUSD != "" {
				fmt.Fprintf(&b, ", cost $%s", printable(m.CostUSD))
			}
			b.WriteByte('\n')
		}
		if p.TotalCostUSD != "" {
			fmt.Fprintf(&b, "  total cost: $%s\n", printable(p.TotalCostUSD))
		}
		if p.RefreshedAt != "" {
			fmt.Fprintf(&b, "  data refreshed at %s: later data is missing or partial\n", printable(p.RefreshedAt))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
