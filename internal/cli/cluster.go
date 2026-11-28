package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/apply"
	"piri.dev/piri/pkg/diag"
	"piri.dev/piri/pkg/kube"
	"piri.dev/piri/pkg/release"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/values"
)

// Exit codes of cluster commands (docs/09 "Exit codes").
const (
	ExitChanges = 2
	ExitLocked  = 4
)

func (g *globals) kubeClient() (*kube.Client, error) {
	if g.kube == nil {
		c, err := kube.New(kube.Options{Kubeconfig: g.kubeconfig, Context: g.kubeContext})
		if err != nil {
			return nil, err
		}
		g.kube = c
	}
	return g.kube, nil
}

// namespaceOf returns the -n flag, else the kubeconfig context namespace.
func namespaceOf(c *kube.Client, flag string) string {
	if flag != "" {
		return flag
	}
	return c.Namespace
}

// signalContext is cancelled by SIGINT/SIGTERM, so an interrupted operation
// still records its revision as failed.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// lockedExit maps a held lock to exit code 4.
func lockedExit(err error) error {
	var le *release.LockedError
	if errors.As(err, &le) {
		return &exitError{code: ExitLocked, err: err}
	}
	return err
}

// releaseFlags are the flags of apply and diff.
type releaseFlags struct {
	rf        renderFlags
	namespace string

	timeout          time.Duration
	atomic           bool
	forceConflicts   bool
	adopt            bool
	createNamespace  bool
	noPrune          bool
	replaceImmutable bool
	pruneCRDs        bool
	pruneNamespaces  bool
	cascade          string
	showSecrets      bool
	historyMax       int
	concurrency      int
	lockTTL          time.Duration
}

func (f *releaseFlags) register(fs *pflag.FlagSet, mutating bool) {
	f.rf.registerValues(fs)
	f.rf.registerCommon(fs)
	f.registerOps(fs, mutating)
}

// registerOps registers -n and the apply options (not the values flags).
func (f *releaseFlags) registerOps(fs *pflag.FlagSet, mutating bool) {
	fs.StringVarP(&f.namespace, "namespace", "n", "", "release namespace (default: the kubeconfig context's namespace)")
	fs.BoolVar(&f.forceConflicts, "force-conflicts", false, "take ownership of fields other field managers own")
	fs.BoolVar(&f.adopt, "adopt", false, "take over existing objects that aren't this release's")
	fs.BoolVar(&f.createNamespace, "create-namespace", false, "create the release namespace if it's missing")
	fs.BoolVar(&f.noPrune, "no-prune", false, "don't delete objects that are no longer rendered")
	fs.BoolVar(&f.replaceImmutable, "replace-immutable", false, "delete and recreate objects whose immutable fields change")
	fs.BoolVar(&f.pruneCRDs, "prune-crds", false, "let pruning delete CustomResourceDefinitions")
	fs.BoolVar(&f.pruneNamespaces, "prune-namespaces", false, "let pruning delete Namespaces")
	fs.BoolVar(&f.showSecrets, "show-secrets", false, "show Secret values in diffs")
	fs.IntVar(&f.concurrency, "concurrency", 10, "parallel requests within a wave")
	if mutating {
		fs.DurationVar(&f.timeout, "timeout", 5*time.Minute, "per-phase wait timeout (apply.timeout)")
		fs.BoolVar(&f.atomic, "atomic", false, "roll back automatically on failure")
		fs.StringVar(&f.cascade, "cascade", "background", "deletion propagation when pruning: background or foreground (waits for dependents)")
		fs.IntVar(&f.historyMax, "history-max", 0, "revisions to keep (history.max, default 10)")
		fs.DurationVar(&f.lockTTL, "lock-ttl", release.DefaultLockTTL, "operation lock duration, renewed while running")
		_ = fs.MarkHidden("lock-ttl")
	}
}

// releaseInput is a release described by flags and an optional Release file.
type releaseInput struct {
	name, namespace string
	pkg             string
	file            *release.File
	valuesFiles     []string
	layers          []*values.Values
}

