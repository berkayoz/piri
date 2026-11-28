package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"piri.dev/piri/pkg/policy"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/values"
)

// renderFlags are shared by render and lint.
type renderFlags struct {
	valuesFiles []string
	set         []string
	setString   []string
	setJSON     []string
	setFile     []string

	name, namespace      string
	kubeVersion          string
	profileFile          string
	apiVersions          []string
	skipKubeVersionCheck bool
	strictKinds          bool
	maxSteps             uint64
	maxObjects           int
	maxOutputMiB         int
	policyFile           string
	version              string
}

func (f *renderFlags) register(fs *pflag.FlagSet, valuesFlags bool) {
	if valuesFlags {
		f.registerValues(fs)
		fs.StringVar(&f.name, "name", "", "release name (default: package name)")
		fs.StringVarP(&f.namespace, "namespace", "n", "default", "release namespace")
	}
	fs.StringVar(&f.profileFile, "profile", "", "kube profile file (kind: KubeProfile); replaces --kube-version")
	fs.StringVar(&f.kubeVersion, "kube-version", "", "target Kubernetes version (default: package defaultProfile)")
	f.registerCommon(fs)
}

// registerValues registers the values flags (docs/09 "Values flags") and
// --version.
func (f *renderFlags) registerValues(fs *pflag.FlagSet) {
	fs.StringArrayVarP(&f.valuesFiles, "values", "f", nil, "values file (repeatable; - for stdin)")
	fs.StringArrayVar(&f.set, "set", nil, "set values: key=value[,key=value] (types inferred)")
	fs.StringArrayVar(&f.setString, "set-string", nil, "set string values: key=value")
	fs.StringArrayVar(&f.setJSON, "set-json", nil, "set JSON values: key=<json>")
	fs.StringArrayVar(&f.setFile, "set-file", nil, "set values from files: key=path")
	fs.StringVar(&f.version, "version", "", "version constraint for an oci:// package without a tag (e.g. ^1.4)")
}

// registerCommon registers the render options that don't pick the profile.
func (f *renderFlags) registerCommon(fs *pflag.FlagSet) {
	fs.StringSliceVar(&f.apiVersions, "api-versions", nil, "extra APIs the cluster serves, e.g. monitoring.coreos.com/v1/ServiceMonitor")
	fs.BoolVar(&f.skipKubeVersionCheck, "skip-kube-version-check", false, "render even if the target is outside spec.kube.versions")
	fs.BoolVar(&f.strictKinds, "strict-kinds", false, "fail on kinds unknown to the kube profile")
	fs.Uint64Var(&f.maxSteps, "max-steps", 0, "Starlark execution step budget (default 50000000, at most 10x that)")
	fs.IntVar(&f.maxObjects, "max-objects", render.DefaultMaxObjects, "maximum number of rendered objects")
	fs.IntVar(&f.maxOutputMiB, "max-output", render.DefaultMaxOutput>>20, "maximum serialized output size in MiB")
	fs.StringVar(&f.policyFile, "policy", "", "policy file (kind: Policy): rule levels (e.g. PIRI007: warn) and Starlark policies")
}

func (f *renderFlags) request(g *globals, dir string) (render.Request, error) {
	req := render.Request{
		Package:              dir,
		ValuesFiles:          f.valuesFiles,
		ReleaseName:          f.name,
		Namespace:            f.namespace,
		KubeVersion:          f.kubeVersion,
		ProfileFile:          f.profileFile,
		APIVersions:          f.apiVersions,
		SkipKubeVersionCheck: f.skipKubeVersionCheck,
		StrictKinds:          f.strictKinds,
		MaxSteps:             f.maxSteps,
		MaxObjects:           f.maxObjects,
		MaxOutput:            f.maxOutputMiB << 20,
	}
	req.Resolver = g.resolver()
	req.Resolver.Version = f.version
	if g.debug {
		req.Debug = g.err
	}
	for _, s := range []struct {
		kind values.SetKind
		args []string
	}{{values.SetInfer, f.set}, {values.SetString, f.setString}, {values.SetJSON, f.setJSON}, {values.SetFile, f.setFile}} {
		for _, a := range s.args {
			req.Sets = append(req.Sets, render.SetArg{Kind: s.kind, Arg: a})
		}
	}
	if f.policyFile != "" {
		cfg, err := policy.Load(f.policyFile)
		if err != nil {
			return req, fmt.Errorf("--policy: %v", err)
		}
		req.Policy = cfg
	}
	return req, nil
}

func newRenderCmd(g *globals) *cobra.Command {
	var (
		f            renderFlags
		output       string
		phase        string
		noSourceCmts bool
	)
	cmd := &cobra.Command{
		Use:   "render [package]",
		Short: "Render a package to Kubernetes objects (no cluster access)",
		Example: `  piri render ./myapp
  piri render ./myapp -f prod.yaml --set replicas=3 --name web -n prod
  piri render oci://ghcr.io/acme/myapp:1.4.0 -f prod.yaml
  piri render oci://ghcr.io/acme/myapp --version ^1.4
  piri render ./myapp -o inventory
  piri render ./myapp -o dir=out/`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			req, err := f.request(g, dir)
			if err != nil {
				return err
			}
			res, err := render.Render(req)
			if err != nil {
				return err
			}
			warn(g, res.Warnings)
			opts := render.OutputOptions{SourceComments: !noSourceCmts, Phase: phase}
			var out string
			switch {
			case output == "yaml":
				out, err = res.YAML(opts)
			case output == "json":
				out, err = res.JSON(opts)
			case output == "inventory":
				out, err = res.Inventory(opts)
			case strings.HasPrefix(output, "dir="):
				return res.WriteDir(strings.TrimPrefix(output, "dir="), opts)
			default:
				return fmt.Errorf("unknown output format %q (want yaml, json, inventory or dir=<path>)", output)
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(g.out, out)
			return err
		},
	}
	f.register(cmd.Flags(), true)
	cmd.Flags().StringVarP(&output, "output", "o", "yaml", "yaml, json, inventory, or dir=<path>")
	cmd.Flags().StringVar(&phase, "phase", "", "only output this phase")
	cmd.Flags().BoolVar(&noSourceCmts, "no-source-comments", false, "omit # Source: comments")
	return cmd
}
