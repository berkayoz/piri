"""The metrics-server Deployment, its Service and PodDisruptionBudget."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "PodSpecDict", "Service")
load("@k8s//policy/v1", "PodDisruptionBudget")
load("@std//images", image_ref = "format")
load(
    "//lib/meta.star",
    "CONTAINER_NAME",
    "app_selector",
    "fullname",
    "metadata",
    "service_account_name",
)
load("//lib/nanny.star", "nanny_container", "nanny_volume")
load("//lib/tls.star", "CERT_DIR", "secret_name", "tls_args", "uses_secret")

PORT_NAME = "https"

# The tmp volume: metrics-server's --cert-dir, where it writes a self-signed
# certificate when it doesn't read one from a Secret.
_TMP_VOLUME = "tmp"
_TMP_DIR = "/tmp"

_CERTS_VOLUME = "certs"

def _args(ctx: Ctx) -> list[str]:
    """metrics-server's command-line flags: the managed ones, then .args."""
    v = ctx.values
    kubelet = v.kubelet

    args = [
        "--secure-port=%d" % v.containerPort,
        "--cert-dir=" + _TMP_DIR,
        "--kubelet-preferred-address-types=" + ",".join(kubelet.preferredAddressTypes),
    ]
    if kubelet.useNodeStatusPort:
        args.append("--kubelet-use-node-status-port")
    if kubelet.insecureTLS:
        args.append("--kubelet-insecure-tls")
    args.append("--metric-resolution=" + v.metricResolution)
    if v.metrics.enabled:
        args.append("--authorization-always-allow-paths=/metrics")
    args.extend(tls_args(ctx))
    args.extend(v.args)
    return args

def _volume_mounts(ctx: Ctx) -> list[Any]:
    mounts: list[Any] = [{"name": _TMP_VOLUME, "mountPath": _TMP_DIR}]
    if uses_secret(ctx):
        mounts.append({"name": _CERTS_VOLUME, "mountPath": CERT_DIR, "readOnly": True})
    mounts.extend(ctx.values.extraVolumeMounts)
    return mounts

def _container(ctx: Ctx) -> Container:
    v = ctx.values
    tag = v.image.tag or "v" + ctx.package.app_version
    return Container(
        name = CONTAINER_NAME,
        image = image_ref(v.image.repository, tag = tag),
        imagePullPolicy = v.image.pullPolicy,
        args = _args(ctx),
        ports = [
            {"name": PORT_NAME, "protocol": "TCP", "containerPort": v.containerPort},
        ],
        livenessProbe = v.livenessProbe,
        readinessProbe = v.readinessProbe,
        resources = v.resources or None,
        securityContext = v.securityContext or None,
        volumeMounts = _volume_mounts(ctx),
    )

def _volumes(ctx: Ctx) -> list[Any]:
    v = ctx.values
    volumes: list[Any] = [v.tmpVolume | {"name": _TMP_VOLUME}]
    if v.addonResizer.enabled:
        volumes.append(nanny_volume(ctx))
    if uses_secret(ctx):
        certs = {"name": _CERTS_VOLUME, "secret": {"secretName": secret_name(ctx)}}
        volumes.append(certs)
    volumes.extend(v.extraVolumes)
    return volumes

def _topology_spread(ctx: Ctx) -> list[Any]:
    """topologySpreadConstraints, with the pod's selector where a constraint has no
    labelSelector."""
    default: dict[str, Any] = {"labelSelector": {"matchLabels": app_selector(ctx)}}
    return [default | constraint for constraint in ctx.values.topologySpreadConstraints]

def _pod_spec(ctx: Ctx) -> PodSpecDict:
    v = ctx.values
    containers = [_container(ctx)]
    if v.addonResizer.enabled:
        containers.append(nanny_container(ctx))

    return {
        "serviceAccountName": service_account_name(ctx),
        "schedulerName": v.schedulerName or None,
        "imagePullSecrets": v.imagePullSecrets or None,
        "securityContext": v.podSecurityContext or None,
        "priorityClassName": v.priorityClassName or None,
        "hostUsers": v.hostUsers,
        "hostNetwork": True if v.hostNetwork.enabled else None,
        "dnsConfig": v.dnsConfig or None,
        "nodeSelector": v.nodeSelector or None,
        "affinity": v.affinity or None,
        "tolerations": v.tolerations or None,
        "topologySpreadConstraints": _topology_spread(ctx) or None,
        "containers": containers,
        "volumes": _volumes(ctx),
    }

def deployment(ctx: Ctx) -> Deployment:
    v = ctx.values
    selector = app_selector(ctx)
    return Deployment(
        metadata = metadata(ctx, fullname(ctx), annotations = v.deploymentAnnotations),
        spec = {
            "replicas": v.replicas,
            "revisionHistoryLimit": v.revisionHistoryLimit,
            "strategy": v.updateStrategy or None,
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {
                    "labels": selector | v.podLabels,
                    "annotations": v.podAnnotations or None,
                },
                "spec": _pod_spec(ctx),
            },
        },
    )

def service(ctx: Ctx) -> Service:
    service_values = ctx.values.service
    return Service(
        metadata = metadata(
            ctx,
            fullname(ctx),
            extra_labels = service_values.labels,
            annotations = service_values.annotations,
        ),
        spec = {
            "type": service_values.type,
            "selector": app_selector(ctx),
            "ports": [
                {
                    "name": PORT_NAME,
                    "port": service_values.port,
                    "protocol": "TCP",
                    "targetPort": PORT_NAME,
                    "appProtocol": "https",
                },
            ],
        },
    )

def pod_disruption_budget(ctx: Ctx) -> PodDisruptionBudget:
    pod_disruption_budget_values = ctx.values.podDisruptionBudget
    return PodDisruptionBudget(
        metadata = metadata(ctx, fullname(ctx)),
        spec = {
            "selector": {"matchLabels": app_selector(ctx)},
            "minAvailable": pod_disruption_budget_values.minAvailable,
            "maxUnavailable": pod_disruption_budget_values.maxUnavailable,
            "unhealthyPodEvictionPolicy": (
                pod_disruption_budget_values.unhealthyPodEvictionPolicy
            ),
        },
    )