// splitReleaseFile finds a Release file among -f files: docs/09 uses -f for
// both values files and `piri apply -f release.yaml`, so a file whose
// kind is Release is the Release file and the rest are values files.
func splitReleaseFile(files []string) (*release.File, []string, error) {
	var rf *release.File
	var rest []string
	for _, f := range files {
		if f != "-" && isReleaseFile(f) {
			if rf != nil {
				return nil, nil, fmt.Errorf("-f %s: only one Release file can be given (already have %s)", f, rf.Path)
			}
			r, err := release.LoadFile(f)
			if err != nil {
				return nil, nil, err
			}
			rf = r
			continue
		}
		rest = append(rest, f)
	}
	return rf, rest, nil
}

func isReleaseFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var head struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
	}
	if yaml.Unmarshal(data, &head) != nil {
		return false
	}
	return head.Kind == "Release" && strings.HasPrefix(head.APIVersion, "piri.dev/")
}

func (f *releaseFlags) input(c *kube.Client, args []string) (*releaseInput, error) {
	rf, valuesFiles, err := splitReleaseFile(f.rf.valuesFiles)
	if err != nil {
		return nil, err
	}
	in := &releaseInput{file: rf}
	switch {
	case rf != nil && len(args) > 0:
		return nil, fmt.Errorf("give either <release> <package> or -f <release file>, not both")
	case rf != nil:
		in.name, in.pkg = rf.Metadata.Name, rf.Resolve(rf.Spec.Package)
		in.namespace = rf.Metadata.Namespace
		for _, v := range rf.Spec.ValuesFiles {
			in.valuesFiles = append(in.valuesFiles, rf.Resolve(v))
		}
		layer, err := rf.ValuesLayer()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rf.Path, err)
		}
		if layer != nil {
			in.layers = append(in.layers, layer)
		}
	case len(args) == 2:
		in.name, in.pkg = args[0], args[1]
	default:
		return nil, fmt.Errorf("want <release> <package>, or -f <release file>")
	}
	if err := release.ValidateName(in.name); err != nil {
		return nil, err
	}
	if f.namespace != "" {
		if in.namespace != "" && in.namespace != f.namespace && rf != nil {
			return nil, fmt.Errorf("-n %s conflicts with metadata.namespace %s in %s", f.namespace, in.namespace, rf.Path)
		}
		in.namespace = f.namespace
	}
	if in.namespace == "" {
		in.namespace = c.Namespace
	}
	// Command-line values files come after the file's values (flags win).
	if len(valuesFiles) > 0 {
		for _, v := range valuesFiles {
			l, err := loadValuesArg(v)
			if err != nil {
				return nil, err
			}
			in.layers = append(in.layers, l)
		}
	}
	return in, nil
}

func loadValuesArg(path string) (*values.Values, error) {
	if path == "-" {
		return nil, fmt.Errorf("-f -: values from stdin aren't supported by cluster commands")
	}
	return values.LoadFile(path)
}

// applyConfig is the apply.Config of a release, flags overriding the file.
func (f *releaseFlags) applyConfig(cmd *cobra.Command, c *kube.Client, in *releaseInput) apply.Config {
	cfg := apply.Config{
		Client: c, Release: in.name, Namespace: in.namespace,
		ForceConflicts: f.forceConflicts, Adopt: f.adopt, ReplaceImmutable: f.replaceImmutable,
		CreateNamespace: f.createNamespace, NoPrune: f.noPrune, PruneCRDs: f.pruneCRDs, PruneNamespaces: f.pruneNamespaces,
		CascadeForeground: f.cascade == "foreground", ShowSecrets: f.showSecrets, Concurrency: f.concurrency,
	}
	if rf := in.file; rf != nil {
		a := rf.Spec.Apply
		if a.ForceConflicts != nil && !cmd.Flags().Changed("force-conflicts") {
			cfg.ForceConflicts = *a.ForceConflicts
		}
		if a.Prune != nil && !cmd.Flags().Changed("no-prune") {
			cfg.NoPrune = !*a.Prune
		}
	}
	return cfg
}

