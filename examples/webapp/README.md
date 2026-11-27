# webapp

Example piri package: a web application with an optional Redis cache, both written
natively in Starlark. It is the M0 exit-criterion package (see `docs/12-roadmap.md`).

```sh
piri render examples/webapp
piri render examples/webapp --set ingress.enabled=true --set ingress.host=app.example.com
piri lint examples/webapp
```

| Value | Default | Description |
|-------|---------|-------------|
| `replicas` | `2` | Web pods |
| `image.repository` / `image.tag` | `ghcr.io/example/webapp` / appVersion | Web image |
| `ingress.enabled`, `ingress.host` | `false` | Expose through an Ingress (host required when enabled) |
| `migrations.enabled` | `true` | Run a migration Job in the `migrate` phase before install/upgrade |
| `redis.enabled` | `true` | Deploy Redis (StatefulSet + generated password) |
