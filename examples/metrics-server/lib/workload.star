"""The metrics-server Deployment, its Service and PodDisruptionBudget."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "Service")
load("@k8s//policy/v1", "PodDisruptionBudget")
load("@std//images", image_ref = "format")
load("//lib/meta.star", "fullname", "metadata", "selector", "service_account_name")
load("//lib/nanny.star", "nanny_container", "nanny_volume")
load("//lib/tls.star", "CERT_DIR", "secret_name", "tls_args", "uses_secret")

PORT_NAME = "https"

def args(ctx):
    """metrics-server's command-line flags: the managed ones, then .args."""
    v = ctx.values
    out = [
        "--secure-port=%d" % v.containerPort,
        "--cert-dir=/tmp",
        "--kubelet-preferred-address-types=" + ",".join(v.kubelet.preferredAddressTypes),
    ]
    if v.kubelet.useNodeStatusPort:
        out.append("--kubelet-use-node-status-port")
    if v.kubelet.insecureTLS:
        out.append("--kubelet-insecure-tls")
    out.append("--metric-resolution=" + v.metricResolution)
    if v.metrics.enabled:
        out.append("--authorization-always-allow-paths=/metrics")
    out.extend(tls_args(ctx))
    out.extend(v.args)
    return out

def container(ctx):
    v = ctx.values
    mounts = [{"name": "tmp", "mountPath": "/tmp"}]
    if uses_secret(ctx):
        mounts.append({"name": "certs", "mountPath": CERT_DIR, "readOnly": True})
    mounts.extend(v.extraVolumeMounts)
    c = Container(
        name = "metrics-server",
        image = image_ref(v.image.repository, tag = v.image.tag or "v" + ctx.package.app_version),
        imagePullPolicy = v.image.pullPolicy,
        args = args(ctx),
        ports = [{"name": PORT_NAME, "protocol": "TCP", "containerPort": v.containerPort}],
        livenessProbe = v.livenessProbe,
        readinessProbe = v.readinessProbe,
        volumeMounts = mounts,
    )
    if v.securityContext:
        c.securityContext = v.securityContext
    if v.resources:
        c.resources = v.resources
    return c

def _volumes(ctx):
    v = ctx.values
    tmp = dict(v.tmpVolume)
    tmp["name"] = "tmp"
    vols = [tmp]
    if v.addonResizer.enabled:
        vols.append(nanny_volume(ctx))
    if uses_secret(ctx):
        vols.append({"name": "certs", "secret": {"secretName": secret_name(ctx)}})
    vols.extend(v.extraVolumes)
    return vols

def _topology_spread(ctx):
    out = []
    for c in ctx.values.topologySpreadConstraints:
        c = dict(c)
        if "labelSelector" not in c:
            c["labelSelector"] = {"matchLabels": selector(ctx)}
        out.append(c)
    return out

def pod_spec(ctx):
    v = ctx.values
    containers = [container(ctx)]
    if v.addonResizer.enabled:
        containers.append(nanny_container(ctx))
    spec = {
        "serviceAccountName": service_account_name(ctx),
        "containers": containers,
        "volumes": _volumes(ctx),
    }
    optional = {
        "schedulerName": v.schedulerName,
        "imagePullSecrets": v.imagePullSecrets,
        "securityContext": v.podSecurityContext,
        "priorityClassName": v.priorityClassName,
        "dnsConfig": v.dnsConfig,
        "nodeSelector": v.nodeSelector,
        "affinity": v.affinity,
        "tolerations": v.tolerations,
        "topologySpreadConstraints": _topology_spread(ctx),
    }
    for k, val in optional.items():
        if val:
            spec[k] = val
    if v.hostUsers != None:
        spec["hostUsers"] = v.hostUsers
    if v.hostNetwork.enabled:
        spec["hostNetwork"] = True
    return spec

def deployment(ctx):
    v = ctx.values
    template_md = {"labels": selector(ctx) | v.podLabels}
    if v.podAnnotations:
        template_md["annotations"] = v.podAnnotations
    spec = {
        "replicas": v.replicas,
        "selector": {"matchLabels": selector(ctx)},
        "template": {"metadata": template_md, "spec": pod_spec(ctx)},
    }
    if v.revisionHistoryLimit != None:
        spec["revisionHistoryLimit"] = v.revisionHistoryLimit
    if v.updateStrategy:
        spec["strategy"] = v.updateStrategy
    return Deployment(metadata = metadata(ctx, fullname(ctx), annotations = v.deploymentAnnotations), spec = spec)

def service(ctx):
    v = ctx.values.service
    return Service(
        metadata = metadata(ctx, fullname(ctx), extra_labels = v.labels, annotations = v.annotations),
        spec = {
            "type": v.type,
            "selector": selector(ctx),
            "ports": [{
                "name": PORT_NAME,
                "port": v.port,
                "protocol": "TCP",
                "targetPort": PORT_NAME,
                "appProtocol": "https",
            }],
        },
    )

def pod_disruption_budget(ctx):
    pdb = ctx.values.podDisruptionBudget
    spec = {"selector": {"matchLabels": selector(ctx)}}
    if pdb.minAvailable != None:
        spec["minAvailable"] = pdb.minAvailable
    if pdb.maxUnavailable != None:
        spec["maxUnavailable"] = pdb.maxUnavailable
    if pdb.unhealthyPodEvictionPolicy:
        spec["unhealthyPodEvictionPolicy"] = pdb.unhealthyPodEvictionPolicy
    return PodDisruptionBudget(metadata = metadata(ctx, fullname(ctx)), spec = spec)
