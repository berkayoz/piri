"""ServiceAccount and RBAC: what metrics-server needs to read kubelet metrics and serve an aggregated API."""

load("@k8s//core/v1", "ServiceAccount")
load("@k8s//rbac.authorization.k8s.io/v1", "ClusterRole", "ClusterRoleBinding", "RoleBinding")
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

def subjects(ctx):
    return [{
        "kind": "ServiceAccount",
        "name": service_account_name(ctx),
        "namespace": ctx.release.namespace,
    }]

def service_account(ctx):
    sa = ctx.values.serviceAccount
    obj = ServiceAccount(metadata = metadata(ctx, service_account_name(ctx), annotations = sa.annotations))
    if sa.secrets:
        obj.secrets = sa.secrets
    return obj

def cluster_role_binding(ctx, name, role):
    return ClusterRoleBinding(
        metadata = metadata(ctx, name),
        roleRef = {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": role},
        subjects = subjects(ctx),
    )

def rbac(ctx):
    name = fullname(ctx)
    role = rbac_name("system", name)
    return [
        ClusterRole(
            metadata = metadata(ctx, role),
            rules = [
                {"apiGroups": [""], "resources": ["nodes/metrics"], "verbs": ["get"]},
                {"apiGroups": [""], "resources": ["pods", "nodes", "namespaces", "configmaps"], "verbs": ["get", "list", "watch"]},
            ],
        ),
        # Lets admin, edit and view users read pod and node metrics.
        ClusterRole(
            metadata = metadata(ctx, rbac_name("system", name + "-aggregated-reader"), extra_labels = _AGGREGATE),
            rules = [{"apiGroups": ["metrics.k8s.io"], "resources": ["pods", "nodes"], "verbs": ["get", "list", "watch"]}],
        ),
        cluster_role_binding(ctx, role, role),
        # Delegated authentication and authorization (TokenReview, SubjectAccessReview).
        cluster_role_binding(ctx, rbac_name(name, "system", "auth-delegator"), "system:auth-delegator"),
        RoleBinding(
            metadata = metadata(ctx, name + "-auth-reader", namespace = AUTH_READER_NAMESPACE),
            roleRef = {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "extension-apiserver-authentication-reader"},
            subjects = subjects(ctx),
        ),
    ]
