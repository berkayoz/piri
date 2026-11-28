package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/secure-systems-lab/go-securesystemslib/encrypted"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/lock"
	"piri.dev/piri/pkg/pkgsrc"
	"piri.dev/piri/pkg/registry"
	"piri.dev/piri/pkg/registry/registrytest"
)

// ociEnv is a test registry plus isolated cache and credentials.
type ociEnv struct {
	t    *testing.T
	host string
	args []string // global flags for every command
}

func newOCIEnv(t *testing.T) *ociEnv {
	host := registrytest.Start(t)
	return &ociEnv{t: t, host: host, args: []string{
		"--plain-http", host,
		"--cache-dir", t.TempDir(),
		"--registry-config", filepath.Join(t.TempDir(), "config.json"),
	}}
}

func (e *ociEnv) run(args ...string) (string, string, int) {
	e.t.Helper()
	return run(e.t, append(append([]string{}, args...), e.args...)...)
}

func (e *ociEnv) ref(path string) string { return "oci://" + e.host + "/" + path }

// publish pushes a package directory with the library API (no lint, no
// schema layer), as an independent publisher would.
func (e *ociEnv) publish(dir, repo string) string {
	e.t.Helper()
	pkg, err := pkgsrc.Open(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	defer pkg.Close()
	a, err := archive.Build(pkg, archive.Options{})
	if err != nil {
		e.t.Fatal(err)
	}
	man, _ := os.ReadFile(filepath.Join(dir, "piri.yaml"))
	lf, err := lock.Read(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	art, err := registry.Build(registry.Input{Archive: a, ManifestYAML: man, Lock: lf, Created: time.Unix(0, 0)})
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := registry.NewStore(e.t.TempDir(), registry.Options{PlainHTTP: []string{e.host}, ConfigFile: filepath.Join(e.t.TempDir(), "c.json")})
	if err != nil {
		e.t.Fatal(err)
	}
	r, _ := registry.ParseRef(e.ref(repo) + ":" + pkg.Manifest.Metadata.Version)
	pinned, _, err := s.Push(context.Background(), r, art, false)
	if err != nil {
		e.t.Fatal(err)
	}
	return pinned.Digest
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func pkgYAML(name, version, typ, deps string) string {
	s := "apiVersion: piri.dev/v1alpha1\nkind: Package\nmetadata:\n  name: " + name + "\n  version: " + version + "\nspec:\n  type: " + typ + "\n"
	if deps != "" {
		s += "  dependencies:\n" + deps
	}
	return s
}

func TestOCIDependencies(t *testing.T) {
	e := newOCIEnv(t)
	root := t.TempDir()
	// common 1.0.0 and 1.1.0; greeter 2.0.0 depends on common ~1.0.
	for _, v := range []string{"1.0.0", "1.1.0"} {
		d := filepath.Join(root, "common-"+v)
		writeFiles(t, d, map[string]string{
			"piri.yaml": pkgYAML("common", v, "library", ""),
			"lib.star":  "def tag():\n    return \"common-" + v + "\"\n",
		})
		e.publish(d, "libs/common")
	}
	greeter := filepath.Join(root, "greeter")
	writeFiles(t, greeter, map[string]string{
		"piri.yaml": pkgYAML("greeter", "2.0.0", "library", "    - name: common\n      ref: "+e.ref("libs/common")+"\n      version: ~1.0.0\n"),
		"lib.star":  "load(\"@common\", \"tag\")\ndef hello():\n    return \"hello from \" + tag()\n",
	})
	if out, errOut, code := e.run("deps", "update", greeter); code != 0 {
		t.Fatalf("deps update greeter: %s%s", out, errOut)
	}
	e.publish(greeter, "libs/greeter")

	app := filepath.Join(root, "app")
	writeFiles(t, app, map[string]string{
		"piri.yaml": pkgYAML("app", "0.1.0", "application", "    - name: greeter\n      ref: "+e.ref("libs/greeter")+"\n      version: ^2.0.0\n    - name: common\n      ref: "+e.ref("libs/common")+"\n      version: ^1.0.0\n"),
		"main.star": `load("@greeter", "hello")
load("@common", "tag")

def main(ctx):
    return [{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "x"}, "data": {"a": hello(), "b": tag()}}]
`,
	})

	// No lockfile yet.
	if _, errOut, code := e.run("render", app); code == 0 || !strings.Contains(errOut, "run piri deps update") {
		t.Fatalf("render without lock: code %d: %s", code, errOut)
	}
	if out, errOut, code := e.run("deps", "update", app); code != 0 || !strings.Contains(out, "3 package(s)") {
		t.Fatalf("deps update: %s%s", out, errOut)
	}
	lf, err := lock.Read(app)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lf.Paths(), " "); got != "common greeter greeter/common" {
		t.Fatalf("lock paths = %s", got)
	}
	if lf.Packages["common"].Version != "1.1.0" || lf.Packages["greeter/common"].Version != "1.0.0" {
		t.Fatalf("versions: %+v %+v", lf.Packages["common"], lf.Packages["greeter/common"])
	}

	// Two versions of common side by side (docs/03 "Isolation").
	out, errOut, code := e.run("render", app)
	if code != 0 {
		t.Fatalf("render: %s", errOut)
	}
	if !strings.Contains(out, "a: hello from common-1.0.0") || !strings.Contains(out, "b: common-1.1.0") {
		t.Fatalf("render output:\n%s", out)
	}

	out, _, code = e.run("deps", "list", app)
	if code != 0 || !strings.Contains(out, "└── common common@1.1.0 (library) oci://") || !strings.Contains(out, "│   └── common common@1.0.0") {
		t.Fatalf("deps list:\n%s", out)
	}

	// A fresh cache works from the lockfile alone (deps build).
	e2 := &ociEnv{t: t, host: e.host, args: []string{"--plain-http", e.host, "--cache-dir", t.TempDir(), "--registry-config", e.args[5]}}
	if out, errOut, code := e2.run("deps", "build", app); code != 0 || !strings.Contains(out, "3 package(s)") {
		t.Fatalf("deps build: %s%s", out, errOut)
	}

	// Changing the dependencies makes the lock stale.
	man := pkgYAML("app", "0.1.0", "application", "    - name: greeter\n      ref: "+e.ref("libs/greeter")+"\n      version: ^2.0.0\n    - name: common\n      ref: "+e.ref("libs/common")+"\n      version: ~1.0.0\n")
	os.WriteFile(filepath.Join(app, "piri.yaml"), []byte(man), 0o644)
	if _, errOut, code := e.run("render", app); code == 0 || !strings.Contains(errOut, "lockfile out of date") {
		t.Fatalf("stale lock: code %d: %s", code, errOut)
	}
	e.run("deps", "update", app)

	// A digest that doesn't match is fatal, with no override.
	lf, _ = lock.Read(app)
	lf.Packages["common"].Digest = "sha256:" + strings.Repeat("0", 64)
	lf.Write(app)
	if _, errOut, code := e2.run("render", app); code == 0 || !strings.Contains(errOut, "not found") {
		t.Fatalf("bad digest: code %d: %s", code, errOut)
	}

	// pull --untar.
	dest := t.TempDir()
	out, errOut, code = e.run("pull", e.ref("libs/greeter"), "--version", "^2", "--untar", "-d", dest)
	if code != 0 {
		t.Fatalf("pull: %s", errOut)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "greeter", "piri.lock")); err != nil || !strings.Contains(string(b), "lockVersion: 1") {
		t.Fatalf("pulled lock: %v", err)
	}
	if _, errOut, code := e.run("pull", e.ref("libs/greeter:2.0.0"), "--untar", "-d", dest); code == 0 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("pull over existing dir: %s", errOut)
	}
}

