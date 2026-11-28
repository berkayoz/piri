package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/render"
)

func newPushCmd(g *globals) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "push <package-dir|archive> <oci-repo>",
		Short: "Lint, package and push a package to an OCI registry",
		Long: `Push a package as an OCI artifact to <oci-repo>/<name>:<version>.

push lints the package (errors fail the push), rejects path: dependencies,
and refuses to overwrite a tag that points to different content unless
--force: package versions are immutable. It prints the pinned reference
(repo@sha256:...); sign that digest with cosign, which attaches the
signature through the OCI referrers API:

  cosign sign ghcr.io/acme/myapp@sha256:...`,
		Example: `  piri push ./myapp oci://ghcr.io/acme          # -> oci://ghcr.io/acme/myapp:1.4.0
  piri push ./myapp-1.4.0.piri.tgz oci://ghcr.io/acme`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			target, err := registry.ParseRef(args[1])
			if err != nil {
				return err
			}
			if target.Tag != "" || target.Digest != "" {
				return fmt.Errorf("%s: give the repository to push into, without a tag; the tag is the package version", args[1])
			}
			in, dir, cleanup, err := g.pushInput(args[0])
			if err != nil {
				return err
			}
			defer cleanup()
			m, err := manifest.Parse(in.ManifestYAML)
			if err != nil {
				return err
			}
			for _, d := range m.Spec.Dependencies {
				if d.Path != "" {
					return fmt.Errorf("%s: dependency %q uses path: %s; published packages can only depend on OCI packages (ref:)", manifest.FileName, d.Name, d.Path)
				}
			}
			// docs/03: push runs lint and fails on errors.
			r := lintPackage(g, &renderFlags{}, dir)
			if len(r.errors) > 0 {
				for _, d := range groupByVersion(r.errors) {
					fmt.Fprintln(g.err, d.Format())
				}
				return fmt.Errorf("push: lint reported %d error(s)", len(r.errors))
			}
			if err := g.completeInput(ctx, &in, dir, m); err != nil {
				return err
			}
			art, err := registry.Build(in)
			if err != nil {
				return err
			}
			s, err := g.store()
			if err != nil {
				return err
			}
			ref := target.Child(m.Metadata.Name).WithTag(registry.TagForVersion(m.Metadata.Version))
			pinned, existed, err := s.Push(ctx, ref, art, force)
			if err != nil {
				return err
			}
			if existed {
				fmt.Fprintf(g.out, "%s is already pushed with this content\n", pinned)
			} else {
				fmt.Fprintf(g.out, "pushed %s\n", pinned)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite a tag that points to different content")
	return cmd
}

// pushInput reads what a push publishes from a directory or an archive.
// It returns the directory lint runs on (an archive is extracted to a
// temporary one).
func (g *globals) pushInput(src string) (registry.Input, string, func(), error) {
	nop := func() {}
	if !archive.IsArchive(src) {
		a, _, err := buildArchive(src)
		if err != nil {
			return registry.Input{}, "", nop, err
		}
		man, err := os.ReadFile(filepath.Join(src, manifest.FileName))
		if err != nil {
			return registry.Input{}, "", nop, err
		}
		return registry.Input{Archive: a, ManifestYAML: man}, src, nop, nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return registry.Input{}, "", nop, err
	}
	tmp, err := os.MkdirTemp("", "piri-push-")
	if err != nil {
		return registry.Input{}, "", nop, err
	}
	cleanup := func() { os.RemoveAll(tmp) }
	dir := filepath.Join(tmp, "pkg")
	if err := extractTo(data, dir); err != nil {
		cleanup()
		return registry.Input{}, "", nop, fmt.Errorf("%s: %v", src, err)
	}
	man, err := os.ReadFile(filepath.Join(dir, manifest.FileName))
	if err != nil {
		cleanup()
		return registry.Input{}, "", nop, fmt.Errorf("%s: %v", src, err)
	}
	a := &archive.Archive{Data: data, Digest: archive.Digest(data)}
	return registry.Input{Archive: a, ManifestYAML: man}, dir, cleanup, nil
}

// completeInput adds the lockfile, the exported schema, the README and the
// creation time.
func (g *globals) completeInput(ctx context.Context, in *registry.Input, dir string, m *manifest.Manifest) error {
	// The lockfile must be current and every dependency fetchable.
	tree, err := g.resolver().Resolve(ctx, dir)
	if err != nil {
		return err
	}
	tree.Close()
	if in.Lock, err = lock.Read(dir); err != nil {
		return err
	}
	if m.Spec.Type == manifest.TypeApplication {
		req := render.Request{Context: ctx, Package: dir, Resolver: g.resolver()}
		prof, err := render.ResolveProfile(m, req)
		if err != nil {
			return err
		}
		if in.Schema, err = render.ExportSchema(req); err != nil {
			return err
		}
		in.SchemaKubeVersion = prof.Version.String()
	}
	if b, err := os.ReadFile(filepath.Join(dir, "README.md")); err == nil {
		in.Readme = b
	}
	in.Created = time.Now()
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("SOURCE_DATE_EPOCH=%q is not a Unix timestamp", s)
		}
		in.Created = time.Unix(n, 0)
	}
	return nil
}
