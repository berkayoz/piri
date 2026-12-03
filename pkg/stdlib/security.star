"""Security contexts that satisfy the Pod Security "restricted" profile."""

def restricted_pod_security_context(run_as_user: int | None = None, fs_group: int | None = None) -> dict[str, Any]:
    ctx: dict[str, Any] = {
        "runAsNonRoot": True,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    if run_as_user != None:
        ctx["runAsUser"] = run_as_user
    if fs_group != None:
        ctx["fsGroup"] = fs_group
    return ctx

def restricted_container_security_context(read_only_root_filesystem: bool = True) -> dict[str, Any]:
    return {
        "allowPrivilegeEscalation": False,
        "capabilities": {"drop": ["ALL"]},
        "readOnlyRootFilesystem": read_only_root_filesystem,
        "runAsNonRoot": True,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
