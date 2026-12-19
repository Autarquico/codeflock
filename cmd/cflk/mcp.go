package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/mcp"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/support/appfirewall"
)

// newMCPCommand is `cflk mcp`: the server a model talks to over stdio, and the
// commands that register it in Claude Code or Codex.
func newMCPCommand(jobs cli.Jobs) *cobra.Command {
	root := &cobra.Command{Use: "mcp", Short: "Use Code Flock from Claude Code or Codex through MCP"}

	var profile, addr string
	var anyAddress bool
	serve := &cobra.Command{
		Use:   "serve [--profile read|write] [--http addr [--any-address]]",
		Short: "Serve the peer network to a model over MCP, on stdio or over HTTP",
		Long: "Serve the Jobs of the peer network over the Model Context Protocol on stdin and stdout or,\n" +
			"with --http, over HTTP to the clients that bear the token of `cflk mcp token`.\n" +
			"The profile limits what the model is offered; over stdio it is a local restriction, not a security boundary.\n" +
			"Over HTTP the profile is read unless told, and there is no jobs_attach.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
				return domain.NewError(domain.CodeInvalidRequest, "cflk mcp serve speaks JSON-RPC: --json does not apply", nil)
			}
			overHTTP := cmd.Flags().Changed("http")
			if overHTTP && addr == "" {
				return domain.NewError(domain.CodeInvalidRequest, "--http needs the address to listen on, such as "+mcp.DefaultAddr, nil)
			}
			if !overHTTP && anyAddress {
				return domain.NewError(domain.CodeInvalidRequest, "--any-address is for --http", nil)
			}
			if overHTTP && !cmd.Flags().Changed("profile") {
				profile = string(mcp.Read)
			}
			p, err := mcp.ParseProfile(profile)
			if err != nil {
				return err
			}
			cmd.SilenceUsage = true
			useLoginPath(cmd.Context()) // a client started from the desktop has a thinner PATH than the terminal's
			if !overHTTP {
				fmt.Fprintf(cmd.ErrOrStderr(), "cflk mcp: serving profile %s\n", p)
				return mcp.Serve(cmd.Context(), mcp.NewServer(mcp.Stdio, p, jobs, cmd.ErrOrStderr()), cmd.InOrStdin(), cmd.OutOrStdout())
			}
			token, err := mcpToken()
			if err != nil {
				return err
			}
			if err := token.Ensure(); err != nil {
				return err
			}
			warnFirewall(cmd)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			handler := mcp.Handler(mcp.NewRemoteServer(p, jobs, cmd.ErrOrStderr()), token)
			return mcp.ServeHTTP(ctx, addr, anyAddress, handler, func(a net.Addr) {
				fmt.Fprintf(cmd.ErrOrStderr(), "cflk mcp: serving profile %s on http://%s/ (token in %s)\n", p, a, token.Path)
			})
		},
	}
	serve.Flags().StringVar(&profile, "profile", string(mcp.Write), "what the model may do: read or write (read over --http)")
	serve.Flags().StringVar(&addr, "http", "", "serve over HTTP on this address instead of stdio, such as "+mcp.DefaultAddr)
	serve.Flags().BoolVar(&anyAddress, "any-address", false, "with --http, listen on an address outside loopback and the tailnet")

	var rotate bool
	token := &cobra.Command{
		Use:   "token [--rotate]",
		Short: "Where the token of `cflk mcp serve --http` is; --rotate replaces it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, err := mcpToken()
			if err != nil {
				return err
			}
			if rotate {
				err = t.Rotate()
			} else {
				err = t.Ensure()
			}
			if err != nil {
				return err
			}
			if rotate {
				fmt.Fprintf(cmd.OutOrStdout(), "rotated: clients with the old token are refused from now on\n")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "token in %s; a client reads it from %s\n", t.Path, mcp.TokenEnv)
			return nil
		},
	}
	token.Flags().BoolVar(&rotate, "rotate", false, "replace the token")

	root.AddCommand(serve, token, newMCPInstallCommand(), newMCPUninstallCommand())
	return root
}

// mcpToken is the token of the HTTP server, next to the config file of cflk.
func mcpToken() (mcp.Token, error) {
	config, err := discovery.DefaultConfigPath()
	if err != nil {
		return mcp.Token{}, err
	}
	return mcp.Token{Path: filepath.Join(filepath.Dir(config), "mcp-token")}, nil
}

// warnFirewall says on stderr that the macOS firewall would turn away the
// clients of `serve --http`, and the command that lets them in.
func warnFirewall(cmd *cobra.Command) {
	exe, err := appfirewall.Executable()
	if err != nil || !appfirewall.Blocks(cmd.Context(), runtime.GOOS, nil, nil, exe) {
		return
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "cflk mcp: the macOS firewall is on and does not allow incoming connections to %s, or its rule is of an earlier binary; clients will get no reply. Run: %s\n", exe, appfirewall.Fix(exe))
}