// desired renders the release against the cluster's discovered profile.
func (f *releaseFlags) desired(ctx context.Context, g *globals, c *kube.Client, in *releaseInput) (*apply.Desired, *render.Result, error) {
	disc, err := c.DiscoverProfile(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, w := range disc.Warnings {
		fmt.Fprintf(g.err, "warning: %s\n", w)
	}
	prof := disc.Profile
	if len(f.rf.apiVersions) > 0 {
		if prof, err = profileWithAPIs(disc, f.rf.apiVersions); err != nil {
			return nil, nil, err
		}
	}
	req, err := f.rf.request(g, in.pkg)
	if err != nil {
		return nil, nil, err
	}
	if in.file != nil && in.file.Spec.Version != "" && !cmdChangedVersion(f) {
		req.Resolver.Version = in.file.Spec.Version
	}
	req.Context = ctx
	req.ValuesFiles = in.valuesFiles
	req.Layers = in.layers
	req.ReleaseName, req.Namespace = in.name, in.namespace
	req.Profile = prof
	if err := f.releaseRender(&req, in); err != nil {
		return nil, nil, err
	}
	res, err := render.Render(req)
	if err != nil {
		return nil, nil, err
	}
	warn(g, applyWarnings(res.Warnings))
	d, err := apply.FromRender(res)
	if err != nil {
		return nil, nil, err
	}
	d.Profile = release.Profile{KubeVersion: disc.File.KubeVersion, APIResourcesDigest: disc.APIResourcesDigest, APIVersions: f.rf.apiVersions}
	if err := f.recordInputs(d, &req); err != nil {
		return nil, nil, err
	}
	return d, res, nil
}

// applyWarnings drops the render warning about generated Secrets, which
// only concerns other appliers: piri apply generates the data.
func applyWarnings(ws []*diag.Diagnostic) []*diag.Diagnostic {
	var out []*diag.Diagnostic
	for _, w := range ws {
		if w.Stage == "render" && strings.Contains(w.Message, "data is generated by piri apply") {
			continue
		}
		out = append(out, w)
	}
	return out
}

func cmdChangedVersion(f *releaseFlags) bool { return f.rf.version != "" }

// confirm asks on a terminal whether to apply a plan; --yes skips it, and
// a non-interactive stdin means yes (docs/07 "Plan & diff").
func confirm(g *globals, yes bool) func(*apply.Plan) (bool, error) {
	if yes || !isTerminal(g.in) {
		return nil
	}
	return func(p *apply.Plan) (bool, error) {
		if !p.HasChanges() {
			return true, nil
		}
		fmt.Fprint(g.err, "Apply this plan? [y/N] ")
		line, err := bufio.NewReader(g.in).ReadString('\n')
		if err != nil && line == "" {
			return false, nil
		}
		a := strings.ToLower(strings.TrimSpace(line))
		return a == "y" || a == "yes", nil
	}
}

func isTerminal(r any) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func newApplyCmd(g *globals) *cobra.Command {
	var (
		f               releaseFlags
		yes             bool
		dryRun          string
		requireNew      bool
		requireExisting bool
	)
	cmd := &cobra.Command{
		Use:   "apply <release> <package> | -f <release file>",
		Short: "Install or upgrade a release",
		Long: `Install or upgrade a release: render the package against the cluster's
discovered kube profile, plan with server-side dry-runs, and apply the
phases with server-side apply (field manager piri), waiting for readiness
and pruning objects that are no longer rendered. Every operation is
recorded as a revision.`,
		Example: `  piri apply myapp oci://ghcr.io/acme/myapp:1.4.0 -f prod.yaml -n web
  piri apply -f release.yaml
  piri apply -f release.yaml --dry-run=server`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if dryRun != "" && dryRun != apply.DryRunClient && dryRun != apply.DryRunServer {
				return fmt.Errorf("--dry-run must be client or server, got %q", dryRun)
			}
			if f.cascade != "background" && f.cascade != "foreground" {
				return fmt.Errorf("--cascade must be background or foreground")
			}
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			in, err := f.input(c, args)
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			d, _, err := f.desired(ctx, g, c, in)
			if err != nil {
				return err
			}
			op := f.operator(cmd, g, c, in)
			op.Confirm = confirm(g, yes)
			out, err := op.Apply(ctx, d, apply.ApplyOptions{DryRun: dryRun, RequireNew: requireNew, RequireExisting: requireExisting})
			if err != nil {
				return lockedExit(err)
			}
			if dryRun == "" && !out.NoChanges && d.Notes != "" {
				fmt.Fprintf(g.out, "\nNotes:\n%s\n", strings.TrimRight(d.Notes, "\n"))
			}
			return nil
		},
	}
	fs := cmd.Flags()
	f.register(fs, true)
	fs.BoolVarP(&yes, "yes", "y", false, "apply without asking for confirmation")
	fs.StringVar(&dryRun, "dry-run", "", "plan only: client (compare with the previous revision) or server (server-side dry-run)")
	fs.BoolVar(&requireNew, "require-new", false, "fail if the release exists")
	fs.BoolVar(&requireExisting, "require-existing", false, "fail if the release doesn't exist")
	return cmd
}