func TestPushSignVerify(t *testing.T) {
	e := newOCIEnv(t)
	app := filepath.Join(t.TempDir(), "web")
	if _, errOut, code := run(t, "init", app); code != 0 {
		t.Fatal(errOut)
	}
	out, errOut, code := e.run("push", app, e.ref("acme"))
	if code != 0 || !strings.Contains(out, "pushed "+e.ref("acme/web:0.1.0@sha256:")) {
		t.Fatalf("push: %s%s", out, errOut)
	}
	// Same content: a no-op. Different content, same version: refused.
	if out, _, code := e.run("push", app, e.ref("acme")); code != 0 || !strings.Contains(out, "already pushed") {
		t.Fatalf("re-push: %s", out)
	}
	os.WriteFile(filepath.Join(app, "README.md"), []byte("# changed\n"), 0o644)
	if _, errOut, code := e.run("push", app, e.ref("acme")); code == 0 || !strings.Contains(errOut, "immutable") {
		t.Fatalf("overwrite: %s", errOut)
	}

	// The schema layer and README travel with the package; render works from the registry.
	fromOCI, errOut, code := e.run("render", e.ref("acme/web"), "--version", "^0.1")
	if code != 0 {
		t.Fatalf("render oci: %s", errOut)
	}
	if !strings.Contains(fromOCI, "kind: Deployment") || len(fromOCI) == 0 {
		t.Fatalf("render oci output:\n%s", fromOCI)
	}

	// path: dependencies can't be pushed.
	lib := filepath.Join(t.TempDir(), "lib")
	run(t, "init", lib, "--library")
	man, _ := os.ReadFile(filepath.Join(app, "piri.yaml"))
	os.WriteFile(filepath.Join(app, "piri.yaml"), append(man, []byte("  dependencies:\n    - name: lib\n      path: "+lib+"\n")...), 0o644)
	if _, errOut, code := e.run("push", app, e.ref("acme")); code == 0 || !strings.Contains(errOut, "path:") {
		t.Fatalf("path dep pushed: %s", errOut)
	}
	os.WriteFile(filepath.Join(app, "piri.yaml"), man, 0o644)

	// Sign a new version with a cosign-format key.
	keys := t.TempDir()
	priv, pub := cosignKeyPair(t, keys, "pw")
	t.Setenv("COSIGN_PASSWORD", "pw")
	bump := strings.Replace(string(man), "version: 0.1.0", "version: 0.2.0", 1)
	os.WriteFile(filepath.Join(app, "piri.yaml"), []byte(bump), 0o644)
	out, errOut, code = e.run("push", app, e.ref("acme"), "--sign", "--key", priv, "--tlog-upload=false")
	if code != 0 || !strings.Contains(out, "signed "+e.ref("acme/web:0.2.0@sha256:")) {
		t.Fatalf("push --sign: %s%s", out, errOut)
	}

	policy := filepath.Join(keys, "trust.yaml")
	os.WriteFile(policy, []byte("apiVersion: piri.dev/v1alpha1\nkind: TrustPolicy\nrules:\n  - match: "+e.ref("acme/*")+"\n    key: "+filepath.Base(pub)+"\n"), 0o644)
	vargs := []string{"--trust-policy", policy}
	out, errOut, code = e.run(append([]string{"verify", e.ref("acme/web:0.2.0")}, vargs...)...)
	if code != 0 || !strings.Contains(out, "verified, signed by key "+filepath.Base(pub)) {
		t.Fatalf("verify signed: %s%s", out, errOut)
	}
	// 0.1.0 is unsigned: verify and render --verify fail, plain render works.
	if _, errOut, code := e.run(append([]string{"verify", e.ref("acme/web:0.1.0")}, vargs...)...); code == 0 || !strings.Contains(errOut, "no signature is attached") {
		t.Fatalf("verify unsigned: %s", errOut)
	}
	if _, errOut, code := e.run(append([]string{"render", e.ref("acme/web:0.1.0"), "--verify"}, vargs...)...); code == 0 || !strings.Contains(errOut, "signature verification failed") {
		t.Fatalf("render --verify unsigned: %s", errOut)
	}
	if _, errOut, code := e.run(append([]string{"render", e.ref("acme/web:0.2.0"), "--verify"}, vargs...)...); code != 0 {
		t.Fatalf("render --verify signed: %s", errOut)
	}
	if _, errOut, code := e.run(append([]string{"pull", e.ref("acme/web:0.2.0"), "--verify", "-d", t.TempDir()}, vargs...)...); code != 0 {
		t.Fatalf("pull --verify: %s", errOut)
	}
}

