package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/resolve"
)

func newDepsCmd(g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deps",
		Short: "Manage package dependencies (piri.lock)",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "update [package-dir]",
		Short: "Resolve version constraints and write piri.lock",
		Long: `Resolve the version constraints of every OCI dependency to the highest
matching versions, pin them by digest in piri.lock and fetch them into the
cache. Transitive dependencies come from each package's embedded lockfile.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := argDir(args)
			ctx := cmd.Context()
			r := g.resolver()
			lf, err := r.Update(ctx, dir)
			if err != nil {
				return err
			}
			if len(lf.Packages) == 0 {
				if old, _ := lock.Read(dir); old == nil {
					fmt.Fprintln(g.out, "no OCI dependencies; piri.lock not needed")
					return nil
				}
			}
			if err := lf.Write(dir); err != nil {
				return err
			}
			// Fetch and check the whole tree with the new lock.
			tree, err := r.Resolve(ctx, dir)
			if err != nil {
				return err
			}
			defer tree.Close()
			fmt.Fprintf(g.out, "wrote %s (%d package(s))\n", filepath.Join(dir, lock.FileName), len(lf.Packages))
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "build [package-dir]",
		Short: "Fetch everything in piri.lock into the cache",
		Long:  `Fetch every package piri.lock pins into the cache, verifying digests. Versions aren't re-resolved.`,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tree, err := g.resolver().Resolve(cmd.Context(), argDir(args))
			if err != nil {
				return err
			}
			defer tree.Close()
			n := 0
			_ = tree.Walk(func(x *resolve.Node) error {
				if x.Digest != "" {
					n++
				}
				return nil
			})
			fmt.Fprintf(g.out, "%d package(s) in the cache\n", n)
			return nil
		},
	})
	cmd.AddCommand(newDepsListCmd(g))
	return cmd
}

func newDepsListCmd(g *globals) *cobra.Command {
	var output, version string
	cmd := &cobra.Command{
		Use:   "list [package]",
		Short: "Print the dependency tree with versions and digests",
		Long: `Print the dependency tree of a package (a directory, an archive or an
oci:// reference) with versions and digests.

-o refs prints the pinned reference (registry/repo@sha256:...) of every
package from a registry, the root included, once each and without the
oci:// scheme, for tools that check them, such as cosign. piri.lock pins
every dependency by digest, and a published package embeds its lockfile
in the manifest its signature covers.`,
		Example: `  piri deps list ./myapp
  piri deps list ./myapp -o refs | xargs -n1 cosign verify --certificate-identity-regexp ... --certificate-oidc-issuer ...
  piri deps list oci://ghcr.io/acme/myapp:1.4.0 -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch output {
			case "tree", "refs", "json":
			default:
				return fmt.Errorf("-o %s: want tree, refs or json", output)
			}
			r := g.resolver()
			r.Version = version
			tree, err := r.Resolve(cmd.Context(), argDir(args))
			if err != nil {
				return err
			}
			defer tree.Close()
			switch output {
			case "refs":
				seen := map[string]bool{}
				return tree.Walk(func(n *resolve.Node) error {
					if s := pinnedRef(n); s != "" && !seen[s] {
						seen[s] = true
						fmt.Fprintln(g.out, s)
					}
					return nil
				})
			case "json":
				var list []depJSON
				_ = tree.Walk(func(n *resolve.Node) error {
					m := n.Manifest()
					d := depJSON{Path: n.Path, Name: m.Metadata.Name, Version: m.Metadata.Version, Type: m.Spec.Type, Ref: pinnedRef(n), Digest: n.Digest}
					if n.IsChart() {
						d.Type = "helm"
						if d.Ref == "" {
							d.Ref = n.RepoRef
						}
					}
					if n.Ref == "" && n.Parent != nil && n.Pkg.Dir != "" {
						d.Dir = n.Pkg.Dir
					}
					list = append(list, d)
					return nil
				})
				b, err := json.MarshalIndent(list, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintf(g.out, "%s\n", b)
			default:
				printTree(g.out, tree, "")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "tree", "tree, refs (pinned references, one per line) or json")
	cmd.Flags().StringVar(&version, "version", "", "version constraint for an oci:// reference without a tag")
	return cmd
}

// depJSON is one package in deps list -o json, in walk order (parents
// before children). Path is the alias path piri.lock keys it by.
type depJSON struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Type    string `json:"type"`
	Ref     string `json:"ref,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Dir     string `json:"dir,omitempty"`
}

// pinnedRef is registry/repo@sha256:... for a package from a registry, the
// form cosign and other OCI tools take; empty otherwise.
func pinnedRef(n *resolve.Node) string {
	if n.Ref == "" || n.Digest == "" {
		return ""
	}
	r, err := registry.ParseRef(n.Ref)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(r.Repo(), registry.Scheme) + "@" + n.Digest
}

func argDir(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return "."
}

func printTree(w io.Writer, n *resolve.Node, indent string) {
	if n.Parent == nil {
		fmt.Fprintf(w, "%s\n", describeNode(n))
	}
	for i, a := range n.Aliases {
		c := n.Deps[a]
		branch, next := "├── ", "│   "
		if i == len(n.Aliases)-1 {
			branch, next = "└── ", "    "
		}
		fmt.Fprintf(w, "%s%s%s %s\n", indent, branch, a, describeNode(c))
		printTree(w, c, indent+next)
	}
}

func describeNode(n *resolve.Node) string {
	m := n.Manifest()
	s := m.Metadata.Name + "@" + m.Metadata.Version
	if m.Spec.Type == "library" {
		s += " (library)"
	}
	if n.IsChart() {
		s += " (Helm chart)"
	}
	switch {
	case n.RepoRef != "":
		s += " " + n.RepoRef + " " + n.Digest
	case n.Ref != "":
		r, _ := registry.ParseRef(n.Ref)
		s += " " + r.Repo() + "@" + n.Digest
	case n.Pkg.Dir != "" && n.Parent != nil:
		rel, err := filepath.Rel(n.Parent.Pkg.Dir, n.Pkg.Dir)
		if err != nil {
			rel = n.Pkg.Dir
		}
		s += " path " + filepath.ToSlash(rel)
	}
	return s
}

func newPullCmd(g *globals) *cobra.Command {
	var (
		dest, version string
		untar         bool
	)
	cmd := &cobra.Command{
		Use:   "pull <oci-ref>",
		Short: "Download a package",
		Example: `  piri pull oci://ghcr.io/acme/myapp:1.4.0
  piri pull oci://ghcr.io/acme/myapp --version ^1.4 --untar -d vendor/`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			p, data, err := fetchPackage(ctx, g, args[0], version)
			if err != nil {
				return err
			}
			m := p.Manifest.Metadata
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
			if !untar {
				out := filepath.Join(dest, archive.FileName(m.Name, m.Version))
				if err := os.WriteFile(out, data, 0o644); err != nil {
					return err
				}
				fmt.Fprintf(g.out, "%s\n%s\n", out, p.Ref)
				return nil
			}
			out := filepath.Join(dest, m.Name)
			if err := extractTo(data, out); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "%s\n%s\n", out, p.Ref)
			return nil
		},
	}
	cmd.Flags().StringVarP(&dest, "destination", "d", ".", "directory to write to")
	cmd.Flags().BoolVar(&untar, "untar", false, "extract the package into <destination>/<name>")
	cmd.Flags().StringVar(&version, "version", "", "version constraint for a reference without a tag (e.g. ^1.4)")
	return cmd
}

