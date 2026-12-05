"""The podinfo Deployment."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "ContainerPortDict", "ProbeDict", "SecurityContextDict", "VolumeDict", "VolumeMountDict")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", exec_probe = "exec")
load(
    "//lib/names.star",
    "GRPC_PORT_NAME",
    "HTTPS_PORT_NAME",
    "HTTP_PORT_NAME",
    "METRICS_PORT_NAME",
    "http_path",
    "service_account_name",
    "tls_secret_name",
)

# Volume names, shared by the pod's volumes and the container's mounts.
_DATA_VOLUME = "data"
_TLS_VOLUME = "tls"
_SPIFFE_VOLUME = "spiffe-workload-api"

def _spiffe_socket_dir(v: Values) -> str:
    path = v.spiffe.endpointSocket.removeprefix("unix://")
    return path[:path.rfind("/")]

def _bool_flag(value: bool) -> str:
    return "true" if value else "false"

def podinfo_args(ctx: Ctx, cache_server: str | None = None) -> list[str]:
    """The podinfo command line. cache_server overrides values.cache."""
    v = ctx.values
    service = v.service
    spiffe = v.spiffe
    args: list[str] = [
        "./podinfo",
        "--port=%d" % service.httpPort,
        "--prefix=%s" % v.prefix,
    ]
    if v.host:
        args.append("--host=" + v.host)
    if v.tls.enabled:
        args.append("--secure-port=%d" % v.tls.port)

    if spiffe.enabled:
        args.append("--spiffe-endpoint-socket=" + spiffe.endpointSocket)
        args.extend(["--spiffe-authorized-ids=" + i for i in spiffe.authorizedIDs])
        if spiffe.backendMTLS:
            args.append("--spiffe-backend-mtls")
            args.extend(["--spiffe-backend-ids=" + i for i in spiffe.backendIDs])
    elif v.tls.enabled:
        args.append("--cert-path=" + v.tls.certPath)

    if service.metricsPort:
        args.append("--port-metrics=%d" % service.metricsPort)
    if service.grpcPort:
        args.append("--grpc-port=%d" % service.grpcPort)
    if service.grpcService:
        args.append("--grpc-service-name=" + service.grpcService)
    args.extend(["--backend-url=" + backend for backend in v.backends])

    cache = cache_server or v.cache
    if cache:
        args.append("--cache-server=" + cache)

    args.append("--level=" + v.logLevel)
    args.append("--random-delay=" + _bool_flag(v.faults.delay))
    args.append("--random-error=" + _bool_flag(v.faults.error))
    if v.faults.unhealthy:
        args.append("--unhealthy")
    if v.faults.unready:
        args.append("--unready")
    if v.h2c.enabled:
        args.append("--h2c")
    if v.config.path:
        args.append("--config-path=" + v.config.path)
    if v.config.name:
        args.append("--config=" + v.config.name)
    args.extend(v.extraArgs)
    return args

def _env(v: Values) -> list[Any]:
    variables = [
        ("PODINFO_UI_MESSAGE", v.ui.message),
        ("PODINFO_UI_LOGO", v.ui.logo),
        ("PODINFO_UI_COLOR", v.ui.color),
        ("PODINFO_BACKEND_URL", v.backend),
    ]
    env: list[Any] = [
        {"name": name, "value": value}
        for name, value in variables
        if value
    ]
    env.extend(v.extraEnvs)
    return env

def _container_port(
        name: str,
        port: int,
        host_port: int | None = None) -> ContainerPortDict:
    return {
        "name": name,
        "containerPort": port,
        "hostPort": host_port,
        "protocol": "TCP",
    }

def _ports(v: Values) -> list[ContainerPortDict]:
    ports = [_container_port(HTTP_PORT_NAME, v.service.httpPort, v.service.hostPort)]
    if v.tls.enabled:
        ports.append(_container_port(HTTPS_PORT_NAME, v.tls.port, v.tls.hostPort))
    if v.service.metricsPort:
        ports.append(_container_port(METRICS_PORT_NAME, v.service.metricsPort))
    if v.service.grpcPort:
        ports.append(_container_port(GRPC_PORT_NAME, v.service.grpcPort))
    return ports

def _probe(
        ctx: Ctx,
        path: str,
        probe: Values["probes.liveness"] | Values["probes.readiness"] | Values["probes.startup"]) -> ProbeDict:
    address = "localhost:%d%s" % (ctx.values.service.httpPort, http_path(ctx, path))
    return exec_probe(
        ["podcli", "check", "http", address],
        initial_delay = probe.initialDelaySeconds,
        timeout = probe.timeoutSeconds,
        failure_threshold = probe.failureThreshold,
        success_threshold = probe.successThreshold,
        period = probe.periodSeconds,
    )

def _security_context(v: Values) -> SecurityContextDict | None:
    if v.securityContext:
        return v.securityContext
    if v.service.hostPort or v.tls.hostPort:
        # Binding a host port below 1024 needs NET_BIND_SERVICE.
        return {
            "allowPrivilegeEscalation": True,
            "capabilities": {"drop": ["ALL"], "add": ["NET_BIND_SERVICE"]},
        }
    return None

def _volume_mounts(v: Values) -> list[VolumeMountDict]:
    mounts: list[VolumeMountDict] = [{"name": _DATA_VOLUME, "mountPath": "/data"}]
    if v.spiffe.enabled:
        mount: VolumeMountDict = {
            "name": _SPIFFE_VOLUME,
            "mountPath": _spiffe_socket_dir(v),
            "readOnly": True,
        }
        mounts.append(mount)
    elif v.tls.enabled:
        mount = {
            "name": _TLS_VOLUME,
            "mountPath": v.tls.certPath,
            "readOnly": True,
        }
        mounts.append(mount)
    return mounts

def _volumes(ctx: Ctx) -> list[VolumeDict]:
    v = ctx.values
    volumes: list[VolumeDict] = [{"name": _DATA_VOLUME, "emptyDir": {}}]
    if v.spiffe.enabled:
        volume: VolumeDict = {
            "name": _SPIFFE_VOLUME,
            "csi": {"driver": v.spiffe.csiDriver, "readOnly": True},
        }
        volumes.append(volume)
    elif v.tls.enabled:
        volume = {
            "name": _TLS_VOLUME,
            "secret": {"secretName": tls_secret_name(ctx)},
        }
        volumes.append(volume)
    return volumes

def podinfo_container(ctx: Ctx, cache_server: str | None = None) -> Container:
    v = ctx.values
    startup = v.probes.startup
    tag = v.image.tag or ctx.package.app_version
    return Container(
        name = ctx.package.name,
        image = image_ref(v.image.repository, tag = tag),
        imagePullPolicy = v.image.pullPolicy,
        command = podinfo_args(ctx, cache_server),
        env = _env(v),
        ports = _ports(v),
        livenessProbe = _probe(ctx, "/healthz", v.probes.liveness),
        readinessProbe = _probe(ctx, "/readyz", v.probes.readiness),
        startupProbe = _probe(ctx, "/healthz", startup) if startup.enable else None,
        resources = v.resources,
        securityContext = _security_context(v),
        volumeMounts = _volume_mounts(v),
    )

def _topology_spread(ctx: Ctx, selector: dict[str, str]) -> list[Any]:
    """The constraints, with podinfo's selector where a constraint has none."""
    constraints: list[Any] = []
    for constraint in ctx.values.topologySpreadConstraints:
        c = dict(constraint)
        if "labelSelector" not in c:
            c["labelSelector"] = {"matchLabels": selector}
        constraints.append(c)
    return constraints

