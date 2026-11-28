package trust

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/sigstore/sigstore/pkg/signature"

	"piri.dev/piri/pkg/registry"
)

// Verifier checks package signatures against a trust policy.
type Verifier struct {
	Policy   *Policy
	Client   *registry.Client
	Sigstore *Sigstore
}

// Result is the outcome of verifying one package.
type Result struct {
	Ref  registry.Ref
	Rule *Rule
	// Verified is true when a signature satisfied the rule.
	Verified bool
	// Signer describes who signed ("key keys/acme.pub", or the
	// certificate's issuer and subject).
	Signer string
}

// Required reports whether the trust policy requires a signature.
func (r *Result) Required() bool { return r.Rule.RequiresSignature() }

// String summarizes the result.
func (r *Result) String() string {
	switch {
	case r.Verified:
		return fmt.Sprintf("%s: verified, signed by %s (%s)", r.Ref, r.Signer, r.Rule.Describe())
	case r.Rule == nil:
		return fmt.Sprintf("%s: no trust policy rule matches; unsigned packages are allowed", r.Ref)
	}
	return fmt.Sprintf("%s: signature not required by %s", r.Ref, r.Rule.Describe())
}

// ErrNotVerified wraps every verification failure.
var ErrNotVerified = errors.New("signature verification failed")

var errNotBundle = errors.New("referrer is not a Sigstore bundle")

// maybeBundle filters referrers by what the referrers API reports: a
// bundle artifact type, cosign's annotation, or the config media type that
// registries without artifactType support report instead (an empty config,
// as cosign versions write it).
func maybeBundle(d ocispec.Descriptor) bool {
	switch {
	case isBundleType(d.ArtifactType), d.Annotations[annotationBundleContent] != "":
		return true
	case d.ArtifactType == "", d.ArtifactType == emptyConfigType, d.ArtifactType == ocispec.MediaTypeEmptyJSON:
		return true
	}
	return false
}

// maxReferrers bounds the referrers examined per package.
const maxReferrers = 32

// Verify checks a pinned package reference against the rule that matches
// it. It returns an error wrapping ErrNotVerified when the rule requires a
// signature and no attached signature satisfies it.
func (v *Verifier) Verify(ctx context.Context, ref registry.Ref, subject ocispec.Descriptor) (*Result, error) {
	rule := v.Policy.Match(ref.Repo())
	res := &Result{Ref: ref, Rule: rule}
	if !rule.RequiresSignature() {
		return res, nil
	}
	fail := func(format string, args ...any) (*Result, error) {
		return nil, fmt.Errorf("%s: %w: %s", ref, ErrNotVerified, fmt.Sprintf(format, args...))
	}
	sev, pol, signer, err := v.verifier(rule, subject.Digest)
	if err != nil {
		return fail("%v", err)
	}
	refs, err := v.Client.Referrers(ctx, ref, subject, "")
	if err != nil {
		return nil, err
	}
	// Like cosign, look at every referrer: registries that predate OCI 1.1
	// report the config media type instead of the manifest's artifactType.
	var reasons []string
	checked := 0
	for _, d := range refs {
		if !maybeBundle(d) {
			continue
		}
		if checked++; checked > maxReferrers {
			reasons = append(reasons, fmt.Sprintf("stopped after %d referrers", maxReferrers))
			break
		}
		b, err := v.fetchBundle(ctx, ref, d)
		if errors.Is(err, errNotBundle) {
			checked--
			continue
		}
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", d.Digest, err))
			continue
		}
		vr, err := sev.Verify(b, pol)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", d.Digest, err))
			continue
		}
		if vr.Statement == nil || vr.Statement.PredicateType != SignPredicateType {
			reasons = append(reasons, fmt.Sprintf("%s: not a signature (predicate type %q)", d.Digest, predicateType(vr)))
			continue
		}
		res.Verified = true
		res.Signer = signer
		if vr.Signature != nil && vr.Signature.Certificate != nil {
			c := vr.Signature.Certificate
			res.Signer = fmt.Sprintf("%s (issuer %s)", c.SubjectAlternativeName, c.Issuer)
		}
		return res, nil
	}
	if len(reasons) == 0 {
		return fail("no signature is attached (%s requires one)", rule.Describe())
	}
	return fail("no attached signature satisfies %s:\n  %s", rule.Describe(), strings.Join(reasons, "\n  "))
}

func predicateType(vr *verify.VerificationResult) string {
	if vr.Statement == nil {
		return ""
	}
	return vr.Statement.PredicateType
}

