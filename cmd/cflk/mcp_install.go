package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
}

var (
	claudeClient = mcpClient{
		name: "claude", skillsDir: filepath.Join(".claude", "skills"), scoped: true,
		hint:   "install Claude Code (https://docs.claude.com/en/docs/claude-code) and run this again",
		skills: skills.Claude,
	}
	codexClient = mcpClient{
		name: "codex", skillsDir: filepath.Join(".agents", "skills"),
		hint:   "install Codex (npm install -g @openai/codex) and run this again",
		skills: skills.Codex,
	}
)

// mcpInstall is what install and uninstall ask of a tool; fields are what --json prints.
type mcpInstall struct {
	Tool     string     `json:"tool"`
	Scope    string     `json:"scope"`
	Profile  string     `json:"profile,omitempty"`
	Binary   string     `json:"binary,omitempty"`
	DryRun   bool       `json:"dry_run"`
	Commands [][]string `json:"commands"` // what ran, or in a dry run what would run first
	// Fallback is what a dry run of install would run, before add, only if a
	// registration of ours that it can write again exists: remove it.
	Fallback [][]string   `json:"fallback,omitempty"`
	Skills   []skillState `json:"skills"`
	Note     string       `json:"note,omitempty"`
}

type skillState struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"` // written, current, removed, kept or absent
}

// execCommand runs a program and returns its combined output; tests replace it.
type execCommand func(ctx context.Context, name string, args ...string) ([]byte, error)

func realExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // the CLI of the tool the user chose, with arguments built here
}

type mcpFlags struct {
	claude, codex  bool
	scope, profile string
	dryRun         bool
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
		Use:   "install --claude|--codex [--scope user|project] [--profile read|write] [--dry-run]",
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
			p, err := mcp.ParseProfile(f.profile)
			if err != nil {
				return err
			}
			res, err := installMCP(cmd.Context(), realExec, c, f.scope, p, f.dryRun)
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
		Use:   "uninstall --claude|--codex [--scope user|project] [--dry-run]",
		Short: "Remove the registration of `cflk mcp serve` and the skills of cflk",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := f.client()
			if err != nil {
				return err
			}
			res, err := uninstallMCP(cmd.Context(), realExec, c, f.scope, f.dryRun)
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

func (c mcpClient) addArgs(scope, command string, args ...string) []string {
	argv := []string{c.name, "mcp", "add"}
	if c.scoped {
		argv = append(argv, "--scope", scope)
	}
	return append(append(argv, mcpServerName, "--", command), args...)
}

func (c mcpClient) getArgs() []string { return []string{c.name, "mcp", "get", mcpServerName} }

// registration is the command and arguments of the server called cflk, as
// `mcp get` of Claude Code (Command: / Args:) and of Codex (command: / args:)
// print them; ok is false when the output has no command.
func registration(out []byte) (command string, args []string, ok bool) {
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		value = strings.TrimSpace(value)
		switch strings.ToLower(key) {
		case "command":
			command = value
		case "args":
			if value != "-" {
				args = strings.Fields(value)
			}
		}
	}
	return command, args, command != ""
}

// ours says whether a registration is `<this binary or a cflk> mcp serve ...`,
// the one install writes. Anything else called cflk is the user's.
func ours(command string, args []string) bool {
	self, _ := os.Executable()
	isBinary := command == self || filepath.Base(command) == "cflk"
	return isBinary && len(args) >= 2 && args[0] == "mcp" && args[1] == "serve"
}

// legacyProfiles are the profiles that cflk 0.4 registered besides read; its
// `mcp serve --profile execute|modify` is the same command with other names.
var legacyProfiles = []string{"execute", "modify"}

// replaceable says whether the output of `mcp get` is a registration that
// install may replace because it can write it again as it was: ours, with
// exactly the arguments `mcp serve --profile <profile>` (a profile of this
// version or of 0.4) and no environment.
func replaceable(out []byte) bool {
	command, args, found := registration(out)
	if !found || !ours(command, args) || len(args) != 4 || args[2] != "--profile" {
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
		out[i] = skillState{Name: name, Path: filepath.Join(base, c.skillsDir, name, "SKILL.md")}
	}
	return out, nil
}

