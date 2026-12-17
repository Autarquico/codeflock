package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/buildinfo"
	"github.com/Autarquico/codeflock/internal/cli/skills"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/mcp"
)

const mcpServerName = "cflk"

// mcpClient is what differs between the tools that cflk registers itself in.
type mcpClient struct {
	name      string // the CLI that registers the server
	skillsDir string // relative to the home or to the repo root
	// scoped says whether `mcp add` takes --scope; Codex registers for the user only.
	scoped bool
	hint   string
	skills []string // the skills install writes for this tool
	// timeoutKey says whether the tool cuts a tool call unless its configuration
	// says otherwise (Codex: a minute), so install sets toolTimeoutKey.
	timeoutKey bool
}

// notAnAlias is said when the CLI of a tool is not found: cflk runs the
// program itself, so an alias or a function of the shell does not count.
const notAnAlias = " (an alias or a shell function does not count: cflk runs the program itself)"

var (
	claudeClient = mcpClient{
		name: "claude", skillsDir: filepath.Join(".claude", "skills"), scoped: true,
		hint:   "install Claude Code (https://docs.claude.com/en/docs/claude-code) and run this again",
		skills: skills.Claude,
	}
	codexClient = mcpClient{
		name: "codex", skillsDir: filepath.Join(".agents", "skills"),
		hint:   "install Codex (npm install -g @openai/codex) and run this again",
		skills: skills.Codex, timeoutKey: true,
	}
)

// mcpInstall is what install and uninstall ask of a tool; fields are what --json prints.
type mcpInstall struct {
	Tool     string     `json:"tool"`
	Scope    string     `json:"scope"`
	Profile  string     `json:"profile,omitempty"`
	URL      string     `json:"url,omitempty"`
	Binary   string     `json:"binary,omitempty"`
	DryRun   bool       `json:"dry_run"`
	Commands [][]string `json:"commands"` // what ran, or in a dry run what would run first
	// Fallback is what a dry run of install would run, before add, only if a
	// registration of ours that it can write again exists: remove it.
	Fallback [][]string   `json:"fallback,omitempty"`
	Skills   []skillState `json:"skills"`
	// Settings are what install set in the tool's own configuration besides the
	// registration, as `key = value in file`.
	Settings []string `json:"settings,omitempty"`
	Note     string   `json:"note,omitempty"`
}

type skillState struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"` // written, current, removed, kept or absent
	// guard is the directory under which no part of Path may be a symlink: the
	// repository with --scope project, where .claude and .claude/skills are the
	// repository's; the skills directory with --scope user, where ~/.claude is
	// often a link the user made on purpose.
	guard string
}

// execCommand runs a program and returns its combined output; tests replace it.
type execCommand func(ctx context.Context, name string, args ...string) ([]byte, error)

func realExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // the CLI of the tool the user chose, with arguments built here
}

type mcpFlags struct {
	claude, codex       bool
	scope, profile, url string
	dryRun              bool
}

func (f *mcpFlags) bind(cmd *cobra.Command, withProfile bool) {
	fl := cmd.Flags()
	fl.BoolVar(&f.claude, "claude", false, "Claude Code")
	fl.BoolVar(&f.codex, "codex", false, "Codex")
	fl.StringVar(&f.scope, "scope", "user", "user (this machine) or project (this repository). Codex registers servers for the user only: with project, only the skills go to the repository (the server is not touched)")
	fl.BoolVar(&f.dryRun, "dry-run", false, "print what would be done, and do nothing")
	if withProfile {
		fl.StringVar(&f.profile, "profile", string(mcp.Write), "what the model may do: read or write")
	}
	fl.StringVar(&f.url, "http", "", "the URL of a cflk mcp serve --http (http://peer:7391/) instead of this binary over stdio; the client reads the token from "+mcp.TokenEnv)
}

// checkURL refuses a URL that is not http(s) or that carries credentials.
func (f *mcpFlags) checkURL() error {
	if f.url == "" {
		return nil
	}
	u, err := url.Parse(f.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return invalid("--http must be the http(s) URL of the server, without credentials or query, such as http://peer:7391/")
	}
	return nil
}

func (f *mcpFlags) client() (mcpClient, error) {
	switch {
	case f.claude == f.codex:
		return mcpClient{}, invalid("choose exactly one of --claude and --codex")
	case f.scope != "user" && f.scope != "project":
		return mcpClient{}, invalid("--scope must be user or project, not %q", f.scope)
	case f.claude:
		return claudeClient, nil
	}
	return codexClient, nil
}

