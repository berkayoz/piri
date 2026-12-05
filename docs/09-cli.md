# 09 — CLI

The CLI binary is `piri`. Commands are grouped by whether they're pure (no cluster access) or touch a cluster.

## Global flags

| Flag | Description |
|------|-------------|
| `--kubeconfig`, `--context` | Standard kubeconfig selection |
| `-n, --namespace` | Release namespace (default: kubeconfig context namespace, else `default`) |
| `-o, --output` | `text` (default), `yaml`, `json` where applicable |
| `--debug` | Verbose logs and Starlark `print()` output on stderr |
| `--no-color` | Disable color (also respects `NO_COLOR`) |
| `--cache-dir` | Default `$XDG_CACHE_HOME/piri`. Holds fetched packages (`blobs/`) and the editor's interface files (`editor/`, safe to delete at any time) |
| `--registry-config` | Default: Docker config / credential helpers |

## Package authoring (pure)

| Command | Description |
|---------|-------------|
| `piri init <dir> [--library]` | Scaffold a package: `piri.yaml`, `main.star`, `schema.star`, `tests/` |
| `piri render [pkg] [flags]` | Render to stdout. Takes values flags (below), `--name`, `--profile <file>` or `--kube-version` + `--api-versions`, `-o yaml\|json\|dir=<path>\|inventory`, `--phase <name>` |
| `piri lint [pkg]` | Evaluate against every kube minor in `kube.versions`, check the schema, run policy, check the README and manifest. `--against <ref>` checks for breaking schema changes |
| `piri test [pkg]` | Run `tests/*_test.star` and `tests/values/*.yaml` snapshot cases ([10](10-testing.md)). `--update-snapshots`, `--run <regex>`, `--kube-versions` |
| `piri fmt [paths]` | Format Starlark (buildifier rules) and `piri.yaml` |
| `piri schema export [pkg]` | Print the JSON Schema for values |
| `piri schema write [pkg] [-d dir]` | Write the values JSON Schemas for editors (`values.schema.json`, `values.partial.schema.json`, `release.schema.json`) into `.piri/schema/` or `dir` |
| `piri starlark-host install [--dir dir]` / `uninstall` | Register piri with the Starlark language server, `starlark-lsp` (see the README's "Editor support") |
| `piri starlark-host` | The driver `starlark-lsp` runs: reads a request on stdin, writes the package's description on stdout. Writes interface files into `editor/` in the cache, never into the package, and never contacts a registry |
| `piri images [pkg]` | List every container image in the rendered output (for mirroring and scanning) |

## Dependencies & distribution

| Command | Description |
|---------|-------------|
| `piri deps update [pkg]` | Resolve constraints and write `piri.lock` |
| `piri deps build [pkg]` | Fetch everything in `piri.lock` into the cache |
| `piri deps list [pkg] [-o tree\|refs\|json]` | Dependency tree with versions and digests. `-o refs` prints every pinned registry reference, for `cosign verify` ([11](11-security.md#signing)) |
| `piri package [pkg] [-d out/]` | Build a reproducible `.piri.tgz` |
| `piri push <pkg\|tgz> <oci-repo>` | Lint and push; refuses to overwrite a tag with different content. Prints the digest to sign with `cosign sign` |
| `piri pull <ref> [-d dir] [--untar]` | Download a package |
| `piri show manifest\|values\|schema\|readme <ref>` | Inspect without evaluating code. `show values` generates a commented `values.yaml` |
| `piri login/logout <registry>` | Registry credentials |

## Release management (cluster)

`piri apply` is the only install and upgrade command. There's no separate `install` / `upgrade`, which removes Helm's `upgrade --install` idiom.

| Command | Description |
|---------|-------------|
| `piri apply <release> <pkg>` / `piri apply -f release.yaml` | Install or upgrade. Prints the plan and confirms on a TTY. Flags: values flags, `--yes`, `--dry-run=client\|server`, `--atomic`, `--timeout`, `--force-conflicts`, `--adopt`, `--create-namespace`, `--no-prune`, `--replace-immutable`, `--require-new`, `--require-existing` |
| `piri diff <release> <pkg>` / `-f release.yaml` | Plan only. `--exit-code` returns 2 on changes |
| `piri rollback <release> [revision]` | Defaults to the previous deployed revision. `--rerender` |
| `piri uninstall <release>` | `--keep-history`, `--keep-crds=false`, `--delete-namespaces`, `--wait` |
| `piri list [-A]` | Releases in a namespace, or all namespaces |
| `piri status <release> [--drift]` | Status, last operation, per-phase results, readiness. `--drift` diffs live state against the stored manifest |
| `piri history <release>` | Revisions with package version, status and timestamps |
| `piri get values\|manifest\|notes\|inventory\|transforms <release> [--revision n]` | Revision contents; sensitive values redacted unless `--show-sensitive` |
| `piri unlock <release>` | Break a stale operation lock |
| `piri kube-profile dump [-o file]` | Write the current cluster's kube profile for offline `render --profile` |
| `piri migrate helm <release>` | Adopt a Helm release ([08](08-helm-interop.md)) |

## Values flags

Accepted by `render`, `lint`, `test`, `apply` and `diff`:

`-f/--values <file>` (repeatable, `-` for stdin), `--set`, `--set-string`, `--set-json`, `--set-file`. Precedence is described in [05](05-values-and-schema.md#sources-and-precedence).

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | Error (evaluation, validation, API, timeout) |
| 2 | `diff --exit-code`: changes present |
| 3 | Policy violation at `error` level |
| 4 | Operation lock held by someone else |

## Package references

| Form | Example |
|------|---------|
| Local directory | `./myapp` |
| Local archive | `./myapp-1.4.0.piri.tgz` |
| OCI with tag | `oci://ghcr.io/acme/myapp:1.4.0` |
| OCI with digest | `oci://ghcr.io/acme/myapp@sha256:...` |
| OCI + version flag | `oci://ghcr.io/acme/myapp --version ^1.4` (resolved to the highest matching tag and recorded by digest) |
| Helm chart | `oci://registry-1.docker.io/bitnamicharts/postgresql --version 15.5.38`, or `--helm-repo https://... --chart name` |
