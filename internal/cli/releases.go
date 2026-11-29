package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"piri.dev/piri/pkg/apply"
	"piri.dev/piri/pkg/kube"
	"piri.dev/piri/pkg/release"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/values"
)

// namedRelease is a release named on the command line.
func (f *releaseFlags) named(c *kube.Client, name string) (*releaseInput, error) {
	if err := release.ValidateName(name); err != nil {
		return nil, err
	}
	return &releaseInput{name: name, namespace: namespaceOf(c, f.namespace)}, nil
}

func newRollbackCmd(g *globals) *cobra.Command {
	var (
		f        releaseFlags
		yes      bool
		rerender bool
	)
	cmd := &cobra.Command{
		Use:   "rollback <release> [revision]",
		Short: "Restore an earlier revision as a new revision",
		Long: `Restore an earlier revision (default: the previous deployed one) as a new
revision, from its stored manifest. The registry and piri's current
rendering behavior aren't involved, unless --rerender renders the
revision's stored inputs again.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			rev := 0
			if len(args) == 2 {
				n, err := strconv.Atoi(args[1])
				if err != nil || n < 1 {
					return fmt.Errorf("invalid revision %q", args[1])
				}
				rev = n
			}
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			in, err := f.named(c, args[0])
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			op := f.operator(cmd, g, c, in)
			op.Confirm = confirm(g, yes)
			var ro apply.RollbackOptions
			if rerender {
				ro.Rerender = func(r *release.Revision) (*apply.Desired, error) {
					return f.rerender(ctx, g, c, in, r)
				}
			}
			if _, err := op.Rollback(ctx, rev, ro); err != nil {
				return lockedExit(err)
			}
			return nil
		},
	}
	f.registerOps(cmd.Flags(), true)
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "apply without asking for confirmation")
	cmd.Flags().BoolVar(&rerender, "rerender", false, "render the revision's stored inputs again instead of using its stored manifest")
	return cmd
}

// rerender renders a revision's stored inputs (package reference and
// digest, values, transforms, policy) against the cluster's current
// profile.
func (f *releaseFlags) rerender(ctx context.Context, g *globals, c *kube.Client, in *releaseInput, r *release.Revision) (*apply.Desired, error) {
	if r.Package.Ref == "" {
		return nil, fmt.Errorf("revision %d has no package reference to render", r.Revision)
	}
	disc, err := c.DiscoverProfile(ctx)
	if err != nil {
		return nil, err
	}
	prof, err := profileWithAPIs(disc, r.Profile.APIVersions)
	if err != nil {
		return nil, err
	}
	vals, err := values.ParseStored(r.Values, fmt.Sprintf("revision %d", r.Revision))
	if err != nil {
		return nil, fmt.Errorf("revision %d: stored values: %w", r.Revision, err)
	}
	req := render.Request{Context: ctx, Package: r.Package.Ref, Resolver: g.resolver(), Layers: []*values.Values{vals},
		ReleaseName: r.Name, Namespace: r.Namespace, Profile: prof}
	if err := storedInputs(&req, r); err != nil {
		return nil, err
	}
	res, err := render.Render(req)
	if err != nil {
		return nil, err
	}
	warn(g, applyWarnings(res.Warnings))
	if r.Package.Digest != "" && res.PackageDigest != r.Package.Digest {
		return nil, fmt.Errorf("revision %d: package %s now has digest %s, not the recorded %s", r.Revision, r.Package.Ref, res.PackageDigest, r.Package.Digest)
	}
	d, err := apply.FromRender(res)
	if err != nil {
		return nil, err
	}
	d.Profile = release.Profile{KubeVersion: disc.File.KubeVersion, APIResourcesDigest: disc.APIResourcesDigest, APIVersions: r.Profile.APIVersions}
	d.Transforms, d.Policy = r.Transforms, r.Policy
	return d, nil
}

func newUninstallCmd(g *globals) *cobra.Command {
	var (
		f                releaseFlags
		keepHistory      bool
		keepCRDs         bool
		deleteNamespaces bool
		wait             bool
	)
	cmd := &cobra.Command{
		Use:   "uninstall <release>",
		Short: "Run uninstall phases and delete a release's objects and history",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			in, err := f.named(c, args[0])
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			op := f.operator(cmd, g, c, in)
			op.PruneCRDs, op.PruneNamespaces = !keepCRDs, deleteNamespaces
			if _, err := op.Uninstall(ctx, apply.UninstallOptions{KeepHistory: keepHistory, Wait: wait}); err != nil {
				return lockedExit(err)
			}
			return nil
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&f.namespace, "namespace", "n", "", "release namespace (default: the kubeconfig context's namespace)")
	fs.DurationVar(&f.timeout, "timeout", 5*time.Minute, "timeout for uninstall phases and for deletion")
	fs.StringVar(&f.cascade, "cascade", "background", "deletion propagation: background or foreground")
	fs.DurationVar(&f.lockTTL, "lock-ttl", release.DefaultLockTTL, "operation lock duration")
	_ = fs.MarkHidden("lock-ttl")
	fs.IntVar(&f.concurrency, "concurrency", 10, "parallel requests")
	fs.BoolVar(&keepHistory, "keep-history", false, "keep the release's revisions; the latest is marked uninstalled")
	fs.BoolVar(&keepCRDs, "keep-crds", true, "keep CustomResourceDefinitions (--keep-crds=false deletes them, and their objects)")
	fs.BoolVar(&deleteNamespaces, "delete-namespaces", false, "delete Namespaces the release rendered")
	fs.BoolVar(&wait, "wait", true, "wait until the deleted objects are gone")
	return cmd
}

func outputFlag(cmd *cobra.Command, out *string, allowed ...string) {
	cmd.Flags().StringVarP(out, "output", "o", "text", strings.Join(allowed, ", "))
}

func printStructured(w io.Writer, format string, v any) error {
	switch format {
	case "json":
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(b))
		return err
	case "yaml":
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		var x any
		if err := yaml.Unmarshal(b, &x); err != nil {
			return err
		}
		enc := yaml.NewEncoder(w)
		enc.SetIndent(2)
		return enc.Encode(x)
	}
	return fmt.Errorf("unknown output format %q", format)
}

func age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func pkgString(p release.Package) string {
	s := p.Name
	if p.Version != "" {
		s += "@" + p.Version
	}
	if s == "" {
		s = p.Ref
	}
	return s
}

func newListCmd(g *globals) *cobra.Command {
	var (
		namespace string
		all       bool
		output    string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List releases in a namespace, or in all namespaces",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			ns := namespaceOf(c, namespace)
			if all {
				ns = ""
			}
			ctx, stop := signalContext()
			defer stop()
			rels, err := release.List(ctx, c.Core, ns)
			if err != nil {
				return err
			}
			if output != "text" {
				type row struct {
					Name      string         `json:"name"`
					Namespace string         `json:"namespace"`
					Revision  int            `json:"revision"`
					Status    release.Status `json:"status"`
					Package   string         `json:"package"`
					Updated   string         `json:"updated"`
				}
				rows := []row{}
				for _, r := range rels {
					rows = append(rows, row{r.Name, r.Namespace, r.Revision, r.Status, pkgString(r.Latest.Package), age(updated(r.Latest))})
				}
				return printStructured(g.out, output, rows)
			}
			tw := tabwriter.NewWriter(g.out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tNAMESPACE\tREVISION\tSTATUS\tPACKAGE\tUPDATED")
			for _, r := range rels {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", r.Name, r.Namespace, r.Revision, r.Status, pkgString(r.Latest.Package), age(updated(r.Latest)))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the kubeconfig context's namespace)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list releases in all namespaces")
	outputFlag(cmd, &output, "text", "json", "yaml")
	return cmd
}

func updated(r *release.Revision) time.Time {
	if r.FinishedAt != nil {
		return *r.FinishedAt
	}
	return r.StartedAt
}

func newHistoryCmd(g *globals) *cobra.Command {
	var (
		namespace string
		output    string
	)
	cmd := &cobra.Command{
		Use:   "history <release>",
		Short: "List a release's revisions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			st := &release.Store{Core: c.Core, Namespace: namespaceOf(c, namespace)}
			revs, err := st.History(ctx, args[0])
			if err != nil {
				return err
			}
			if len(revs) == 0 {
				return fmt.Errorf("release %s not found in namespace %s", args[0], st.Namespace)
			}
			if output != "text" {
				type row struct {
					Revision   int            `json:"revision"`
					Status     release.Status `json:"status"`
					Operation  string         `json:"operation"`
					Package    string         `json:"package"`
					Digest     string         `json:"digest,omitempty"`
					Started    string         `json:"startedAt"`
					Finished   string         `json:"finishedAt"`
					RollbackOf int            `json:"rollbackOf,omitempty"`
					Error      string         `json:"error,omitempty"`
				}
				rows := []row{}
				for _, r := range revs {
					rw := row{Revision: r.Revision, Status: r.Status, Operation: r.Operation, Package: pkgString(r.Package), Digest: r.Package.Digest, Started: age(r.StartedAt), RollbackOf: r.RollbackOf}
					if r.FinishedAt != nil {
						rw.Finished = age(*r.FinishedAt)
					}
					if r.Error != nil {
						rw.Error = r.Error.Message
					}
					rows = append(rows, rw)
				}
				return printStructured(g.out, output, rows)
			}
			tw := tabwriter.NewWriter(g.out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "REVISION\tSTATUS\tOPERATION\tPACKAGE\tSTARTED\tFINISHED\tDESCRIPTION")
			for _, r := range revs {
				fin := "-"
				if r.FinishedAt != nil {
					fin = age(*r.FinishedAt)
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Revision, r.Status, r.Operation, pkgString(r.Package), age(r.StartedAt), fin, describe(r))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "release namespace")
	outputFlag(cmd, &output, "text", "json", "yaml")
	return cmd
}

func describe(r *release.Revision) string {
	var parts []string
	if r.RollbackOf > 0 {
		parts = append(parts, fmt.Sprintf("rollback to %d", r.RollbackOf))
	}
	if r.Error != nil {
		msg := r.Error.Message
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i] + " ..."
		}
		if r.Error.Phase != "" {
			msg = "phase " + r.Error.Phase + ": " + msg
		}
		parts = append(parts, msg)
	}
	return strings.Join(parts, "; ")
}

func newStatusCmd(g *globals) *cobra.Command {
	var (
		f      releaseFlags
		drift  bool
		output string
	)
	cmd := &cobra.Command{
		Use:   "status <release>",
		Short: "Show a release's status, last operation, phases and readiness",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			in, err := f.named(c, args[0])
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			op := f.operator(cmd, g, c, in)
			revs, err := op.Store.History(ctx, in.name)
			if err != nil {
				return err
			}
			last := release.Latest(revs)
			if last == nil {
				return fmt.Errorf("release %s not found in namespace %s", in.name, in.namespace)
			}
			lock, err := release.Inspect(ctx, c.Core, in.namespace, in.name)
			if err != nil {
				return err
			}
			var ready []apply.ObjectStatus
			if dep := release.LatestWith(revs, release.StatusDeployed); dep != nil {
				var pers []release.Entry
				for _, e := range dep.Inventory {
					if !e.Ephemeral {
						pers = append(pers, e)
					}
				}
				ready = op.Readiness(ctx, pers)
			}
			if output != "text" {
				return printStructured(g.out, output, map[string]any{
					"name": last.Name, "namespace": last.Namespace, "revision": last.Revision, "status": last.Status,
					"operation": last.Operation, "package": last.Package, "profile": last.Profile, "startedAt": last.StartedAt,
					"finishedAt": last.FinishedAt, "error": last.Error, "phases": last.PhaseResults, "warnings": last.Warnings,
					"objects": ready, "lock": lock,
				})
			}
			w := g.out
			fmt.Fprintf(w, "Release:   %s\nNamespace: %s\nRevision:  %d\nStatus:    %s\nOperation: %s\n", last.Name, last.Namespace, last.Revision, last.Status, last.Operation)
			fmt.Fprintf(w, "Package:   %s", pkgString(last.Package))
			if last.Package.Digest != "" {
				fmt.Fprintf(w, " (%s)", last.Package.Digest)
			}
			fmt.Fprintf(w, "\nKube:      %s\nStarted:   %s\n", last.Profile.KubeVersion, age(last.StartedAt))
			if last.FinishedAt != nil {
				fmt.Fprintf(w, "Finished:  %s\n", age(*last.FinishedAt))
			}
			if lock != nil {
				state := "held"
				if lock.Expired {
					state = "expired"
				}
				fmt.Fprintf(w, "Lock:      %s by %s since %s\n", state, lock.Holder, age(lock.Since))
			}
			if last.Error != nil {
				fmt.Fprintf(w, "Error:     %s\n", describe(last))
			}
			if len(last.PhaseResults) > 0 {
				fmt.Fprintln(w, "Phases:")
				width := 0
				for _, p := range last.PhaseResults {
					width = max(width, len(p.Name))
				}
				for _, p := range last.PhaseResults {
					fmt.Fprintf(w, "  %-*s  %s", width, p.Name, p.Status)
					if p.Message != "" {
						fmt.Fprintf(w, ": %s", p.Message)
					}
					fmt.Fprintln(w)
				}
			}
			for _, s := range last.Warnings {
				fmt.Fprintf(w, "Warning:   %s\n", s)
			}
			if len(ready) > 0 {
				n := 0
				for _, s := range ready {
					if s.Ready {
						n++
					}
				}
				fmt.Fprintf(w, "Objects:   %d/%d ready\n", n, len(ready))
				for _, s := range ready {
					if !s.Ready {
						fmt.Fprintf(w, "  %s: %s\n", s.Ref, s.Message)
					}
				}
			}
			if drift {
				plan, _, err := op.Drift(ctx)
				if err != nil {
					return err
				}
				printDrift(w, plan)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&f.namespace, "namespace", "n", "", "release namespace")
	cmd.Flags().BoolVar(&drift, "drift", false, "diff the live state against the deployed revision's stored manifest")
	cmd.Flags().BoolVar(&f.showSecrets, "show-secrets", false, "show Secret values in drift diffs")
	outputFlag(cmd, &output, "text", "json", "yaml")
	return cmd
}

func printDrift(w io.Writer, plan *apply.Plan) {
	var drifted []*apply.Item
	for _, ph := range plan.Phases {
		if ph.Info.Ephemeral() {
			continue
		}
		for _, it := range ph.Items {
			if it.Action != apply.ActionUnchanged || it.Err != nil {
				drifted = append(drifted, it)
			}
		}
	}
	if len(drifted) == 0 {
		fmt.Fprintln(w, "Drift:     none (live state matches the stored manifest)")
		return
	}
	if len(drifted) == 1 {
		fmt.Fprintln(w, "Drift:     1 object differs from the stored manifest (- live, + stored)")
	} else {
		fmt.Fprintf(w, "Drift:     %d objects differ from the stored manifest (- live, + stored)\n", len(drifted))
	}
	for _, it := range drifted {
		switch {
		case it.Err != nil:
			fmt.Fprintf(w, "  ! %s: %v\n", it.Obj.Ref(), it.Err)
		case it.Live == nil:
			fmt.Fprintf(w, "  + %s (missing)\n", it.Obj.Ref())
		default:
			fmt.Fprintf(w, "  ~ %s\n", it.Obj.Ref())
			for _, l := range strings.Split(strings.TrimSuffix(it.Diff, "\n"), "\n") {
				if l != "" {
					fmt.Fprintf(w, "      %s\n", l)
				}
			}
			for _, cf := range it.Conflicts {
				fmt.Fprintf(w, "      %s is now owned by %q\n", cf.Field, cf.Manager)
			}
		}
	}
}

func newGetCmd(g *globals) *cobra.Command {
	var (
		namespace     string
		revision      int
		showSensitive bool
		output        string
	)
	cmd := &cobra.Command{
		Use:       "get values|manifest|notes|inventory|transforms <release>",
		Short:     "Show the contents of a revision",
		Args:      cobra.ExactArgs(2),
		ValidArgs: []string{"values", "manifest", "notes", "inventory", "transforms"},
		RunE: func(cmd *cobra.Command, args []string) error {
			what, name := args[0], args[1]
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			st := &release.Store{Core: c.Core, Namespace: namespaceOf(c, namespace)}
			var r *release.Revision
			if revision > 0 {
				if r, err = st.Get(ctx, name, revision); err != nil {
					return err
				}
			} else {
				revs, err := st.History(ctx, name)
				if err != nil {
					return err
				}
				if r = release.Latest(revs); r == nil {
					return fmt.Errorf("release %s not found in namespace %s", name, st.Namespace)
				}
			}
			return printRevisionPart(g.out, r, what, showSensitive, output)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "release namespace")
	cmd.Flags().IntVar(&revision, "revision", 0, "revision (default: the latest)")
	cmd.Flags().BoolVar(&showSensitive, "show-sensitive", false, "show values marked sensitive and Secret data")
	cmd.Flags().StringVarP(&output, "output", "o", "yaml", "yaml or json (values, inventory, transforms)")
	return cmd
}

func printRevisionPart(w io.Writer, r *release.Revision, what string, showSensitive bool, output string) error {
	switch what {
	case "values":
		v, err := values.ParseStored(r.Values, "revision")
		if err != nil {
			return err
		}
		redact(v, r.Sensitive, showSensitive)
		if output == "json" {
			b, err := v.MarshalOrderedJSON()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(w, string(b))
			return err
		}
		n := orderedNode(v.Data, "", v.Order)
		enc := yaml.NewEncoder(w)
		enc.SetIndent(2)
		if len(v.Data) == 0 {
			_, err := fmt.Fprintln(w, "{}")
			return err
		}
		return enc.Encode(n)
	case "manifest":
		m := r.Manifest
		if !showSensitive {
			v, err := values.ParseStored(r.Values, "revision")
			if err != nil {
				return err
			}
			m = maskManifest(m, redact(v, r.Sensitive, false))
		}
		_, err := fmt.Fprint(w, m)
		return err
	case "notes":
		_, err := fmt.Fprintln(w, strings.TrimRight(r.Notes, "\n"))
		return err
	case "inventory":
		if output == "json" {
			return printStructured(w, "json", r.Inventory)
		}
		for _, e := range r.Inventory {
			tag := ""
			if e.Ephemeral {
				tag = " (ephemeral)"
			}
			fmt.Fprintf(w, "%s %s%s\n", e.Phase, e, tag)
		}
		return nil
	case "transforms":
		var x any
		if len(r.Transforms) > 0 {
			if err := json.Unmarshal(r.Transforms, &x); err != nil {
				return err
			}
		}
		if x == nil {
			x = []any{}
		}
		if output == "json" {
			return printStructured(w, "json", x)
		}
		return printStructured(w, "yaml", x)
	}
	return fmt.Errorf("unknown revision part %q (want values, manifest, notes, inventory or transforms)", what)
}

// redact replaces sensitive values (by path) unless show is set, and
// returns the sensitive strings it found.
func redact(v *values.Values, paths []string, show bool) []string {
	set := map[string]bool{}
	for _, p := range paths {
		set[p] = true
	}
	var found []string
	var walk func(x any, path string) any
	walk = func(x any, path string) any {
		if set[path] && path != "" {
			collectStrings(x, &found)
			if show {
				return x
			}
			return "<redacted>"
		}
		switch t := x.(type) {
		case map[string]any:
			for k, e := range t {
				t[k] = walk(e, values.Key(path, k))
			}
		case []any:
			for i, e := range t {
				t[i] = walk(e, values.Index(path, i))
			}
		}
		return x
	}
	walk(v.Data, "")
	return found
}

func collectStrings(x any, out *[]string) {
	switch t := x.(type) {
	case string:
		*out = append(*out, t)
	case map[string]any:
		for _, e := range t {
			collectStrings(e, out)
		}
	case []any:
		for _, e := range t {
			collectStrings(e, out)
		}
	}
}

// maskManifest hides Secret data and sensitive strings in a stored
// manifest. It works on lines, so the # Phase comments stay.
func maskManifest(m string, secrets []string) string {
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	var docs [][]string
	cur := []string{}
	for _, l := range strings.Split(m, "\n") {
		if l == "---" && len(cur) > 0 {
			docs = append(docs, cur)
			cur = []string{}
		}
		cur = append(cur, l)
	}
	docs = append(docs, cur)
	var out []string
	for _, d := range docs {
		if hasLine(d, "kind: Secret") && hasLine(d, "apiVersion: v1") {
			d = maskSecretLines(d)
		}
		out = append(out, d...)
	}
	s := strings.Join(out, "\n")
	for _, x := range secrets {
		if len(x) >= 4 {
			s = strings.ReplaceAll(s, x, "<redacted>")
		}
	}
	return s
}

func hasLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// maskSecretLines replaces the values under the top-level data: and
// stringData: keys; continuation lines of block scalars are dropped.
func maskSecretLines(lines []string) []string {
	var out []string
	in := false
	for _, l := range lines {
		switch {
		case l == "data:" || l == "stringData:":
			in = true
		case in && strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   "):
			if k, _, ok := strings.Cut(l, ":"); ok {
				l = k + ": <redacted>"
			}
		case in && strings.HasPrefix(l, "   "):
			continue
		default:
			in = false
		}
		out = append(out, l)
	}
	return out
}

// orderedNode converts values to a YAML node with maps in source order.
func orderedNode(x any, path string, order map[string][]string) *yaml.Node {
	switch t := x.(type) {
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range values.OrderedKeys(t, order[path]) {
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, orderedNode(t[k], values.Key(path, k), order))
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode}
		for i, e := range t {
			n.Content = append(n.Content, orderedNode(e, values.Index(path, i), order))
		}
		return n
	}
	var n yaml.Node
	_ = n.Encode(x)
	return &n
}

func newUnlockCmd(g *globals) *cobra.Command {
	var (
		namespace string
		yes       bool
	)
	cmd := &cobra.Command{
		Use:   "unlock <release>",
		Short: "Break a stale operation lock",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			ns := namespaceOf(c, namespace)
			ctx, stop := signalContext()
			defer stop()
			info, err := release.Inspect(ctx, c.Core, ns, args[0])
			if err != nil {
				return err
			}
			if info == nil {
				fmt.Fprintf(g.err, "release %s/%s is not locked\n", ns, args[0])
				return nil
			}
			state := "held"
			if info.Expired {
				state = "expired"
			}
			fmt.Fprintf(g.err, "lock of %s/%s: %s by %s since %s\n", ns, args[0], state, info.Holder, age(info.Since))
			if !yes {
				if !isTerminal(g.in) {
					return fmt.Errorf("pass --yes to break the lock without a terminal")
				}
				fmt.Fprint(g.err, "Break it? An operation that is still running would continue without the lock. [y/N] ")
				var a string
				fmt.Fscanln(g.in, &a)
				if a = strings.ToLower(strings.TrimSpace(a)); a != "y" && a != "yes" {
					return apply.ErrAborted
				}
			}
			if err := release.BreakLock(ctx, c.Core, ns, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(g.err, "lock broken; the next operation marks a pending revision as failed\n")
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "release namespace")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return cmd
}

func newKubeProfileCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{Use: "kube-profile", Short: "Kube profiles of clusters"}
	var out string
	dump := &cobra.Command{
		Use:   "dump",
		Short: "Write the current cluster's kube profile, for piri render --profile",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := g.kubeClient()
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			d, err := c.DiscoverProfile(ctx)
			if err != nil {
				return err
			}
			for _, w := range d.Warnings {
				fmt.Fprintf(g.err, "warning: %s\n", w)
			}
			var buf strings.Builder
			enc := yaml.NewEncoder(&buf)
			enc.SetIndent(2)
			if err := enc.Encode(d.File); err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = io.WriteString(g.out, buf.String())
				return err
			}
			return os.WriteFile(out, []byte(buf.String()), 0o644)
		},
	}
	dump.Flags().StringVarP(&out, "output", "o", "", "file to write (default: stdout)")
	cmd.AddCommand(dump)
	return cmd
}