func newMCPInstallCommand() *cobra.Command {
	var f mcpFlags
	cmd := &cobra.Command{
		Use:   "install --claude|--codex [--scope user|project] [--profile read|write | --http url] [--dry-run]",
		Short: "Register `cflk mcp serve` in Claude Code or Codex and install the skills of cflk",
		Long: "Registers `cflk mcp serve` with the CLI of the tool (claude mcp add, codex mcp add) and writes the\n" +
			"skills of cflk where the tool reads skills: codeflock for both, and /handto and /workers for Claude Code.\n" +
			"It is idempotent: it replaces a registration of its own and leaves a skill alone when it is already current.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := f.client()
			if err != nil {
				return err
			}
			if err := f.checkURL(); err != nil {
				return err
			}
			if f.url != "" && cmd.Flags().Changed("profile") {
				return invalid("with --http the profile is the server's: pass it to `cflk mcp serve --http`")
			}
			p, err := mcp.ParseProfile(f.profile)
			if err != nil {
				return err
			}
			res, err := installMCP(cmd.Context(), realExec, c, f.scope, p, f.url, f.dryRun)
			if err != nil {
				return err
			}
			return printMCP(cmd, res, "install")
		},
	}
	f.bind(cmd, true)
	return cmd
}

func newMCPUninstallCommand() *cobra.Command {
	var f mcpFlags
	cmd := &cobra.Command{
		Use:   "uninstall --claude|--codex [--scope user|project] [--http url] [--dry-run]",
		Short: "Remove the registration of `cflk mcp serve` and the skills of cflk",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := f.client()
			if err != nil {
				return err
			}
			if err := f.checkURL(); err != nil {
				return err
			}
			res, err := uninstallMCP(cmd.Context(), realExec, c, f.scope, f.url, f.dryRun)
			if err != nil {
				return err
			}
			return printMCP(cmd, res, "uninstall")
		},
	}
	f.bind(cmd, false)
	return cmd
}

func (c mcpClient) removeArgs(scope string) []string {
	args := []string{c.name, "mcp", "remove"}
	if c.scoped {
		args = append(args, "--scope", scope)
	}
	return append(args, mcpServerName)
}

// served is what a registration called cflk runs: a command and its
// arguments, or the URL of an HTTP server.
type served struct {
	command string
	args    []string
	url     string
	// tokenVar says that the token of the HTTP server is read from
	// mcp.TokenEnv, as install writes it; otherBits, that the registration has
	// headers or settings install does not write.
	tokenVar, otherBits bool
}

func (s served) String() string {
	if s.url != "" {
		return s.url
	}
	return strings.TrimSpace(s.command + " " + strings.Join(s.args, " "))
}

// tokenHeader is the header Claude Code sends to an HTTP server of cflk: it
// expands the variable when it connects, so the token is never in its config.
const tokenHeader = "Authorization: Bearer ${" + mcp.TokenEnv + "}"

func (c mcpClient) addArgs(scope string, s served) []string {
	argv := []string{c.name, "mcp", "add"}
	if c.scoped {
		argv = append(argv, "--scope", scope)
	}
	switch {
	case s.url == "":
		return append(append(argv, mcpServerName, "--", s.command), s.args...)
	case c.scoped: // Claude Code
		return append(argv, "--transport", "http", mcpServerName, s.url, "--header", tokenHeader)
	default: // Codex
		return append(argv, mcpServerName, "--url", s.url, "--bearer-token-env-var", mcp.TokenEnv)
	}
}

func (c mcpClient) getArgs() []string { return []string{c.name, "mcp", "get", mcpServerName} }