// fetchPackage pins a reference and fetches its manifest, config and code.
func fetchPackage(ctx context.Context, g *globals, ref, version string) (*registry.Package, []byte, error) {
	s, err := g.store()
	if err != nil {
		return nil, nil, err
	}
	p, err := pinPackage(ctx, s, ref, version)
	if err != nil {
		return nil, nil, err
	}
	_, data, err := s.Files(ctx, p)
	return p, data, err
}

// pinPackage resolves a reference (tag, digest or --version) and fetches
// its manifest and config.
func pinPackage(ctx context.Context, s *registry.Store, ref, version string) (*registry.Package, error) {
	r, err := registry.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	switch {
	case version != "" && (r.Tag != "" || r.Digest != ""):
		return nil, fmt.Errorf("%s: give a tag or --version, not both", ref)
	case version != "":
		r, _, err = s.ResolveVersion(ctx, r, version)
	default:
		r, err = s.Pin(ctx, r)
	}
	if err != nil {
		return nil, err
	}
	return s.Package(ctx, r)
}

// extractTo writes an archive's files into a new directory.
func extractTo(data []byte, dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists", dir)
	}
	fsys, err := archive.Extract(data)
	if err != nil {
		return err
	}
	for _, f := range fsys.Files() {
		body, err := readAll(fsys, f)
		if err != nil {
			return err
		}
		st, _ := fsStat(fsys, f)
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, body, st); err != nil {
			return err
		}
	}
	return nil
}

func newLoginCmd(g *globals) *cobra.Command {
	var (
		user, password string
		passwordStdin  bool
	)
	cmd := &cobra.Command{
		Use:     "login <registry>",
		Short:   "Store registry credentials",
		Example: `  echo $GITHUB_TOKEN | piri login ghcr.io -u USER --password-stdin`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			host := strings.TrimPrefix(args[0], registry.Scheme)
			if passwordStdin {
				if password != "" {
					return errors.New("--password and --password-stdin are mutually exclusive")
				}
				b, err := io.ReadAll(io.LimitReader(g.in, 1<<20))
				if err != nil {
					return err
				}
				password = strings.TrimRight(string(b), "\r\n")
			}
			if user == "" || password == "" {
				return errors.New("--username and a password (--password-stdin) are required")
			}
			s, err := g.store()
			if err != nil {
				return err
			}
			if err := s.Client.Login(cmd.Context(), host, user, password); err != nil {
				return fmt.Errorf("login to %s: %v", host, err)
			}
			fmt.Fprintf(g.out, "logged in to %s\n", host)
			return nil
		},
	}
	cmd.Flags().StringVarP(&user, "username", "u", "", "registry username")
	cmd.Flags().StringVarP(&password, "password", "p", "", "registry password or token (prefer --password-stdin)")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the password from stdin")
	return cmd
}

func newLogoutCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "logout <registry>",
		Short: "Remove stored registry credentials",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := g.store()
			if err != nil {
				return err
			}
			host := strings.TrimPrefix(args[0], registry.Scheme)
			if err := s.Client.Logout(cmd.Context(), host); err != nil {
				return err
			}
			fmt.Fprintf(g.out, "logged out of %s\n", host)
			return nil
		},
	}
}

func readAll(fsys fs.FS, name string) ([]byte, error) { return fs.ReadFile(fsys, name) }

func fsStat(fsys fs.FS, name string) (os.FileMode, error) {
	st, err := fs.Stat(fsys, name)
	if err != nil {
		return 0o644, err
	}
	return st.Mode().Perm(), nil
}
