package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/publish"
	"github.com/skarchr/skill-ledger/internal/removal"
	gitsource "github.com/skarchr/skill-ledger/internal/source/git"
	"github.com/spf13/cobra"
)

type LaunchFunc func(context.Context, Runtime) error

type Runtime struct {
	Host       config.Host
	Paths      config.Paths
	ConfigFile string
	Ledger     ledger.Service
	Publisher  publish.Service
	Out        io.Writer
	Err        io.Writer
}

type app struct {
	out        io.Writer
	err        io.Writer
	launch     LaunchFunc
	configPath string
	ledgerPath string
}

type envelope struct {
	SchemaVersion int                 `json:"schema_version"`
	Command       string              `json:"command"`
	Result        any                 `json:"result"`
	Diagnostics   []domain.Diagnostic `json:"diagnostics"`
}

type exitError struct{ code int }

func (e *exitError) Error() string { return "" }

func Run(ctx context.Context, args []string, out, errOut io.Writer, launch LaunchFunc) int {
	a := &app{out: out, err: errOut, launch: launch}
	root := a.root()
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(errOut)
	if err := root.ExecuteContext(ctx); err != nil {
		var exit *exitError
		if errors.As(err, &exit) {
			return exit.code
		}
		var domainErr *domain.Error
		if errors.As(err, &domainErr) {
			if domainErr.Kind == domain.ErrorValidation || domainErr.Kind == domain.ErrorConflict {
				fmt.Fprintln(errOut, domainErr)
				return 2
			}
		}
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

func (a *app) root() *cobra.Command {
	root := &cobra.Command{
		Use:           "skle",
		Short:         "Track and sync portable agent skills",
		Version:       Version(),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			runtime, err := a.runtime()
			if err != nil {
				return err
			}
			if a.launch == nil {
				return cmd.Help()
			}
			return a.launch(cmd.Context(), runtime)
		},
	}
	root.PersistentFlags().StringVar(&a.configPath, "config", "", "host config file (default: XDG config path)")
	root.PersistentFlags().StringVar(&a.ledgerPath, "ledger", "", "override the configured ledger path")
	root.AddCommand(a.statusCommand(), a.checkCommand(), a.planCommand(), a.applyCommand(), a.importCommand(), a.updateCommand(), a.removeCommand(), a.cacheCommand())
	return root
}

func (a *app) cacheCommand() *cobra.Command {
	cache := &cobra.Command{Use: "cache", Short: "Manage locally retained source and backup data"}
	var yes bool
	purge := &cobra.Command{
		Use: "purge", Short: "Delete all Git mirrors and this ledger's overwrite backups",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			runtime, err := a.runtime()
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(a.out, "delete all cached Git repositories (shared across ledgers) and this ledger's overwrite backups; ledger packages and target links are retained"); err != nil {
				return err
			}
			if !yes {
				return domain.NewError(domain.ErrorValidation, "purge cache", "--yes is required", nil)
			}
			if err := runtime.Ledger.PurgeOverwriteBackups(cmd.Context()); err != nil {
				return err
			}
			return runtime.Ledger.Git.Purge(cmd.Context())
		},
	}
	purge.Flags().BoolVar(&yes, "yes", false, "confirm permanent deletion of cached sources and undo backups")
	cache.AddCommand(purge)
	return cache
}

func (a *app) runtime() (Runtime, error) {
	paths, err := config.DefaultPaths()
	if err != nil {
		return Runtime{}, err
	}
	configPath := a.configPath
	if configPath == "" {
		configPath = paths.ConfigFile
	}
	host, err := config.LoadHost(configPath)
	if err != nil {
		return Runtime{}, domain.NewError(domain.ErrorValidation, "load configuration", "invalid host config", err)
	}
	if a.ledgerPath != "" {
		host.LedgerPath = a.ledgerPath
	}
	if host.LedgerPath == "" {
		return Runtime{}, domain.NewError(domain.ErrorValidation, "load configuration", "ledger_path is not configured; use --ledger or create the host config", nil)
	}
	abs, err := filepath.Abs(host.LedgerPath)
	if err != nil {
		return Runtime{}, err
	}
	host.LedgerPath = abs
	gitManager := &gitsource.Manager{CacheDir: paths.CacheDir}
	return Runtime{
		Host: host, Paths: paths, ConfigFile: configPath, Out: a.out, Err: a.err,
		Ledger:    ledger.Service{LedgerPath: abs, StateDir: paths.StateDir, LocalSources: host.LocalSources, Git: gitManager},
		Publisher: publish.Service{LedgerPath: abs, StateDir: paths.StateDir},
	}, nil
}