// registration is what the server called cflk runs, as `mcp get` of Claude
// Code (Command: / Args:, or URL: and Headers:) and of Codex (command: /
// args:, or url: and bearer_token_env_var:) print it; ok is false when the
// output has neither a command nor a URL.
func registration(out []byte) (s served, ok bool) {
	inHeaders := false
	for line := range strings.Lines(string(out)) {
		if !strings.HasPrefix(line, " ") { // the name of the server, and what the CLI says around it (a WARNING on stderr)
			inHeaders = false
			continue
		}
		trimmed := strings.TrimSpace(line)
		key, value, _ := strings.Cut(trimmed, ":")
		value = strings.TrimSpace(value)
		lower := strings.ToLower(key)
		if inHeaders && strings.HasPrefix(line, "    ") { // the lines under Headers:
			if trimmed == tokenHeader {
				s.tokenVar = true
			} else if trimmed != "" {
				s.otherBits = true
			}
			continue
		}
		inHeaders = false
		switch lower {
		case "command":
			s.command = value
		case "args":
			if value != "-" {
				s.args = strings.Fields(value)
			}
		case "url":
			s.url = value
		case "headers":
			inHeaders = true
		case "bearer_token_env_var":
			if value == mcp.TokenEnv {
				s.tokenVar = true
			} else if value != "-" {
				s.otherBits = true
			}
		case "enabled":
			if value != "true" {
				s.otherBits = true // the user turned it off
			}
		default:
			if !describing[lower] && value != "" && value != "-" {
				s.otherBits = true // a setting install does not write: tools, timeouts, other headers
			}
		}
	}
	return s, s.command != "" || s.url != ""
}

// describing are the keys of `mcp get` that describe a registration without
// setting anything in it; any other key with a value is a setting.
var describing = map[string]bool{
	"cflk": true, "scope": true, "status": true, "issue": true, "type": true, "transport": true,
	"remove": true, "to remove this server, run": true, "environment": true, "env": true,
	toolTimeoutKey: true, // what install itself writes in the configuration of Codex; `codex mcp get` does not print the tools
}

// ours says whether a registration is the one install writes:
// `<this binary or a cflk> mcp serve ...`, or an HTTP server whose token comes
// from mcp.TokenEnv. Anything else called cflk is the user's.
func ours(s served) bool {
	if s.url != "" {
		return s.tokenVar
	}
	self, _ := os.Executable()
	isBinary := s.command == self || filepath.Base(s.command) == "cflk"
	return isBinary && len(s.args) >= 2 && s.args[0] == "mcp" && s.args[1] == "serve"
}

// legacyProfiles are the profiles that cflk 0.4 registered besides read; its
// `mcp serve --profile execute|modify` is the same command with other names.
var legacyProfiles = []string{"execute", "modify"}

// replaceable says whether the output of `mcp get` is a registration that
// install may replace because it can write it again as it was: ours, with
// exactly the arguments `mcp serve --profile <profile>` (a profile of this
// version or of 0.4) and no environment.
func replaceable(out []byte) bool {
	s, found := registration(out)
	if found && s.url != "" {
		return ours(s) && !s.otherBits
	}
	args := s.args
	if !found || !ours(s) || len(args) != 4 || args[2] != "--profile" {
		return false
	}
	if _, err := mcp.ParseProfile(args[3]); err != nil && !slices.Contains(legacyProfiles, args[3]) {
		return false
	}
	inEnv := false
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch lower := strings.ToLower(key); {
		case lower == "env" || lower == "environment":
			if v := strings.TrimSpace(value); v != "" && v != "-" {
				return false
			}
			inEnv = true
		case inEnv && strings.Contains(line, "="):
			return false
		case strings.TrimSpace(line) == "":
		default:
			inEnv = false
		}
	}
	return true
}

// notFoundPhrases are how the tools say, in the output of a failed `mcp get`,
// that there is no server of that name. The tools offer no exit code for it, so
// an output that matches none is a failure that is not "nothing registered".
var notFoundPhrases = []string{"no mcp server named", "no mcp server found"}

func notFound(out []byte) bool {
	text := strings.ToLower(string(out))
	return slices.ContainsFunc(notFoundPhrases, func(p string) bool { return strings.Contains(text, p) })
}

// effectiveScope is the scope that `claude mcp get` says the server comes from
// (it prints `Scope: User config (...)`, or Project or Local); empty when the
// output does not say, as Codex's does not.
func effectiveScope(out []byte) string {
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		if strings.EqualFold(key, "scope") {
			word, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(value)), " ")
			return word
		}
	}
	return ""
}

// managesServer says whether the server is registered in this scope: Codex
// has user scope only, so with project scope only its skill is ours to touch.
func (c mcpClient) managesServer(scope string) bool { return c.scoped || scope == "user" }

const codexProjectNote = "Codex registers servers for the user only: the server was left as it is; use --scope user to manage it"

// repoRoot is the top level of the work tree of the current directory; tests replace it.
var repoRoot = func(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", domain.NewError(domain.CodeInvalidRequest, "--scope project needs a git repository: run this inside one", nil)
	}
	top := strings.TrimSpace(string(out))
	if !ownedByUser(top) {
		return "", domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("--scope project would write the skills into %s, which is not yours: run this inside a repository of yours", top), nil)
	}
	return top, nil
}

