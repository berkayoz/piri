"""Content hashes for rollout-on-change annotations."""

def config_hash(*objs: Any) -> str:
    """sha256 of the canonical serialization of the given objects.

    Put it in a pod template annotation so pods restart when config changes.
    """
    return hash.sha256(yaml.encode(list(objs)))