def deployment(ctx: Ctx, cache_server: str | None = None) -> Deployment:
    v = ctx.values
    labels = standard_labels(ctx)
    selector = selector_labels(ctx)

    prometheus = {
        "prometheus.io/scrape": "true",
        "prometheus.io/port": str(v.service.httpPort),
    }
    annotations = prometheus | v.podAnnotations
    topology_spread = _topology_spread(ctx, selector)

    return Deployment(
        metadata = {"name": fullname(ctx), "labels": labels},
        spec = {
            # With an HPA, the HPA owns the replica count.
            "replicas": None if v.hpa.enabled else v.replicaCount,
            "strategy": {
                "type": "RollingUpdate",
                "rollingUpdate": {"maxUnavailable": 1},
            },
            "selector": {"matchLabels": selector},
            "template": {
                "metadata": {"labels": labels, "annotations": annotations},
                "spec": {
                    "terminationGracePeriodSeconds": 30,
                    "serviceAccountName": service_account_name(ctx),
                    "imagePullSecrets": v.image.pullSecrets or None,
                    "securityContext": v.podSecurityContext or None,
                    "nodeSelector": v.nodeSelector or None,
                    "affinity": v.affinity or None,
                    "tolerations": v.tolerations or None,
                    "priorityClassName": v.priorityClassName or None,
                    "topologySpreadConstraints": topology_spread or None,
                    "containers": [podinfo_container(ctx, cache_server)],
                    "volumes": _volumes(ctx),
                },
            },
        },
    )