// ownedByUser says whether the directory belongs to whoever runs cflk, so that
// a git repository above the working directory in someone else's tree (a
// shared /tmp with a .git) does not receive the skills.
func ownedByUser(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// skillPaths is where each skill of the tool goes, in the order of c.skills.
func (c mcpClient) skillPaths(ctx context.Context, scope string) ([]skillState, error) {
	var base string
	var err error
	if scope == "user" {
		base, err = os.UserHomeDir()
	} else {
		base, err = repoRoot(ctx)
	}
	if err != nil {
		return nil, err
	}
	out := make([]skillState, len(c.skills))
	for i, name := range c.skills {
		guard := filepath.Join(base, c.skillsDir)
		if scope == "project" {
			guard = base
		}
		out[i] = skillState{Name: name, Path: filepath.Join(base, c.skillsDir, name, "SKILL.md"), guard: guard}
	}
	return out, nil
}

// installMCP registers the server and writes the skills. The CLI of the tool is
// looked up before anything is written. The registration is read before it is
// touched, so that one that is not ours, or that has settings cflk cannot write
// again, is never replaced.
func installMCP(ctx context.Context, run execCommand, c mcpClient, scope string, p mcp.Profile, serverURL string, dryRun bool) (mcpInstall, error) {
	res := mcpInstall{Tool: c.name, Scope: scope, Profile: string(p), URL: serverURL, DryRun: dryRun, Commands: [][]string{}}
	if serverURL != "" {
		res.Profile = ""
		res.Note = "export " + mcp.TokenEnv + " with the content of the token file of the server (`cflk mcp token` on it says where) where " + c.name + " runs"
	}
	bin, err := os.Executable()
	if err != nil {
		return res, err
	}
	res.Binary = bin
	if res.Skills, err = c.skillPaths(ctx, scope); err != nil {
		return res, err
	}
	if _, err := exec.LookPath(c.name); err != nil && !dryRun {
		return res, domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s is not in PATH%s: %s", c.name, notAnAlias, c.hint), nil)
	}
	// Every skill is read before anything is touched: one that cflk did not
	// write stops the whole install, so nothing is left half done.
	want := make([][]byte, len(res.Skills))
	for i := range res.Skills {
		s := &res.Skills[i]
		if want[i], err = skills.Render(s.Name, buildinfo.Get().Version); err != nil {
			return res, err
		}
		have, linked, err := readSkill(s.guard, s.Path)
		if err != nil {
			return res, err
		}
		if linked || (have != nil && !skills.WrittenByCflk(have)) {
			return res, domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s is a skill that cflk did not write: nothing was changed; move it away and run this again", s.Path), nil)
		}
		s.State = "written"
		if bytes.Equal(have, want[i]) {
			s.State = "current"
		}
	}
	target := served{command: bin, args: []string{"mcp", "serve", "--profile", string(p)}}
	if serverURL != "" {
		target = served{url: serverURL}
	}
	add := c.addArgs(scope, target)
	if c.managesServer(scope) {
		if dryRun {
			res.Commands = append(res.Commands, c.getArgs(), add)
			res.Fallback = [][]string{c.removeArgs(scope)}
		}
	} else {
		note := codexProjectNote
		if res.Note != "" {
			note += ". " + res.Note
		}
		res.Note = note
	}
	var plan codexPlan
	if c.timeoutKey && c.managesServer(scope) {
		plan = planCodex(codexConfig())
		for _, setting := range plan.settings {
			line := fmt.Sprintf("%s = %s in %s", setting.key, setting.value, codexConfig())
			if slices.Contains(plan.kept, setting.key) {
				line += " (kept: its value cannot be read)"
			}
			res.Settings = append(res.Settings, line)
		}
		if len(plan.approved) > 0 {
			res.Settings = append(res.Settings, fmt.Sprintf("%s = %q for %s in %s", approvalKey, approvalDefault, strings.Join(plan.approved, ", "), codexConfig()))
		}
	}
	if dryRun {
		return res, nil
	}
	var timeoutErr error
	if c.managesServer(scope) {
		if err := register(ctx, &res, run, c, scope, add); err != nil {
			return res, err
		}
		if c.timeoutKey {
			if err := setCodexConfig(codexConfig(), plan); err != nil {
				timeoutErr = fmt.Errorf("the server was registered and the skills written, but %s and the approval of the tools that look could not be set, so Codex cuts calls longer than a minute and may refuse to call them: %w; run this again once fixed", toolTimeoutKey, err)
			}
		}
	}
	for i, s := range res.Skills {
		if s.State != "written" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil { //nolint:gosec // a skills directory is read by the tool
			return res, err
		}
		if err := os.WriteFile(s.Path, want[i], 0o644); err != nil { //nolint:gosec // idem
			return res, err
		}
	}
	return res, timeoutErr
}

// register adds the server. A registration called cflk that exists is
// replaced only when it is ours and install can write it again as it was
// (replaceable), and is put back if the new one cannot be added; any other is
// refused before anything is changed. res.Commands records what ran.
func register(ctx context.Context, res *mcpInstall, run execCommand, c mcpClient, scope string, add []string) error {
	do := func(ctx context.Context, argv []string) ([]byte, error) {
		res.Commands = append(res.Commands, argv)
		return run(ctx, argv[0], argv[1:]...)
	}
	failed := func(argv []string, out []byte, err error) error {
		return fmt.Errorf("%s: %w: %s", strings.Join(argv[:3], " "), err, strings.TrimSpace(string(out)))
	}
	current, err := do(ctx, c.getArgs())
	switch {
	case err != nil && !notFound(current):
		return failed(c.getArgs(), current, err)
	case err != nil:
		if out, err := do(ctx, add); err != nil {
			return failed(add, out, err)
		}
		return nil
	case c.scoped && effectiveScope(current) != "" && effectiveScope(current) != scope:
		effective := effectiveScope(current)
		if reg, _ := registration(current); !ours(reg) {
			// Not ours: removing it is the user's call, so no command to do it.
			return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s uses a server called %s from the %s scope that is not cflk's (%s), and it hides one in %s: "+
				"nothing was changed; rename or remove it yourself if you want cflk's", c.name, mcpServerName, effective, reg, scope), nil)
		}
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("the server called %s that %s uses comes from the %s scope, not from %s: "+
			"nothing was changed; run `%s` and then this again", mcpServerName, c.name, effective, scope,
			strings.Join(c.removeArgs(effective), " ")), nil)
	case !replaceable(current):
		reg, _ := registration(current)
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s already has a server called %s that cflk cannot replace without losing settings (%s): "+
			"nothing was changed; run `%s` and then this again", c.name, mcpServerName, reg,
			strings.Join(c.removeArgs(scope), " ")), nil)
	}
	reg, _ := registration(current)
	if out, err := do(ctx, c.removeArgs(scope)); err != nil {
		return fmt.Errorf("could not replace the registration of %s: %w", mcpServerName, failed(c.removeArgs(scope), out, err))
	}
	out, err := do(ctx, add)
	if err == nil {
		return nil
	}
	previous := c.addArgs(scope, reg)
	// Put it back even if the install was cancelled meanwhile.
	if _, restoreErr := do(context.WithoutCancel(ctx), previous); restoreErr != nil {
		return fmt.Errorf("%w (the previous registration could not be put back: `%s`)", failed(add, out, err), strings.Join(previous, " "))
	}
	return fmt.Errorf("%w (the previous registration was put back)", failed(add, out, err))
}

