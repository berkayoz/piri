package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/cobra"

	"piri.dev/piri/internal/version"
	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/manifest"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/render"
	"piri.dev/piri/pkg/resolve"
	"piri.dev/piri/pkg/trust"
)

type signFlags struct {
	sign          bool
	key           string
	identityToken string
	tlogUpload    bool
}

func (f *signFlags) register(cmd *cobra.Command) {
	fs := cmd.Flags()
	fs.BoolVar(&f.sign, "sign", false, "sign the package with Sigstore (keyless unless --key)")
	fs.StringVar(&f.key, "key", "", "sign with this private key (cosign key, password in $COSIGN_PASSWORD, or PEM)")
	fs.StringVar(&f.identityToken, "identity-token", "", "OIDC token for keyless signing (default: $SIGSTORE_ID_TOKEN, GitHub Actions, or a browser login)")
	fs.BoolVar(&f.tlogUpload, "tlog-upload", true, "record key signatures in the Rekor transparency log (keyless signatures always are)")
}

func newPushCmd(g *globals) *cobra.Command {
	var (
		force bool
		sf    signFlags
	)
	cmd := &cobra.Command{
		Use:   "push <package-dir|archive> <oci-repo>",
		Short: "Lint, package and push a package to an OCI registry",
		Long: `Push a package as an OCI artifact to <oci-repo>/<name>:<version>.

push lints the package (errors fail the push), rejects path: dependencies,
and refuses to overwrite a tag that points to different content unless
--force: package versions are immutable. With --sign it signs the pushed
manifest with Sigstore and attaches the signature through the OCI
referrers API (compatible with cosign verify).`,
		Example: `  piri push ./myapp oci://ghcr.io/acme          # -> oci://ghcr.io/acme/myapp:1.4.0
  piri push ./myapp-1.4.0.piri.tgz oci://ghcr.io/acme --sign
  COSIGN_PASSWORD=... piri push ./myapp oci://ghcr.io/acme --sign --key cosign.key`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if sf.key != "" || sf.identityToken != "" {
				sf.sign = true
			}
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
			if !sf.sign {
				return nil
			}
			subject, err := s.Client.Resolve(ctx, pinned)
			if err != nil {
				return err
			}
			bd, err := g.signAndAttach(ctx, s, pinned, subject, &sf)
			if err != nil {
				return fmt.Errorf("%s was pushed, but signing failed: %w", pinned, err)
			}
			fmt.Fprintf(g.out, "signed %s (signature %s)\n", pinned, bd.Digest)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite a tag that points to different content")
	sf.register(cmd)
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

func (g *globals) sigstore() *trust.Sigstore {
	dir := g.cacheDir
	if dir == "" {
		if s, err := g.store(); err == nil {
			dir = s.Cache.Dir
		}
	}
	if dir == "" {
		return &trust.Sigstore{}
	}
	return &trust.Sigstore{TUFCacheDir: trust.CacheDir(dir)}
}

func (g *globals) signAndAttach(ctx context.Context, s *registry.Store, ref registry.Ref, subject ocispec.Descriptor, sf *signFlags) (ocispec.Descriptor, error) {
	opts := trust.SignOptions{Sigstore: g.sigstore(), TransparencyLog: sf.tlogUpload, UserAgent: "piri/" + version.Version}
	if sf.key != "" {
		k, err := trust.LoadPrivateKey(sf.key)
		if err != nil {
			return ocispec.Descriptor{}, err
		}
		opts.Key = k
	} else {
		tok, err := trust.IdentityToken(ctx, sf.identityToken, isTerminal(g.in))
		if err != nil {
			return ocispec.Descriptor{}, err
		}
		opts.IdentityToken = tok
	}
	b, err := trust.Sign(ctx, subject.Digest.String(), opts)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	return trust.Attach(ctx, s.Client, ref, subject, b)
}

func isTerminal(r any) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// verifyHook returns a resolver hook that checks every package from a
// registry against the trust policy, and records the results.
func (g *globals) verifyHook(results *[]*trust.Result) (func(context.Context, *resolve.Node, *registry.Package) error, error) {
	pol, err := trust.Load(g.trustPolicy)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, n *resolve.Node, p *registry.Package) error {
		s, err := g.store()
		if err != nil {
			return err
		}
		v := &trust.Verifier{Policy: pol, Client: s.Client, Sigstore: g.sigstore()}
		subject := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digestOf(p), Size: int64(len(p.Raw))}
		res, err := v.Verify(ctx, p.Ref, subject)
		if err != nil {
			return err
		}
		if results != nil {
			*results = append(*results, res)
		}
		return nil
	}, nil
}

// enableVerify turns on signature verification for the shared resolver.
func (g *globals) enableVerify() error {
	hook, err := g.verifyHook(nil)
	if err != nil {
		return err
	}
	g.resolver().Verify = hook
	return nil
}

func newVerifyCmd(g *globals) *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:   "verify <package>",
		Short: "Verify the signatures of a package and its dependencies against the trust policy",
		Long: `Verify a package (an oci:// reference, or a local package whose OCI
dependencies are checked) and every dependency in its lockfile against the
trust policy (--trust-policy, default ~/.config/piri/trust.yaml).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var results []*trust.Result
			hook, err := g.verifyHook(&results)
			if err != nil {
				return err
			}
			r := g.resolver()
			r.Verify, r.Version = hook, version
			tree, err := r.Resolve(cmd.Context(), args[0])
			if err != nil {
				if errors.Is(err, trust.ErrNotVerified) {
					return &exitError{code: ExitError, err: err}
				}
				return err
			}
			tree.Close()
			for _, res := range results {
				fmt.Fprintln(g.out, res)
			}
			if len(results) == 0 {
				fmt.Fprintln(g.out, "no packages from a registry to verify")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "version constraint for a reference without a tag")
	return cmd
}

func digestOf(p *registry.Package) digest.Digest { return digest.Digest(p.Digest()) }
