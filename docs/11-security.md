# 11 — Security

## Threat model

| Threat | Actor | Mitigation |
|--------|-------|------------|
| Malicious package code reads local files, exfiltrates credentials, or calls the network during render | Package author | Starlark sandbox: no I/O built-ins. `ctx.files` is limited to the package's own `files/` |
| Package hangs or exhausts CPU during render | Package author | No `while`, no recursion, execution-step limit, output limits |
| Package renders unexpected privileged objects (ClusterRoleBinding to `cluster-admin`, privileged DaemonSet) | Package author | Plan shown before apply, policy rules (PIRI003, custom), `piri render` reviewable in Git, RBAC of the applying user |
| Tampered package in registry or in transit | Registry / network attacker | Digest pinning in `piri.lock` and revisions; signature verification with cosign |
| Tag mutated to point at different content | Registry owner / attacker | Lockfile digests; `piri apply` records the digest, and `--version` resolution logs it; verify the pinned digest with cosign |
| Sensitive values leaked through logs, diffs or history | Operator mistake | `sensitive` schema fields redacted; release data stored in Secrets |
| Concurrent operations corrupt release state | Operators / CI | Lease-based lock |
| Malicious values file | Consumer | Values are data. Schema validation; never evaluated as code |

Out of scope: protecting the cluster from a user who already has the RBAC rights to create the objects. piri applies with the caller's credentials and grants nothing extra.

## Sandbox guarantees

During render, package, schema, transform, policy and test code MUST NOT be able to:

- read any file except those inside its own package's `files/` directory (dependencies can't read the parent's files, and vice versa);
- access the network, environment variables, the clock, randomness, the process or the cluster;
- loop without bound or recurse;
- mutate values after they're frozen (module globals, `ctx`, values, objects returned from dependencies other than through copies);
- `load()` anything outside its own package, declared dependencies and built-ins.

These guarantees come from what we **don't** add to the Starlark environment. Every built-in added to piri's universe or `@std` MUST be reviewed against this list. A test suite in `pkg/eval` asserts that the universe contains exactly the approved names.

## Supply chain

### Digests everywhere
- `piri.lock` pins every dependency by digest.
- Every release revision records the root package digest.
- The cache is content-addressed, and blobs are verified on read.

### Signing
piri has no signing or verification code. It delegates both to [cosign](https://github.com/sigstore/cosign), as OCI Helm charts do, so it doesn't track Sigstore's protocols, trust roots and bundle formats:

```
piri push ./myapp oci://ghcr.io/acme       # prints oci://ghcr.io/acme/myapp:1.4.0@sha256:...
cosign sign ghcr.io/acme/myapp@sha256:...  # keyless (OIDC) or --key; attached through the OCI referrers API
cosign verify ghcr.io/acme/myapp@sha256:... \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/acme/myapp/.github/workflows/release.yml@refs/tags/'
```

- Always sign and verify the **digest**, never the tag.
- **One signature covers the whole tree.** The signed manifest references the config, which embeds the package's `piri.lock`, which pins every dependency by digest, and piri refuses content that doesn't match a digest. Verifying a published root is enough. Helm gets the same property by vendoring dependencies into the chart archive.
- **Local packages with OCI dependencies** are verified once, when the lockfile changes: `piri deps list -o refs` prints every pinned reference for `cosign verify`. From then on the digests in the committed `piri.lock` guarantee the same bytes, so `render` and `apply` don't verify on every run.
- **Who must sign what** (the trust policy) is expressed as cosign flags in CI, or as admission or GitOps policy (Flux `verify.provider: cosign`, Kyverno, Sigstore policy-controller), where most clusters already enforce it for images.
- The Go library has a hook, `piri.WithVerifier`, called with each pinned reference before that package's code runs, for embedders (controllers) that verify in process with sigstore-go or notation.
- Helm chart dependencies are pinned by digest in the lockfile like piri packages; verify them with `helm verify` or `cosign verify` when they're locked.

### Provenance & inventory
- SLSA provenance is attached to the pushed digest by the CI system (`cosign attest`, or a SLSA generator), not by piri.
- `piri images` lists every image a release would deploy, for scanning or mirroring.

## Secrets handling

- Release revisions (values and rendered manifests) are stored in **Secrets**. Users who can read release history can read the values. That's the same trust boundary as Helm.
- Fields marked `sensitive` are redacted in all CLI output by default.
- Generated secrets ([07](07-releases-and-apply.md#generated-secrets)) are created in the cluster by the applier using `crypto/rand`. They never appear in render output, diffs, release history or the local machine's logs.
- Secret `data`/`stringData` values are masked in diffs unless `--show-secrets`.
- Recommendation in the docs: keep long-lived credentials out of values. Use External Secrets / Sealed Secrets / CSI drivers, for which `@std` will provide helpers.

## Known gaps

- **Memory limits.** go.starlark.net doesn't limit allocation. A package can allocate a lot of memory within its step budget, for example with large string multiplication. Mitigations: an output-size cap, string-repeat size checks in piri's built-ins, and, for controller or server use, running renders in a subprocess with an OS memory limit (`setrlimit` / cgroup). Tracked in [12](12-roadmap.md#open-questions).
- **Rendered objects are only as trustworthy as the author.** The sandbox protects the machine running piri, not the cluster. Review the plan, use policy, and verify signatures.