// uninstallMCP removes the registration and each SKILL.md that cflk wrote; one
// that cflk did not write stays. A registration that cannot be removed is an
// error, and the skills go only after the server is gone: a skill that
// outlives its server is harmless, a server that outlives its skill is not.
func uninstallMCP(ctx context.Context, run execCommand, c mcpClient, scope, serverURL string, dryRun bool) (mcpInstall, error) {
	res := mcpInstall{Tool: c.name, Scope: scope, URL: serverURL, DryRun: dryRun, Commands: [][]string{}}
	var err error
	if res.Skills, err = c.skillPaths(ctx, scope); err != nil {
		return res, err
	}
	for i := range res.Skills {
		s := &res.Skills[i]
		have, linked, err := readSkill(s.guard, s.Path)
		if err != nil {
			return res, err
		}
		switch {
		case linked:
			s.State = "kept"
		case have == nil:
			s.State = "absent"
		case !skills.WrittenByCflk(have):
			s.State = "kept"
		default:
			s.State = "removed"
		}
	}
	switch {
	case !c.managesServer(scope):
		res.Note = codexProjectNote
	case dryRun:
		res.Commands = append(res.Commands, c.getArgs(), c.removeArgs(scope))
	default:
		if err := removeServer(ctx, &res, run, c, scope, serverURL); err != nil {
			return res, err
		}
	}
	if dryRun {
		return res, nil
	}
	// One skill that cannot be removed does not keep the others: the server is
	// gone already, and every skill left behind is named in the error.
	var errs []error
	for i, s := range res.Skills {
		if s.State != "removed" {
			continue
		}
		if err := os.Remove(s.Path); err != nil {
			res.Skills[i].State = "kept"
			errs = append(errs, err)
			continue
		}
		removeEmptyDirs(filepath.Dir(s.Path), s.guard)
	}
	return res, errors.Join(errs...)
}