// verifier builds the sigstore-go verifier and policy for a rule.
func (v *Verifier) verifier(rule *Rule, subject digest.Digest) (*verify.Verifier, verify.PolicyBuilder, string, error) {
	raw, err := hex.DecodeString(subject.Encoded())
	if err != nil {
		return nil, verify.PolicyBuilder{}, "", err
	}
	artifact := verify.WithArtifactDigest(subject.Algorithm().String(), raw)
	ss := v.Sigstore
	if ss == nil {
		ss = &Sigstore{}
	}
	if v.Policy.TrustedRoot != "" && ss.TrustedRoot == nil {
		tr, err := root.NewTrustedRootFromPath(v.Policy.path(v.Policy.TrustedRoot))
		if err != nil {
			return nil, verify.PolicyBuilder{}, "", fmt.Errorf("trustedRoot: %v", err)
		}
		ss.TrustedRoot = tr
	}
	if rule.Key != "" {
		file := v.Policy.path(rule.Key)
		pub, err := LoadPublicKey(file)
		if err != nil {
			return nil, verify.PolicyBuilder{}, "", err
		}
		alg, err := algorithm(pub)
		if err != nil {
			return nil, verify.PolicyBuilder{}, "", err
		}
		details, err := signature.GetAlgorithmDetails(alg)
		if err != nil {
			return nil, verify.PolicyBuilder{}, "", err
		}
		sv, err := signature.LoadVerifier(pub, details.GetHashType())
		if err != nil {
			return nil, verify.PolicyBuilder{}, "", err
		}
		key := root.NewExpiringKey(sv, time.Time{}, time.Time{})
		var tm root.TrustedMaterial = root.NewTrustedPublicKeyMaterial(func(string) (root.TimeConstrainedVerifier, error) { return key, nil })
		opts := []verify.VerifierOption{verify.WithNoObserverTimestamps()}
		if rule.TransparencyLog {
			if err := ss.load(false); err != nil {
				return nil, verify.PolicyBuilder{}, "", err
			}
			tm = root.TrustedMaterialCollection{tm, ss.TrustedRoot}
			opts = []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithIntegratedTimestamps(1)}
		}
		sev, err := verify.NewVerifier(tm, opts...)
		if err != nil {
			return nil, verify.PolicyBuilder{}, "", err
		}
		return sev, verify.NewPolicy(artifact, verify.WithKey()), "key " + rule.Key, nil
	}
	if err := ss.load(false); err != nil {
		return nil, verify.PolicyBuilder{}, "", err
	}
	id, err := identity(rule.Keyless)
	if err != nil {
		return nil, verify.PolicyBuilder{}, "", err
	}
	opts := ss.KeylessOptions
	if opts == nil {
		opts = []verify.VerifierOption{verify.WithSignedCertificateTimestamps(1), verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1)}
	}
	sev, err := verify.NewVerifier(ss.TrustedRoot, opts...)
	if err != nil {
		return nil, verify.PolicyBuilder{}, "", err
	}
	return sev, verify.NewPolicy(artifact, verify.WithCertificateIdentity(id)), "", nil
}

// identity turns a keyless rule's issuer and subject (with * globs) into a
// certificate identity.
func identity(k *Keyless) (verify.CertificateIdentity, error) {
	exactOrRegexp := func(s string) (string, string) {
		if strings.Contains(s, "*") {
			return "", Glob(s).String()
		}
		return s, ""
	}
	iss, issRe := exactOrRegexp(k.Issuer)
	san, sanRe := exactOrRegexp(k.Subject)
	return verify.NewShortCertificateIdentity(iss, issRe, san, sanRe)
}

// fetchBundle reads the Sigstore bundle in a referrer manifest.
func (v *Verifier) fetchBundle(ctx context.Context, ref registry.Ref, d ocispec.Descriptor) (*bundle.Bundle, error) {
	raw, err := v.Client.FetchManifest(ctx, ref, d)
	if err != nil {
		return nil, err
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("bad referrer manifest: %v", err)
	}
	if len(m.Layers) != 1 || !isBundleType(m.Layers[0].MediaType) {
		return nil, errNotBundle
	}
	if m.Layers[0].Size > maxBundleSize {
		return nil, fmt.Errorf("bundle is larger than %d KiB", maxBundleSize>>10)
	}
	data, err := v.Client.FetchBlob(ctx, ref, m.Layers[0])
	if err != nil {
		return nil, err
	}
	var b bundle.Bundle
	if err := b.UnmarshalJSON(data); err != nil {
		return nil, fmt.Errorf("bad bundle: %v", err)
	}
	return &b, nil
}
