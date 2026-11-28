package trust

import (
	"context"
	"crypto"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/sign"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"google.golang.org/protobuf/encoding/protojson"

	"piri.dev/piri/pkg/registry"
)

// Formats shared with cosign v3.
const (
	// BundleMediaType is the media type of Sigstore bundle v0.3 JSON, used
	// as the referrer's artifact type and its layer's media type.
	BundleMediaType = "application/vnd.dev.sigstore.bundle.v0.3+json"
	// SignPredicateType is cosign's predicate type for signatures.
	SignPredicateType = "https://sigstore.dev/cosign/sign/v1"
	statementType     = "https://in-toto.io/Statement/v1"
	inTotoPayloadType = "application/vnd.in-toto+json"
	emptyConfigType   = "application/vnd.oci.image.config.v1+json"

	annotationBundleContent   = "dev.sigstore.bundle.content"
	annotationBundlePredicate = "dev.sigstore.bundle.predicateType"
	maxBundleSize             = 1 << 20
)

// Statement returns the in-toto statement a signature signs: the manifest
// digest as subject, with cosign's signature predicate.
func Statement(manifestDigest string) ([]byte, error) {
	d, err := digest.Parse(manifestDigest)
	if err != nil {
		return nil, err
	}
	if _, err := hex.DecodeString(d.Encoded()); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"_type":         statementType,
		"subject":       []any{map[string]any{"digest": map[string]string{d.Algorithm().String(): d.Encoded()}}},
		"predicateType": SignPredicateType,
		"predicate":     map[string]any{},
	})
}

// Sigstore locates a Sigstore instance: its trusted root and its signing
// config (Fulcio, Rekor and timestamp authority URLs).
type Sigstore struct {
	// TUFCacheDir caches Sigstore's TUF metadata (default: the TUF
	// library's default, ~/.sigstore).
	TUFCacheDir string
	// TrustedRoot and SigningConfig override what's fetched through TUF.
	TrustedRoot   root.TrustedMaterial
	SigningConfig *root.SigningConfig
	// KeylessOptions override the checks for keyless signatures (default:
	// an SCT, a transparency log entry and an observer timestamp, as cosign).
	KeylessOptions []verify.VerifierOption
}

func (s *Sigstore) tufClient() (*tuf.Client, error) {
	opts := tuf.DefaultOptions()
	if s.TUFCacheDir != "" {
		opts = opts.WithCachePath(s.TUFCacheDir)
	}
	c, err := tuf.New(opts)
	if err != nil {
		return nil, fmt.Errorf("Sigstore TUF repository: %v", err)
	}
	return c, nil
}

func (s *Sigstore) load(needSigning bool) error {
	if s.TrustedRoot != nil && (s.SigningConfig != nil || !needSigning) {
		return nil
	}
	c, err := s.tufClient()
	if err != nil {
		return err
	}
	if s.TrustedRoot == nil {
		tr, err := root.GetTrustedRoot(c)
		if err != nil {
			return fmt.Errorf("Sigstore trusted root: %v", err)
		}
		s.TrustedRoot = tr
	}
	if needSigning && s.SigningConfig == nil {
		if s.SigningConfig, err = root.GetSigningConfig(c); err != nil {
			return fmt.Errorf("Sigstore signing config: %v", err)
		}
	}
	return nil
}

// CacheDir is the TUF cache directory under a piri cache directory.
func CacheDir(piriCache string) string { return filepath.Join(piriCache, "sigstore-tuf") }

// SignOptions configure Sign.
type SignOptions struct {
	// Key signs with a long-lived key. Nil means keyless: an ephemeral key
	// with a Fulcio certificate for IdentityToken.
	Key crypto.Signer
	// IdentityToken is the OIDC token for keyless signing.
	IdentityToken string
	// TransparencyLog uploads the signature to Rekor. Keyless signing
	// always does.
	TransparencyLog bool
	Sigstore        *Sigstore
	UserAgent       string
}

