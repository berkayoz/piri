package trust

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/secure-systems-lab/go-securesystemslib/encrypted"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/sigstore/sigstore/pkg/cryptoutils"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/registry/registrytest"
)

func TestPolicyParse(t *testing.T) {
	p, err := Parse([]byte(`apiVersion: piri.dev/v1alpha1
kind: TrustPolicy
rules:
  - match: oci://ghcr.io/acme/*
    keyless:
      issuer: https://token.actions.githubusercontent.com
      subject: https://github.com/acme/*/.github/workflows/release.yml@refs/tags/*
  - match: oci://ghcr.io/piri-pkgs/*
    key: ./keys/piri-pkgs.pub
  - match: "*"
    require: false
`))
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]int{
		"oci://ghcr.io/acme/myapp":      0,
		"oci://ghcr.io/acme/team/myapp": 0,
		"oci://ghcr.io/piri-pkgs/redis": 1,
		"oci://docker.io/x/y":           2,
	} {
		if r := p.Match(repo); r != &p.Rules[want] {
			t.Errorf("Match(%s) = %v, want rule %d", repo, r, want)
		}
	}
	if !p.Rules[0].RequiresSignature() || p.Rules[2].RequiresSignature() {
		t.Error("RequiresSignature")
	}
	for _, bad := range []string{
		"apiVersion: piri.dev/v1alpha1\nkind: Other\n",
		"apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - key: k.pub\n",
		"apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - match: x\n    require: true\n",
		"apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - match: x\n    key: k.pub\n    require: false\n",
		"apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - match: x\n    keyless: {issuer: i}\n",
		"apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - match: x\n    require: false\n    transparencyLog: true\n",
		"apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - match: x\n    keys: k.pub\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestLoadDefaultMissing(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	p, err := Load("")
	if err != nil || len(p.Rules) != 0 {
		t.Fatalf("Load default = %+v, %v", p, err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("missing explicit file accepted")
	}
}

func TestPrivateKeyFormats(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	plain := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if _, err := ParsePrivateKey(plain, nil); err != nil {
		t.Fatalf("PKCS8: %v", err)
	}
	// cosign's format: PKCS #8 encrypted with scrypt + secretbox.
	enc, err := encrypted.Encrypt(der, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	cosignKey := pem.EncodeToMemory(&pem.Block{Type: sigstorePrivateKeyType, Bytes: enc})
	if _, err := ParsePrivateKey(cosignKey, []byte("hunter2")); err != nil {
		t.Fatalf("cosign key: %v", err)
	}
	if _, err := ParsePrivateKey(cosignKey, []byte("wrong")); err == nil || !strings.Contains(err.Error(), PasswordEnv) {
		t.Fatalf("wrong password: %v", err)
	}
}

// pushed publishes a tiny package and returns its pinned ref and descriptor.
func pushed(t *testing.T, s *registry.Store, host, body string) (registry.Ref, ocispec.Descriptor) {
	t.Helper()
	dir := t.TempDir()
	man := "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: demo\n  version: 1.0.0\nspec:\n  type: library\n"
	os.WriteFile(filepath.Join(dir, "piri.yaml"), []byte(man), 0o644)
	os.WriteFile(filepath.Join(dir, "lib.star"), []byte(body), 0o644)
	pkg, _ := pkgsrc.Open(dir)
	defer pkg.Close()
	a, _ := archive.Build(pkg, archive.Options{})
	art, err := registry.Build(registry.Input{Archive: a, ManifestYAML: []byte(man), Created: time.Unix(0, 0)})
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := registry.ParseRef("oci://" + host + "/acme/demo:1.0.0")
	pinned, _, err := s.Push(context.Background(), ref, art, true)
	if err != nil {
		t.Fatal(err)
	}
	return pinned, art.Descriptor
}

func writeKey(t *testing.T, dir, name string) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub, _ := cryptoutils.MarshalPublicKeyToPEM(k.Public())
	p := filepath.Join(dir, name)
	os.WriteFile(p, pub, 0o644)
	return k, p
}

func TestKeySignAttachVerify(t *testing.T) {
	ctx := context.Background()
	host := registrytest.Start(t)
	s, err := registry.NewStore(t.TempDir(), registry.Options{PlainHTTP: []string{host}, ConfigFile: filepath.Join(t.TempDir(), "c.json")})
	if err != nil {
		t.Fatal(err)
	}
	ref, desc := pushed(t, s, host, "x = 1\n")

	dir := t.TempDir()
	key, _ := writeKey(t, dir, "acme.pub")
	_, _ = writeKey(t, dir, "other.pub")
	os.WriteFile(filepath.Join(dir, "trust.yaml"), []byte(`apiVersion: piri.dev/v1alpha1
kind: TrustPolicy
rules:
  - match: oci://`+host+`/acme/*
    key: acme.pub
  - match: oci://`+host+`/other/*
    key: other.pub
  - match: "*"
    require: false
`), 0o644)
	pol, err := Load(filepath.Join(dir, "trust.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	v := &Verifier{Policy: pol, Client: s.Client}

	// Unsigned: fails.
	if _, err := v.Verify(ctx, ref, desc); !errors.Is(err, ErrNotVerified) || !strings.Contains(err.Error(), "no signature is attached") {
		t.Fatalf("unsigned: %v", err)
	}

	// A signature by another key: fails.
	stranger, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	b, err := Sign(ctx, desc.Digest.String(), SignOptions{Key: stranger})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(ctx, s.Client, ref, desc, b); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, ref, desc); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("stranger's signature accepted: %v", err)
	}

	// A signature by the right key over a different digest: fails.
	wrong, _ := Sign(ctx, digest.FromString("other").String(), SignOptions{Key: key})
	Attach(ctx, s.Client, ref, desc, wrong)
	if _, err := v.Verify(ctx, ref, desc); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("signature over another digest accepted: %v", err)
	}

	// The right signature: verifies.
	good, _ := Sign(ctx, desc.Digest.String(), SignOptions{Key: key})
	if _, err := Attach(ctx, s.Client, ref, desc, good); err != nil {
		t.Fatal(err)
	}
	res, err := v.Verify(ctx, ref, desc)
	if err != nil || !res.Verified || res.Signer != "key acme.pub" {
		t.Fatalf("verify: %+v %v", res, err)
	}

	// require: false and no rule: fine without checking.
	other, _ := registry.ParseRef("oci://docker.io/x/y@" + desc.Digest.String())
	res, err = v.Verify(ctx, other, desc)
	if err != nil || res.Verified || res.Required() {
		t.Fatalf("require false: %+v %v", res, err)
	}
}

