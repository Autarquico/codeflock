package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/providers/status"
)

// modelsStatus reads the status of the providers; Options.ModelsStatus
// replaces it, nil reads the public status pages.
func modelsStatus(ctx context.Context, opts Options) status.Report {
	if opts.ModelsStatus != nil {
		return opts.ModelsStatus(ctx)
	}
	return status.NewClient().Fetch(ctx)
}

func newModelsCmd(opts Options) *cobra.Command {
	models := &cobra.Command{Use: "models", Short: "What the model providers report"}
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
			if rep.AnyRead() {
				return emit(cmd, rep, func(w io.Writer) error { return printModelsStatus(w, rep) })
			}
			failure := domain.NewError(domain.CodeProviderUsageUnavailable, "no provider status could be read", nil)
			if asJSON, _ := cmd.Flags().GetBool(flagJSON); asJSON {
				failure.Details = map[string]any{"providers": rep.Providers}
				return failure
			}
			if err := printModelsStatus(cmd.OutOrStdout(), rep); err != nil {
				return err
			}
			return failure
		},
	})
	return models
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