// Sign signs a package manifest digest and returns the Sigstore bundle JSON.
func Sign(ctx context.Context, manifestDigest string, opts SignOptions) ([]byte, error) {
	stmt, err := Statement(manifestDigest)
	if err != nil {
		return nil, err
	}
	content := &sign.DSSEData{Data: stmt, PayloadType: inTotoPayloadType}
	keyless := opts.Key == nil
	needServices := keyless || opts.TransparencyLog
	ss := opts.Sigstore
	if ss == nil {
		ss = &Sigstore{}
	}
	bo := sign.BundleOptions{Context: ctx}
	var kp sign.Keypair
	if keyless {
		if opts.IdentityToken == "" {
			return nil, fmt.Errorf("keyless signing needs an OIDC identity token")
		}
		if kp, err = sign.NewEphemeralKeypair(nil); err != nil {
			return nil, err
		}
	} else {
		k, err := newKeyPair(opts.Key)
		if err != nil {
			return nil, err
		}
		kp = k
	}
	if needServices {
		if err := ss.load(true); err != nil {
			return nil, err
		}
		bo.TrustedRoot = ss.TrustedRoot
		now := time.Now()
		if keyless {
			fs, err := root.SelectService(ss.SigningConfig.FulcioCertificateAuthorityURLs(), sign.FulcioAPIVersions, now)
			if err != nil {
				return nil, fmt.Errorf("Fulcio: %v", err)
			}
			bo.CertificateProvider = sign.NewFulcio(&sign.FulcioOptions{BaseURL: fs.URL, Retries: 1, UserAgent: opts.UserAgent})
			bo.CertificateProviderOptions = &sign.CertificateProviderOptions{IDToken: opts.IdentityToken}
		}
		tsas, err := root.SelectServices(ss.SigningConfig.TimestampAuthorityURLs(), ss.SigningConfig.TimestampAuthorityURLsConfig(), sign.TimestampAuthorityAPIVersions, now)
		if err == nil {
			for _, t := range tsas {
				bo.TimestampAuthorities = append(bo.TimestampAuthorities, sign.NewTimestampAuthority(&sign.TimestampAuthorityOptions{URL: t.URL, Retries: 1, UserAgent: opts.UserAgent}))
			}
		}
		logs, err := root.SelectServices(ss.SigningConfig.RekorLogURLs(), ss.SigningConfig.RekorLogURLsConfig(), sign.RekorAPIVersions, now)
		if err != nil {
			return nil, fmt.Errorf("Rekor: %v", err)
		}
		for _, l := range logs {
			bo.TransparencyLogs = append(bo.TransparencyLogs, sign.NewRekor(&sign.RekorOptions{BaseURL: l.URL, Retries: 1, Version: l.MajorAPIVersion, UserAgent: opts.UserAgent}))
		}
	}
	b, err := sign.Bundle(content, kp, bo)
	if err != nil {
		return nil, fmt.Errorf("signing: %v", err)
	}
	return protojson.Marshal(b)
}

// Attach stores a bundle as a referrer of the signed package manifest, the
// way cosign v3 does (an empty config, one bundle layer, the cosign
// annotations).
func Attach(ctx context.Context, c *registry.Client, ref registry.Ref, subject ocispec.Descriptor, bundleJSON []byte) (ocispec.Descriptor, error) {
	cfg := []byte("{}")
	cfgDesc := ocispec.Descriptor{MediaType: emptyConfigType, Digest: digest.FromBytes(cfg), Size: int64(len(cfg))}
	ld := digest.FromBytes(bundleJSON)
	layer := ocispec.Descriptor{
		MediaType:   BundleMediaType,
		Digest:      ld,
		Size:        int64(len(bundleJSON)),
		Annotations: map[string]string{ocispec.AnnotationTitle: ld.Algorithm().String() + "-" + ld.Encoded() + ".sigstore.json"},
	}
	m := ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: BundleMediaType,
		Config:       cfgDesc,
		Layers:       []ocispec.Descriptor{layer},
		Subject:      &ocispec.Descriptor{MediaType: subject.MediaType, Digest: subject.Digest, Size: subject.Size},
		Annotations: map[string]string{
			ocispec.AnnotationCreated: time.Now().UTC().Format(time.RFC3339),
			annotationBundleContent:   "dsse-envelope",
			annotationBundlePredicate: SignPredicateType,
		},
	}
	data, err := json.Marshal(m)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	blobs := map[digest.Digest][]byte{cfgDesc.Digest: cfg, ld: bundleJSON}
	return c.PushManifest(ctx, ref, ocispec.MediaTypeImageManifest, data, blobs, []ocispec.Descriptor{cfgDesc, layer}, "")
}

// isBundleType reports whether a media type is a Sigstore bundle.
func isBundleType(mt string) bool {
	return strings.HasPrefix(mt, "application/vnd.dev.sigstore.bundle")
}