// cosignKeyPair writes a cosign-format encrypted key pair.
func cosignKeyPair(t *testing.T, dir, password string) (priv, pub string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	enc, err := encrypted.Encrypt(der, []byte(password))
	if err != nil {
		t.Fatal(err)
	}
	priv, pub = filepath.Join(dir, "cosign.key"), filepath.Join(dir, "cosign.pub")
	os.WriteFile(priv, pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED SIGSTORE PRIVATE KEY", Bytes: enc}), 0o600)
	pubDER, _ := x509.MarshalPKIXPublicKey(k.Public())
	os.WriteFile(pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), 0o644)
	return priv, pub
}

func TestShowAndLintAgainst(t *testing.T) {
	e := newOCIEnv(t)
	app := filepath.Join(t.TempDir(), "web")
	run(t, "init", app)
	if _, errOut, code := e.run("push", app, e.ref("acme")); code != 0 {
		t.Fatal(errOut)
	}
	ref := e.ref("acme/web:0.1.0")
	out, _, code := e.run("show", "manifest", ref)
	if code != 0 || !strings.Contains(out, "name: web") || !strings.Contains(out, "version: 0.1.0") {
		t.Fatalf("show manifest:\n%s", out)
	}
	out, _, _ = e.run("show", "schema", ref)
	local, _, _ := e.run("schema", "export", app)
	if out != local || !strings.Contains(out, `"$schema": "https://json-schema.org/draft/2020-12/schema"`) {
		t.Fatalf("show schema differs from schema export:\n%s\n---\n%s", out, local)
	}
	out, _, _ = e.run("show", "values", ref)
	if !strings.HasPrefix(out, "# yaml-language-server: $schema=values.schema.json\n") || !strings.Contains(out, "replicas: 1") {
		t.Fatalf("show values:\n%s", out)
	}
	if out, _, _ := e.run("show", "readme", ref); !strings.Contains(out, "# web") {
		t.Fatalf("show readme:\n%s", out)
	}

	// Same schema, patch bump: clean.
	man, _ := os.ReadFile(filepath.Join(app, "piri.yaml"))
	setVersion := func(v string) {
		os.WriteFile(filepath.Join(app, "piri.yaml"), []byte(strings.Replace(string(man), "version: 0.1.0", "version: "+v, 1)), 0o644)
	}
	setVersion("0.1.1")
	if out, _, code := e.run("lint", app, "--against", ref); code != 0 || !strings.Contains(out, "0 error(s), 0 warning(s)") {
		t.Fatalf("lint --against unchanged:\n%s", out)
	}
	// Remove a value: breaking, needs 0.x minor (= major) bump.
	sch, _ := os.ReadFile(filepath.Join(app, "schema.star"))
	broken := strings.Replace(string(sch), "replicas = ", "replicaCount = ", 1)
	os.WriteFile(filepath.Join(app, "schema.star"), []byte(broken), 0o644)
	mainStar, _ := os.ReadFile(filepath.Join(app, "main.star"))
	os.WriteFile(filepath.Join(app, "main.star"), []byte(strings.Replace(string(mainStar), "v.replicas", "v.replicaCount", -1)), 0o644)
	os.RemoveAll(filepath.Join(app, "tests"))
	out, _, code = e.run("lint", app, "--against", ref)
	if code == 0 || !strings.Contains(out, "breaking values change needs a major version bump (0.1.0 -> 0.1.1)") {
		t.Fatalf("lint --against breaking:\n%s", out)
	}
	setVersion("0.2.0")
	if out, _, code := e.run("lint", app, "--against", ref); code != 0 {
		t.Fatalf("lint --against with a major bump:\n%s", out)
	}
}
