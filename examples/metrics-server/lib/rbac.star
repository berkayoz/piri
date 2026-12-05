"""ServiceAccount and RBAC.

What metrics-server needs to read kubelet metrics and serve an aggregated API.
"""

load("@k8s//core/v1", "ServiceAccount")
load(
    "@k8s//rbac.authorization.k8s.io/v1",
    "ClusterRole",
    "ClusterRoleBinding",
    "RoleBinding",
    "RoleRefDict",
    "Subject",
    "SubjectDict",
)
load("//lib/meta.star", "fullname", "metadata", "rbac_name", "service_account_name")

# kube-system holds the extension-apiserver-authentication ConfigMap, which
# every aggregated API server reads to authenticate requests from the API
# server. The binding has to be there whatever the release namespace is.
AUTH_READER_NAMESPACE = "kube-system"

_AGGREGATE = {
    "rbac.authorization.k8s.io/aggregate-to-admin": "true",
    "rbac.authorization.k8s.io/aggregate-to-edit": "true",
    "rbac.authorization.k8s.io/aggregate-to-view": "true",
}

_READ = ["get", "list", "watch"]

def role_ref(kind: str, name: str) -> RoleRefDict:
    """A roleRef to the Role or ClusterRole name."""
    return {"apiGroup": "rbac.authorization.k8s.io", "kind": kind, "name": name}

def subjects(ctx: Ctx) -> list[Subject]:
    """The metrics-server ServiceAccount, as the subject of a binding."""
    return [
        Subject(
            kind = "ServiceAccount",
            name = service_account_name(ctx),
            namespace = ctx.release.namespace,
        ),
    ]

def service_account(ctx: Ctx) -> ServiceAccount:
    service_account_values = ctx.values.serviceAccount
    return ServiceAccount(
        metadata = metadata(
            ctx,
            service_account_name(ctx),
            annotations = service_account_values.annotations,
        ),
        secrets = service_account_values.secrets or None,
    )

def _cluster_role_binding(ctx: Ctx, name: str, role: str) -> ClusterRoleBinding:
    return ClusterRoleBinding(
        metadata = metadata(ctx, name),
        roleRef = role_ref("ClusterRole", role),
        subjects = subjects(ctx),
    )

def rbac(ctx: Ctx) -> list[Any]:
    name = fullname(ctx)
    role = rbac_name("system", name)
    return [
        ClusterRole(
            metadata = metadata(ctx, role),
            rules = [
                {
                    "apiGroups": [""],
                    "resources": ["nodes/metrics"],
                    "verbs": ["get"],
                },
                {
                    "apiGroups": [""],
                    "resources": ["pods", "nodes", "namespaces", "configmaps"],
                    "verbs": _READ,
                },
            ],
        ),

        # Lets admin, edit and view users read pod and node metrics.
        ClusterRole(
            metadata = metadata(
                ctx,
                rbac_name("system", name + "-aggregated-reader"),
                extra_labels = _AGGREGATE,
            ),
            rules = [
                {
                    "apiGroups": ["metrics.k8s.io"],
                    "resources": ["pods", "nodes"],
                    "verbs": _READ,
                },
            ],
        ),
        _cluster_role_binding(ctx, role, role),

        # Delegated authentication and authorization (TokenReview, SubjectAccessReview).
        _cluster_role_binding(
            ctx,
            rbac_name(name, "system", "auth-delegator"),
            "system:auth-delegator",
        ),
        RoleBinding(
            metadata = metadata(
                ctx,
                name + "-auth-reader",
                namespace = AUTH_READER_NAMESPACE,
            ),
            roleRef = role_ref("Role", "extension-apiserver-authentication-reader"),
            subjects = subjects(ctx),
        ),
    ]