func (a *app) statusCommand() *cobra.Command {
	var jsonOutput bool
	command := &cobra.Command{Use: "status", Short: "Show local ledger state", Args: cobra.NoArgs}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write versioned JSON")
	command.RunE = func(cmd *cobra.Command, _ []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		statuses, err := runtime.Ledger.Status(cmd.Context())
		if err != nil {
			return err
		}
		return writeStatuses(a.out, "status", statuses, jsonOutput)
	}
	return command
}

func (a *app) checkCommand() *cobra.Command {
	var jsonOutput bool
	command := &cobra.Command{Use: "check", Short: "Check imported skills against their sources", Args: cobra.NoArgs}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write versioned JSON")
	command.RunE = func(cmd *cobra.Command, _ []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		statuses, err := runtime.Ledger.Check(cmd.Context())
		if err != nil {
			return err
		}
		if err := writeStatuses(a.out, "check", statuses, jsonOutput); err != nil {
			return err
		}
		for _, status := range statuses {
			if status.State == domain.StateOutdated || status.State == domain.StateDiverged || status.State == domain.StateConflicted {
				return &exitError{code: 3}
			}
		}
		return nil
	}
	return command
}

func (a *app) planCommand() *cobra.Command {
	var jsonOutput, adopt bool
	command := &cobra.Command{Use: "plan", Short: "Plan sync to configured targets", Args: cobra.NoArgs}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write versioned JSON")
	command.Flags().BoolVar(&adopt, "adopt", false, "adopt exact unmanaged links")
	command.RunE = func(cmd *cobra.Command, _ []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		plan, err := runtime.Publisher.Plan(cmd.Context(), runtime.Host.Targets, publish.Options{AdoptExact: adopt})
		if err != nil {
			return err
		}
		if err := writePlan(a.out, "plan", plan.Plan, jsonOutput); err != nil {
			return err
		}
		if plan.HasErrors() {
			return &exitError{code: 2}
		}
		if plan.HasChanges() {
			return &exitError{code: 3}
		}
		return nil
	}
	return command
}

func (a *app) applyCommand() *cobra.Command {
	var yes, adopt bool
	command := &cobra.Command{Use: "apply", Short: "Apply sync to configured targets", Args: cobra.NoArgs}
	command.Flags().BoolVar(&yes, "yes", false, "confirm the non-interactive mutation")
	command.Flags().BoolVar(&adopt, "adopt", false, "adopt exact unmanaged links")
	command.RunE = func(cmd *cobra.Command, _ []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		plan, err := runtime.Publisher.Plan(cmd.Context(), runtime.Host.Targets, publish.Options{AdoptExact: adopt})
		if err != nil {
			return err
		}
		if err := writePlan(a.out, "apply", plan.Plan, false); err != nil {
			return err
		}
		if !yes {
			return domain.NewError(domain.ErrorValidation, "apply", "--yes is required", nil)
		}
		return runtime.Publisher.Apply(cmd.Context(), plan, true)
	}
	return command
}

func (a *app) importCommand() *cobra.Command {
	var gitURL, ref, refKind, subpath string
	var yes, overwrite bool
	command := &cobra.Command{Use: "import [local paths...]", Short: "Import local or Git skill packages"}
	command.Flags().StringVar(&gitURL, "git", "", "Git repository URL or path")
	command.Flags().StringVar(&ref, "ref", "", "branch, tag, or full commit")
	command.Flags().StringVar(&refKind, "ref-kind", "", "branch, tag, or commit")
	command.Flags().StringVar(&subpath, "subpath", ".", "repository-relative skill path")
	command.Flags().BoolVar(&overwrite, "overwrite-diverged", false, "replace a diverged import after preview")
	command.Flags().BoolVar(&yes, "yes", false, "confirm the non-interactive mutation")
	command.RunE = func(cmd *cobra.Command, args []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		if (gitURL == "") == (len(args) == 0) {
			return domain.NewError(domain.ErrorValidation, "import", "provide local paths or --git, but not both", nil)
		}
		var plan ledger.ImportPlan
		if gitURL != "" {
			kind := domain.RefKind(refKind)
			if ref != "" && kind == "" {
				return domain.NewError(domain.ErrorValidation, "import", "--ref-kind is required with --ref", nil)
			}
			if kind != "" && kind != domain.RefBranch && kind != domain.RefTag && kind != domain.RefCommit {
				return domain.NewError(domain.ErrorValidation, "import", "--ref-kind must be branch, tag, or commit", nil)
			}
			plan, err = runtime.Ledger.PlanGitImport(cmd.Context(), gitsource.Request{URL: gitURL, Ref: ref, RefKind: kind, Subpath: subpath}, ledger.ImportOptions{OverwriteDiverged: overwrite})
		} else {
			plan, err = runtime.Ledger.PlanLocalImport(cmd.Context(), args, ledger.ImportOptions{OverwriteDiverged: overwrite})
		}
		if err != nil {
			return err
		}
		defer plan.Close()
		for _, source := range plan.LocalSources {
			if _, err := fmt.Fprintf(a.out, "add local source %s %s — save to host config\n", source.ID, source.Path); err != nil {
				return err
			}
		}
		if err := writePlan(a.out, "import", plan.Plan, false); err != nil {
			return err
		}
		if !yes {
			return domain.NewError(domain.ErrorValidation, "import", "--yes is required", nil)
		}
		if len(plan.LocalSources) > 0 {
			if _, err := config.AddLocalSources(runtime.ConfigFile, runtime.Host, plan.LocalSources); err != nil {
				return domain.NewError(domain.ErrorValidation, "import", "save local source binding", err)
			}
			plan.LocalSources = nil
		}
		return runtime.Ledger.ApplyImport(cmd.Context(), plan, true)
	}
	return command
}