// installMCP registers the server and writes the skills. The CLI of the tool is
// looked up before anything is written. The registration is read before it is
// touched, so that one that is not ours, or that has settings cflk cannot write
// again, is never replaced.
func installMCP(ctx context.Context, run execCommand, c mcpClient, scope string, p mcp.Profile, dryRun bool) (mcpInstall, error) {
	res := mcpInstall{Tool: c.name, Scope: scope, Profile: string(p), DryRun: dryRun, Commands: [][]string{}}
	bin, err := os.Executable()
	if err != nil {
		return res, err
	}
	res.Binary = bin
	if res.Skills, err = c.skillPaths(ctx, scope); err != nil {
		return res, err
	}
	if _, err := exec.LookPath(c.name); err != nil && !dryRun {
		return res, domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s is not in PATH: %s", c.name, c.hint), nil)
	}
	// Every skill is read before anything is touched: one that cflk did not
	// write stops the whole install, so nothing is left half done.
	want := make([][]byte, len(res.Skills))
	for i := range res.Skills {
		s := &res.Skills[i]
		if want[i], err = skills.Render(s.Name, buildinfo.Get().Version); err != nil {
			return res, err
		}
		have, linked, err := readSkill(s.Path)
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
	add := c.addArgs(scope, bin, "mcp", "serve", "--profile", string(p))
	if c.managesServer(scope) {
		if dryRun {
			res.Commands = append(res.Commands, c.getArgs(), add)
			res.Fallback = [][]string{c.removeArgs(scope)}
		}
	} else {
		res.Note = codexProjectNote
	}
	if dryRun {
		return res, nil
	}
	if c.managesServer(scope) {
		if err := register(ctx, &res, run, c, scope, add); err != nil {
			return res, err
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
	return res, nil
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
		if command, args, _ := registration(current); !ours(command, args) {
			// Not ours: removing it is the user's call, so no command to do it.
			return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s uses a server called %s from the %s scope that is not cflk's (%s), and it hides one in %s: "+
				"nothing was changed; rename or remove it yourself if you want cflk's", c.name, mcpServerName, effective,
				strings.TrimSpace(command+" "+strings.Join(args, " ")), scope), nil)
		}
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("the server called %s that %s uses comes from the %s scope, not from %s: "+
			"nothing was changed; run `%s` and then this again", mcpServerName, c.name, effective, scope,
			strings.Join(c.removeArgs(effective), " ")), nil)
	case !replaceable(current):
		command, args, _ := registration(current)
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s already has a server called %s that cflk cannot replace without losing settings (%s): "+
			"nothing was changed; run `%s` and then this again", c.name, mcpServerName, strings.TrimSpace(command+" "+strings.Join(args, " ")),
			strings.Join(c.removeArgs(scope), " ")), nil)
	}
	command, args, _ := registration(current)
	if out, err := do(ctx, c.removeArgs(scope)); err != nil {
		return fmt.Errorf("could not replace the registration of %s: %w", mcpServerName, failed(c.removeArgs(scope), out, err))
	}
	out, err := do(ctx, add)
	if err == nil {
		return nil
	}
	previous := c.addArgs(scope, command, args...)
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
func uninstallMCP(ctx context.Context, run execCommand, c mcpClient, scope string, dryRun bool) (mcpInstall, error) {
	res := mcpInstall{Tool: c.name, Scope: scope, DryRun: dryRun, Commands: [][]string{}}
	var err error
	if res.Skills, err = c.skillPaths(ctx, scope); err != nil {
		return res, err
	}
	for i := range res.Skills {
		s := &res.Skills[i]
		have, linked, err := readSkill(s.Path)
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
		if err := removeServer(ctx, &res, run, c, scope); err != nil {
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
		_ = os.Remove(filepath.Dir(s.Path)) // only when it is empty
	}
	return res, errors.Join(errs...)
}

// removeServer removes the registration if it is ours; none registered is done.
func removeServer(ctx context.Context, res *mcpInstall, run execCommand, c mcpClient, scope string) error {
	if _, err := exec.LookPath(c.name); err != nil {
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s is not in PATH, so its registration of %s was not removed: %s", c.name, mcpServerName, c.hint), nil)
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
	if command, args, found := registration(current); !found || !ours(command, args) {
		return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%s has a server called %s that cflk did not register (%s): "+
			"it was left as it is", c.name, mcpServerName, strings.TrimSpace(command+" "+strings.Join(args, " "))), nil)
	}
	if out, err := do(c.removeArgs(scope)); err != nil {
		return fmt.Errorf("%s: %w: %s", strings.Join(c.removeArgs(scope)[:3], " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// readSkill is the content of a SKILL.md, nil when there is none.
// readSkill is the SKILL.md at path, nil if there is none. linked says that it,
// or the directory of the skill, is a symlink: cflk writes neither, so what is
// there is someone else's, and writing or removing through it would land
// elsewhere.
func readSkill(path string) (content []byte, linked bool, err error) {
	for _, p := range []string{filepath.Dir(path), path} {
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
	if res.Note != "" {
		_, err := fmt.Fprintf(w, "  note: %s\n", res.Note)
		return err
	}
	return nil
}
