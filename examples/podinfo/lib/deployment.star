"""The podinfo Deployment."""

load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container")
load("@std//images", image_ref = "format")
load("@std//labels", "selector_labels", "standard_labels")
load("@std//names", "fullname")
load("@std//probes", exec_probe = "exec")
load("//lib/names.star", "http_path", "service_account_name", "tls_secret_name")

def _spiffe_socket_dir(v):
    path = v.spiffe.endpointSocket.removeprefix("unix://")
    return path[:path.rfind("/")]

def podinfo_args(ctx, cache_server = None):
    """The podinfo command line. cache_server overrides values.cache."""
    v = ctx.values
    svc = v.service
    args = [
        "./podinfo",
        "--port=%d" % svc.httpPort,
        "--prefix=%s" % v.prefix,
    ]
    if v.host:
        args.append("--host=" + v.host)
    if v.tls.enabled:
        args.append("--secure-port=%d" % v.tls.port)
    if v.spiffe.enabled:
        args.append("--spiffe-endpoint-socket=" + v.spiffe.endpointSocket)
        args.extend(["--spiffe-authorized-ids=" + i for i in v.spiffe.authorizedIDs])
        if v.spiffe.backendMTLS:
            args.append("--spiffe-backend-mtls")
            args.extend(["--spiffe-backend-ids=" + i for i in v.spiffe.backendIDs])
    elif v.tls.enabled:
        args.append("--cert-path=" + v.tls.certPath)
    if svc.metricsPort:
        args.append("--port-metrics=%d" % svc.metricsPort)
    if svc.grpcPort:
        args.append("--grpc-port=%d" % svc.grpcPort)
    if svc.grpcService:
        args.append("--grpc-service-name=" + svc.grpcService)
    args.extend(["--backend-url=" + b for b in v.backends])
    cache = cache_server or v.cache
    if cache:
        args.append("--cache-server=" + cache)
    args.append("--level=" + v.logLevel)
    args.append("--random-delay=%s" % ("true" if v.faults.delay else "false"))
    args.append("--random-error=%s" % ("true" if v.faults.error else "false"))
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

def _env(v):
    env = []
    if v.ui.message:
        env.append({"name": "PODINFO_UI_MESSAGE", "value": v.ui.message})
    if v.ui.logo:
        env.append({"name": "PODINFO_UI_LOGO", "value": v.ui.logo})
    if v.ui.color:
        env.append({"name": "PODINFO_UI_COLOR", "value": v.ui.color})
    if v.backend:
        env.append({"name": "PODINFO_BACKEND_URL", "value": v.backend})
    env.extend(v.extraEnvs)
    return env

def _ports(v):
    http = {"name": "http", "containerPort": v.service.httpPort, "protocol": "TCP"}
    if v.service.hostPort:
        http["hostPort"] = v.service.hostPort
    ports = [http]
    if v.tls.enabled:
        https = {"name": "https", "containerPort": v.tls.port, "protocol": "TCP"}
        if v.tls.hostPort:
            https["hostPort"] = v.tls.hostPort
        ports.append(https)
    if v.service.metricsPort:
        ports.append({"name": "http-metrics", "containerPort": v.service.metricsPort, "protocol": "TCP"})
    if v.service.grpcPort:
        ports.append({"name": "grpc", "containerPort": v.service.grpcPort, "protocol": "TCP"})
    return ports

def _probe(ctx, path, p):
    return exec_probe(
        ["podcli", "check", "http", "localhost:%d%s" % (ctx.values.service.httpPort, http_path(ctx, path))],
        initial_delay = p.initialDelaySeconds,
        timeout = p.timeoutSeconds,
        failure_threshold = p.failureThreshold,
        success_threshold = p.successThreshold,
        period = p.periodSeconds,
    )

def _security_context(v):
    if v.securityContext:
        return v.securityContext
    if v.service.hostPort or v.tls.hostPort:
        # Binding a host port below 1024 needs NET_BIND_SERVICE.
        return {
            "allowPrivilegeEscalation": True,
            "capabilities": {"drop": ["ALL"], "add": ["NET_BIND_SERVICE"]},
        }
    return None

def podinfo_container(ctx, cache_server = None):
    v = ctx.values
    mounts = [{"name": "data", "mountPath": "/data"}]
    if v.spiffe.enabled:
        mounts.append({"name": "spiffe-workload-api", "mountPath": _spiffe_socket_dir(v), "readOnly": True})
    elif v.tls.enabled:
        mounts.append({"name": "tls", "mountPath": v.tls.certPath, "readOnly": True})
    c = Container(
        name = ctx.package.name,
        image = image_ref(v.image.repository, tag = v.image.tag or ctx.package.app_version),
        imagePullPolicy = v.image.pullPolicy,
        command = podinfo_args(ctx, cache_server),
        env = _env(v),
        ports = _ports(v),
        livenessProbe = _probe(ctx, "/healthz", v.probes.liveness),
        readinessProbe = _probe(ctx, "/readyz", v.probes.readiness),
        resources = v.resources,
        volumeMounts = mounts,
    )
    if v.probes.startup.enable:
        c.startupProbe = _probe(ctx, "/healthz", v.probes.startup)
    sc = _security_context(v)
    if sc:
        c.securityContext = sc
    return c

def _topology_spread(ctx):
    out = []
    for tsc in ctx.values.topologySpreadConstraints:
        tsc = dict(tsc)
        if "labelSelector" not in tsc:
            tsc["labelSelector"] = {"matchLabels": selector_labels(ctx)}
        out.append(tsc)
    return out

def deployment(ctx, cache_server = None):
    v = ctx.values
    name = fullname(ctx)

    annotations = {
        "prometheus.io/scrape": "true",
        "prometheus.io/port": str(v.service.httpPort),
    }
    annotations.update(v.podAnnotations)

    volumes = [{"name": "data", "emptyDir": {}}]
    if v.spiffe.enabled:
        volumes.append({"name": "spiffe-workload-api", "csi": {"driver": v.spiffe.csiDriver, "readOnly": True}})
    elif v.tls.enabled:
        volumes.append({"name": "tls", "secret": {"secretName": tls_secret_name(ctx)}})

    pod = {
        "terminationGracePeriodSeconds": 30,
        "containers": [podinfo_container(ctx, cache_server)],
        "volumes": volumes,
    }
    sa = service_account_name(ctx)
    if sa:
        pod["serviceAccountName"] = sa
    optional = {
        "imagePullSecrets": v.image.pullSecrets,
        "securityContext": v.podSecurityContext,
        "nodeSelector": v.nodeSelector,
        "affinity": v.affinity,
        "tolerations": v.tolerations,
        "priorityClassName": v.priorityClassName,
        "topologySpreadConstraints": _topology_spread(ctx),
    }
    for k, val in optional.items():
        if val:
            pod[k] = val

    spec = {
        "strategy": {"type": "RollingUpdate", "rollingUpdate": {"maxUnavailable": 1}},
        "selector": {"matchLabels": selector_labels(ctx)},
        "template": {
            "metadata": {"labels": standard_labels(ctx), "annotations": annotations},
            "spec": pod,
        },
    }
    if not v.hpa.enabled:
        # With an HPA, the HPA owns the replica count.
        spec["replicas"] = v.replicaCount

    return Deployment(
        metadata = {"name": name, "labels": standard_labels(ctx)},
        spec = spec,
    )
