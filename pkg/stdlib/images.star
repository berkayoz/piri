"""Container image references."""

# A parsed image reference (parse).
type ImageRef = struct[{"registry": str | None, "repository": str, "tag": str | None, "digest": str | None}]

def parse(ref: str) -> ImageRef:
    """Splits an image reference into registry, repository, tag and digest."""
    digest: str | None = None
    if "@" in ref:
        ref, digest = ref.split("@", 1)
    tag: str | None = None
    slash = ref.rfind("/")
    colon = ref.rfind(":")
    if colon > slash:
        ref, tag = ref[:colon], ref[colon + 1:]
    registry: str | None = None
    parts = ref.split("/", 1)
    if len(parts) == 2 and ("." in parts[0] or ":" in parts[0] or parts[0] == "localhost"):
        registry = parts[0]
    return struct(
        registry = registry,
        repository = ref,
        tag = tag,
        digest = digest,
    )

def format(repository: str, tag: str | None = None, digest: str | None = None) -> str:
    """Joins repository, tag and digest. A digest takes precedence over a tag."""
    if digest:
        return "%s@%s" % (repository, digest)
    if tag:
        return "%s:%s" % (repository, tag)
    return repository