// operator builds the Operator of a release.
func (f *releaseFlags) operator(cmd *cobra.Command, g *globals, c *kube.Client, in *releaseInput) *apply.Operator {
	op := &apply.Operator{
		Config:     f.applyConfig(cmd, c, in),
		Store:      &release.Store{Client: c.Dynamic, Namespace: in.namespace},
		Out:        g.err,
		Timeout:    f.timeout,
		Atomic:     f.atomic,
		HistoryMax: f.historyMax,
		LockTTL:    f.lockTTL,
	}
	if rf := in.file; rf != nil {
		if rf.Spec.Apply.Timeout.Duration > 0 && !cmd.Flags().Changed("timeout") {
			op.Timeout = rf.Spec.Apply.Timeout.Duration
		}
		if rf.Spec.Apply.Atomic != nil && !cmd.Flags().Changed("atomic") {
			op.Atomic = *rf.Spec.Apply.Atomic
		}
		if rf.Spec.History.Max > 0 && !cmd.Flags().Changed("history-max") {
			op.HistoryMax = rf.Spec.History.Max
		}
	}
	return op
}

func newDiffCmd(g *globals) *cobra.Command {
	var (
		f        releaseFlags
		exitCode bool
	)
	cmd := &cobra.Command{
		Use:   "diff <release> <package> | -f <release file>",
		Short: "Show what piri apply would change (server-side dry-run)",
		Example: `  piri diff -f release.yaml
  piri diff myapp ./myapp -f prod.yaml --exit-code`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			in, err := f.input(c, args)
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			d, _, err := f.desired(ctx, g, c, in)
			if err != nil {
				return err
			}
			op := f.operator(cmd, g, c, in)
			plan, err := op.Diff(ctx, d)
			if err != nil {
				return err
			}
			if plan.UpToDate {
				fmt.Fprintf(g.out, "no changes: release %s is up to date\n", in.name)
				return nil
			}
			op.PrintPlan(g.out, plan, d)
			if probs := plan.Problems(&op.Config); len(probs) > 0 {
				for _, p := range probs {
					fmt.Fprintf(g.err, "warning: %s\n", p)
				}
			}
			if exitCode && plan.HasChanges() {
				return &exitError{code: ExitChanges, err: errors.New("changes present")}
			}
			return nil
		},
	}
	f.register(cmd.Flags(), false)
	cmd.Flags().BoolVar(&exitCode, "exit-code", false, "exit with code 2 when there are changes")
	return cmd
}
