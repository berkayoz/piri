package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/policy"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/values"
)

// Argo CD Config Management Plugin support (docs/02 "Embedding as a
// library": "The first integration target is an Argo CD Config Management
// Plugin that runs piri render"). deploy/argocd has the plugin manifest.
//
// Argo CD runs `piri argocd generate` in the application's directory with
// its build environment (ARGOCD_APP_NAME, ARGOCD_APP_NAMESPACE,
// ARGOCD_APP_SOURCE_PATH, KUBE_VERSION, KUBE_API_VERSIONS) and the plugin
// parameters in ARGOCD_APP_PARAMETERS.

// argoParam is one entry of ARGOCD_APP_PARAMETERS.
type argoParam struct {
	Name   string            `json:"name"`
	String *string           `json:"string,omitempty"`
	Array  []string          `json:"array,omitempty"`
	Map    map[string]string `json:"map,omitempty"`
}

// Plugin parameters (announced in deploy/argocd/plugin.yaml).
const (
	paramValuesFiles = "values-files" // array, paths relative to the app directory
	paramValues      = "values"       // string, inline YAML
	paramSet         = "set"          // map, --set
	paramSetString   = "set-string"   // map, --set-string
	paramReleaseName = "release-name" // string, default ARGOCD_APP_NAME
	paramKubeVersion = "kube-version" // string, default KUBE_VERSION
	paramClusterAPIs = "cluster-apis" // string "true"/"false", default true: use KUBE_API_VERSIONS
	paramPolicyFile  = "policy-file"  // string, a kind: Policy file relative to the app directory
)

func newArgoCDCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "argocd",
		Short: "Argo CD Config Management Plugin commands (see deploy/argocd)",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "discover [dir]",
		Short: "Print piri.yaml if the directory is an application package (plugin discovery)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := argOr(args, ".")
			data, err := os.ReadFile(filepath.Join(dir, manifest.FileName))
			if err != nil {
				return nil // not a package: print nothing
			}
			m, err := manifest.Parse(data)
			if err != nil || m.Spec.Type != manifest.TypeApplication {
				return nil
			}
			fmt.Fprintln(g.out, manifest.FileName)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "generate [dir]",
		Short: "Render the application in Argo CD's build environment to stdout",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := argOr(args, ".")
			req, err := argoRequest(dir, os.Getenv)
			if err != nil {
				return err
			}
			if g.debug {
				req.Debug = g.err
			}
			res, err := render.Render(req)
			if err != nil {
				return err
			}
			warn(g, res.Warnings)
			out, err := res.YAML(render.OutputOptions{SourceComments: true})
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(g.out, out)
			return err
		},
	})
	return cmd
}

func argOr(args []string, d string) string {
	if len(args) == 1 {
		return args[0]
	}
	return d
}