func TestKeylessIdentity(t *testing.T) {
	vs, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	d := digest.FromString("package manifest")
	stmt, _ := Statement(d.String())
	const issuer = "https://token.actions.githubusercontent.com"
	const subject = "https://github.com/acme/app/.github/workflows/release.yml@refs/tags/v1.0.0"
	entity, err := vs.Attest(subject, issuer, stmt)
	if err != nil {
		t.Fatal(err)
	}
	// VirtualSigstore certificates carry no SCTs.
	v := &Verifier{Policy: &Policy{}, Sigstore: &Sigstore{TrustedRoot: vs, KeylessOptions: []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1)}}}
	for _, tc := range []struct {
		issuer, subject string
		ok              bool
	}{
		{issuer, "https://github.com/acme/*/.github/workflows/release.yml@refs/tags/*", true},
		{issuer, subject, true},
		{"https://*", "https://github.com/acme/*", true},
		{issuer, "https://github.com/evil/*", false},
		{"https://accounts.google.com", "*", false},
		{issuer, "https://github.com/acme/*/.github/workflows/other.yml@*", false},
	} {
		rule := &Rule{Match: "*", Keyless: &Keyless{Issuer: tc.issuer, Subject: tc.subject}}
		sev, pol, _, err := v.verifier(rule, d)
		if err != nil {
			t.Fatal(err)
		}
		_, err = sev.Verify(entity, pol)
		if (err == nil) != tc.ok {
			t.Errorf("issuer %s subject %s: err = %v, want ok=%v", tc.issuer, tc.subject, err, tc.ok)
		}
	}
	// The statement must be about this package's digest.
	rule := &Rule{Match: "*", Keyless: &Keyless{Issuer: issuer, Subject: subject}}
	sev, pol, _, _ := v.verifier(rule, digest.FromString("another package"))
	if _, err := sev.Verify(entity, pol); err == nil {
		t.Error("signature for another digest accepted")
	}
}