func (a *app) updateCommand() *cobra.Command {
	var yes, overwrite bool
	command := &cobra.Command{Use: "update [skill names...]", Short: "Update imported skills from their sources"}
	command.Flags().BoolVar(&overwrite, "overwrite-diverged", false, "replace a diverged import after preview")
	command.Flags().BoolVar(&yes, "yes", false, "confirm the non-interactive mutation")
	command.RunE = func(cmd *cobra.Command, args []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		plan, err := runtime.Ledger.PlanUpdates(cmd.Context(), args, ledger.ImportOptions{OverwriteDiverged: overwrite})
		if err != nil {
			return err
		}
		defer plan.Close()
		if err := writePlan(a.out, "update", plan.Plan, false); err != nil {
			return err
		}
		if !yes {
			return domain.NewError(domain.ErrorValidation, "update", "--yes is required", nil)
		}
		return runtime.Ledger.ApplyImport(cmd.Context(), plan, true)
	}
	return command
}

func (a *app) removeCommand() *cobra.Command {
	var yes bool
	command := &cobra.Command{Use: "remove <skill names...>", Short: "Remove skills from the ledger", Args: cobra.MinimumNArgs(1)}
	command.Flags().BoolVar(&yes, "yes", false, "confirm the non-interactive mutation")
	command.RunE = func(cmd *cobra.Command, args []string) error {
		runtime, err := a.runtime()
		if err != nil {
			return err
		}
		service := removal.Service{Ledger: runtime.Ledger, Publisher: runtime.Publisher, Targets: runtime.Host.Targets}
		plan, err := service.Plan(cmd.Context(), args)
		if err != nil {
			return err
		}
		if err := writePlan(a.out, "remove", plan.Plan, false); err != nil {
			return err
		}
		if !yes {
			return domain.NewError(domain.ErrorValidation, "remove", "--yes is required", nil)
		}
		return service.Apply(cmd.Context(), plan, true)
	}
	return command
}

func writeStatuses(out io.Writer, command string, statuses []ledger.SkillStatus, jsonOutput bool) error {
	if jsonOutput {
		diagnostics := make([]domain.Diagnostic, 0)
		for _, status := range statuses {
			diagnostics = append(diagnostics, status.Diagnostics...)
		}
		sortDiagnostics(diagnostics)
		return json.NewEncoder(out).Encode(envelope{SchemaVersion: 1, Command: command, Result: statuses, Diagnostics: diagnostics})
	}
	for _, status := range statuses {
		if _, err := fmt.Fprintf(out, "%s\t%s\n", status.Name, status.State); err != nil {
			return err
		}
		for _, diagnostic := range status.Diagnostics {
			if _, err := fmt.Fprintf(out, "  %s: %s\n", diagnostic.Severity, diagnostic.Message); err != nil {
				return err
			}
		}
	}
	return nil
}

func writePlan(out io.Writer, command string, plan domain.Plan, jsonOutput bool) error {
	if jsonOutput {
		return json.NewEncoder(out).Encode(envelope{SchemaVersion: 1, Command: command, Result: plan, Diagnostics: plan.Diagnostics})
	}
	for _, action := range plan.Actions {
		line := strings.TrimSpace(fmt.Sprintf("%s %s %s", action.Kind, action.Skill, action.Target))
		if action.Detail != "" {
			line += " — " + action.Detail
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	for _, diagnostic := range plan.Diagnostics {
		if _, err := fmt.Fprintf(out, "%s %s: %s\n", diagnostic.Severity, diagnostic.Skill, diagnostic.Message); err != nil {
			return err
		}
	}
	return nil
}

func sortDiagnostics(diagnostics []domain.Diagnostic) {
	sort.Slice(diagnostics, func(i, j int) bool {
		if diagnostics[i].Skill == diagnostics[j].Skill {
			if diagnostics[i].Code == diagnostics[j].Code {
				return diagnostics[i].Message < diagnostics[j].Message
			}
			return diagnostics[i].Code < diagnostics[j].Code
		}
		return diagnostics[i].Skill < diagnostics[j].Skill
	})
}