// argoRequest builds a render request from Argo CD's environment.
func argoRequest(dir string, getenv func(string) string) (render.Request, error) {
	req := render.Request{
		PackageDir:  dir,
		ReleaseName: getenv("ARGOCD_APP_NAME"),
		Namespace:   getenv("ARGOCD_APP_NAMESPACE"),
	}
	var params []argoParam
	if s := getenv("ARGOCD_APP_PARAMETERS"); s != "" {
		if err := json.Unmarshal([]byte(s), &params); err != nil {
			return req, fmt.Errorf("ARGOCD_APP_PARAMETERS: %v", err)
		}
	}
	kube := normalizeKubeVersion(getenv("KUBE_VERSION"))
	clusterAPIs := true
	root, err := repoRoot(dir, getenv("ARGOCD_APP_SOURCE_PATH"))
	if err != nil {
		return req, err
	}
	str := func(p argoParam) (string, error) {
		if p.String == nil {
			return "", fmt.Errorf("plugin parameter %q must be a string", p.Name)
		}
		return *p.String, nil
	}
	for _, p := range params {
		switch p.Name {
		case paramValuesFiles:
			for _, f := range p.Array {
				path, err := inRepo(root, dir, f)
				if err != nil {
					return req, fmt.Errorf("plugin parameter %s: %v", paramValuesFiles, err)
				}
				req.ValuesFiles = append(req.ValuesFiles, path)
			}
		case paramValues:
			s, err := str(p)
			if err != nil {
				return req, err
			}
			if strings.TrimSpace(s) != "" {
				v, err := values.Parse("plugin parameter values", []byte(s))
				if err != nil {
					return req, err
				}
				req.Layers = append(req.Layers, v)
			}
		case paramSet, paramSetString:
			kind := values.SetInfer
			if p.Name == paramSetString {
				kind = values.SetString
			}
			keys := make([]string, 0, len(p.Map))
			for k := range p.Map {
				keys = append(keys, k)
			}
			sort.Strings(keys) // JSON objects have no order
			for _, k := range keys {
				req.Sets = append(req.Sets, render.SetArg{Kind: kind, Arg: escapeSetValue(k, p.Map[k])})
			}
		case paramReleaseName:
			s, err := str(p)
			if err != nil {
				return req, err
			}
			if s != "" {
				req.ReleaseName = s
			}
		case paramKubeVersion:
			s, err := str(p)
			if err != nil {
				return req, err
			}
			if s != "" {
				kube = normalizeKubeVersion(s)
			}
		case paramPolicyFile:
			s, err := str(p)
			if err != nil {
				return req, err
			}
			if s != "" {
				path, err := inRepo(root, dir, s)
				if err != nil {
					return req, fmt.Errorf("plugin parameter %s: %v", paramPolicyFile, err)
				}
				if req.Policy, err = policy.Load(path); err != nil {
					return req, fmt.Errorf("plugin parameter %s: %v", paramPolicyFile, err)
				}
			}
		case paramClusterAPIs:
			s, err := str(p)
			if err != nil {
				return req, err
			}
			switch s {
			case "", "true":
			case "false":
				clusterAPIs = false
			default:
				return req, fmt.Errorf("plugin parameter %s must be true or false, got %q", paramClusterAPIs, s)
			}
		default:
			return req, fmt.Errorf("unknown plugin parameter %q (known: %s)", p.Name,
				strings.Join([]string{paramValuesFiles, paramValues, paramSet, paramSetString, paramReleaseName, paramKubeVersion, paramClusterAPIs, paramPolicyFile}, ", "))
		}
	}
	req.KubeVersion = kube
	if clusterAPIs {
		for _, a := range strings.Split(getenv("KUBE_API_VERSIONS"), ",") {
			if a = strings.TrimSpace(a); a != "" {
				req.APIVersions = append(req.APIVersions, a)
			}
		}
	}
	return req, nil
}

// escapeSetValue builds a --set argument for one key, escaping the
// separators in the value (keys are paths and keep their syntax).
func escapeSetValue(k, v string) string {
	r := strings.NewReplacer(`\`, `\\`, `,`, `\,`)
	return k + "=" + r.Replace(v)
}

// normalizeKubeVersion turns Argo CD's KUBE_VERSION ("v1.31.2+k3s1",
// "1.31") into a version piri accepts.
func normalizeKubeVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	return strings.TrimSuffix(v, "+")
}

// repoRoot derives the repository checkout from the app directory and
// ARGOCD_APP_SOURCE_PATH (the app's path inside the repository).
func repoRoot(dir, sourcePath string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	sp := filepath.Clean(filepath.FromSlash(sourcePath))
	if sourcePath == "" || sp == "." {
		return abs, nil
	}
	if !strings.HasSuffix(abs, string(filepath.Separator)+sp) {
		return abs, nil // not run by Argo CD as expected: confine to dir
	}
	return strings.TrimSuffix(abs, string(filepath.Separator)+sp), nil
}

// inRepo resolves a values file relative to the app directory and checks
// it stays inside the repository checkout.
func inRepo(root, dir, f string) (string, error) {
	if filepath.IsAbs(f) {
		return "", fmt.Errorf("%s: values files must be relative to the application path", f)
	}
	abs, err := filepath.Abs(filepath.Join(dir, filepath.FromSlash(f)))
	if err != nil {
		return "", err
	}
	if abs != root && !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the repository", f)
	}
	return abs, nil
}