// removeServer removes the registration if it is ours; none registered is done.
// With url, only an HTTP registration of that URL is ours to remove.
func removeServer(ctx context.Context, res *mcpInstall, run execCommand, c mcpClient, scope, url string) error {
	if _, err := exec.LookPath(c.name); err != nil {
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s is not in PATH%s, so its registration of %s was not removed: %s", c.name, notAnAlias, mcpServerName, c.hint), nil)
	}
	do := func(argv []string) ([]byte, error) {
		res.Commands = append(res.Commands, argv)
		return run(ctx, argv[0], argv[1:]...)
	}
	current, err := do(c.getArgs())
	if err != nil {
		if notFound(current) {
			return nil // the tool has no server called cflk
		}
		return fmt.Errorf("%s: %w: %s (the registration of %s may still be there, so the skill was kept)", strings.Join(c.getArgs()[:3], " "), err, strings.TrimSpace(string(current)), mcpServerName)
	}
	if reg, found := registration(current); !found || !ours(reg) || (url != "" && reg.url != url) {
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s has a server called %s that cflk did not register here (%s): "+
			"it was left as it is", c.name, mcpServerName, reg), nil)
	}
	if out, err := do(c.removeArgs(scope)); err != nil {
		return fmt.Errorf("%s: %w: %s", strings.Join(c.removeArgs(scope)[:3], " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// removeEmptyDirs removes dir and each parent of it below guard while they are
// empty: the skill directory, and with --scope project the skills directory and
// its parent (.claude or .agents).
func removeEmptyDirs(dir, guard string) {
	for ; dir != guard && strings.HasPrefix(dir, guard+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil { // not empty, or not ours to remove
			return
		}
	}
}

// readSkill is the SKILL.md at path, nil if there is none. linked says that it,
// or a directory between guard and it, is a symlink: cflk writes none of them, so
// what is there is someone else's, and writing or removing through it would land
// elsewhere.
func readSkill(guard, path string) (content []byte, linked bool, err error) {
	rel, err := filepath.Rel(guard, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, false, fmt.Errorf("%s is not under %s", path, guard)
	}
	p := guard
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, false, nil
		case err != nil:
			return nil, false, err
		case fi.Mode()&fs.ModeSymlink != 0:
			return nil, true, nil
		}
	}
	b, err := os.ReadFile(path) //nolint:gosec // the skill path of the tool the user chose
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return b, false, err
}

func printMCP(cmd *cobra.Command, res mcpInstall, verb string) error {
	out := cmd.OutOrStdout()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		return json.NewEncoder(out).Encode(res)
	}
	return writeMCP(out, res, verb)
}

func writeMCP(w io.Writer, res mcpInstall, verb string) error {
	prefix := ""
	if res.DryRun {
		prefix = "dry run, nothing changed: "
	}
	if _, err := fmt.Fprintf(w, "%s%s for %s (scope %s)\n", prefix, verb, res.Tool, res.Scope); err != nil {
		return err
	}
	for _, argv := range res.Commands {
		if _, err := fmt.Fprintf(w, "  %s\n", strings.Join(argv, " ")); err != nil {
			return err
		}
	}
	for _, s := range res.Skills {
		if _, err := fmt.Fprintf(w, "  skill %s %s: %s\n", s.Name, s.State, s.Path); err != nil {
			return err
		}
	}
	for _, setting := range res.Settings {
		if _, err := fmt.Fprintf(w, "  set %s\n", setting); err != nil {
			return err
		}
	}
	if res.Note != "" {
		_, err := fmt.Fprintf(w, "  note: %s\n", res.Note)
		return err
	}
	return nil
}
