"""Security contexts that satisfy the Pod Security "restricted" profile."""

load("@k8s//core/v1", "PodSecurityContextDict", "SecurityContextDict")

def restricted_pod_security_context(run_as_user: int | None = None, fs_group: int | None = None) -> PodSecurityContextDict:
    ctx: PodSecurityContextDict = {
        "runAsNonRoot": True,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    if run_as_user != None:
        ctx["runAsUser"] = run_as_user
    if fs_group != None:
        ctx["fsGroup"] = fs_group
    return ctx

def restricted_container_security_context(read_only_root_filesystem: bool = True) -> SecurityContextDict:
    return {
        "allowPrivilegeEscalation": False,
        "capabilities": {"drop": ["ALL"]},
        "readOnlyRootFilesystem": read_only_root_filesystem,
        "runAsNonRoot": True,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
