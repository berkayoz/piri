load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "PodSpec")
load("@monitoring", MONITORING_API = "API")
load("//lib/certificate.star", CERTIFICATE_API = "API")

def _inventory(res: RenderResult) -> list[str]:
    return sorted(["%s/%s" % (o.kind, o.metadata.name) for o in res.objects()])

def _deploy(res: RenderResult, name: str = "podinfo") -> Deployment:
    return res.find(kind = "Deployment", name = name)

def _pod(res: RenderResult, name: str = "podinfo") -> PodSpec:
    return _deploy(res, name).spec.template.spec

def _container(res: RenderResult, name: str = "podinfo") -> Container:
    return _pod(res, name).containers[0]

def _flags(res: RenderResult, prefix: str, name: str = "podinfo") -> list[str]:
    return [a for a in _container(res, name).command if a.startswith(prefix)]

def test_default_objects(t: T) -> None:
    t.eq(_inventory(t.render()), ["Deployment/podinfo", "Service/podinfo"])

def test_default_command_matches_chart(t: T) -> None:
    expected = [
        "./podinfo",
        "--port=9898",
        "--prefix=/",
        "--port-metrics=9797",
        "--grpc-port=9999",
        "--grpc-service-name=podinfo",
        "--level=info",
        "--random-delay=false",
        "--random-error=false",
    ]
    t.eq(list(_container(t.render()).command), expected)

def test_image_tag_defaults_to_app_version(t: T) -> None:
    image = _container(t.render()).image
    t.eq(image, "ghcr.io/stefanprodan/podinfo:" + t.package.app_version)

    image = _container(t.render(values = {"image": {"tag": "6.0.0"}})).image
    t.eq(image, "ghcr.io/stefanprodan/podinfo:6.0.0")

def test_fullname(t: T) -> None:
    expected = ["Deployment/shop-podinfo", "Service/shop-podinfo"]
    t.eq(_inventory(t.render(name = "shop")), expected)

    # A release name that contains the package name is used as is, like the chart.
    expected = ["Deployment/podinfo-canary", "Service/podinfo-canary"]
    t.eq(_inventory(t.render(name = "podinfo-canary")), expected)

def test_redis_disabled(t: T) -> None:
    res = t.render()
    t.eq([o for o in res.objects() if o.metadata.name.endswith("-redis")], [])
    t.eq(_flags(res, "--cache-server"), [])

def test_redis_enabled(t: T) -> None:
    res = t.render(values = {"redis": {"enabled": True}})
    expected = [
        "ConfigMap/podinfo-redis",
        "Deployment/podinfo",
        "Deployment/podinfo-redis",
        "Service/podinfo",
        "Service/podinfo-redis",
    ]
    t.eq(_inventory(res), expected)
    t.eq(_flags(res, "--cache-server"), ["--cache-server=tcp://podinfo-redis:6379"])
    redis = _deploy(res, "podinfo-redis")
    t.eq(redis.metadata.annotations["piri.dev/source"], "redis@0.1.0")

def test_cache_server_follows_redis_service(t: T) -> None:
    values = {
        "redis": {
            "enabled": True,
            "config": {"service": {"port": 6380}},
        },
    }
    res = t.render(name = "shop", values = values)
    t.eq(res.find(kind = "Service", name = "shop-redis").spec.ports[0].port, 6380)
    flags = _flags(res, "--cache-server", "shop-podinfo")
    t.eq(flags, ["--cache-server=tcp://shop-redis:6380"])

def test_redis_values_are_forwarded(t: T) -> None:
    values: dict[str, Any] = {
        "redis": {"enabled": True, "config": {"maxMemory": "32mb"}},
    }
    res = t.render(values = values)
    config = res.find(kind = "ConfigMap", name = "podinfo-redis")
    t.contains(config.data["redis.conf"], "maxmemory 32mb\n")

    values = {"redis": {"enabled": True, "config": {"maxmemory": "32mb"}}}
    t.fails(lambda: t.render(values = values), "unknown key")

def test_redis_uses_service_account(t: T) -> None:
    values: dict[str, Any] = {
        "redis": {"enabled": True},
        "serviceAccount": {"enabled": True, "name": "web"},
    }
    res = t.render(values = values)
    t.eq(_pod(res, "podinfo-redis").serviceAccountName, "web")
    t.eq(_pod(res).serviceAccountName, "web")
    t.ne(res.find(kind = "ServiceAccount", name = "web"), None)

    # An explicit Redis ServiceAccount wins.
    values = {
        "redis": {"enabled": True, "config": {"serviceAccountName": "cache"}},
        "serviceAccount": {"enabled": True},
    }
    res = t.render(values = values)
    t.eq(_pod(res, "podinfo-redis").serviceAccountName, "cache")

def test_external_cache(t: T) -> None:
    res = t.render(values = {"cache": "tcp://redis.cache:6379"})
    t.eq(_flags(res, "--cache-server"), ["--cache-server=tcp://redis.cache:6379"])
    t.eq(res.find(kind = "ConfigMap"), None)

def test_hpa_replaces_replicas(t: T) -> None:
    t.eq(_deploy(t.render()).spec.replicas, 1)
    t.eq(t.render().find(kind = "HorizontalPodAutoscaler"), None)

    res = t.render(values = {"replicaCount": 2, "hpa": {"enabled": True, "cpu": 80}})
    t.eq(_deploy(res).spec.replicas, None)
    hpa = res.find(kind = "HorizontalPodAutoscaler")
    t.eq(hpa.spec.minReplicas, 2)
    t.eq(hpa.spec.maxReplicas, 10)
    t.eq(hpa.spec.scaleTargetRef.name, "podinfo")
    t.eq(hpa.spec.metrics[0].resource.target.averageUtilization, 80)

def test_hpa_validation(t: T) -> None:
    values: dict[str, Any] = {"replicaCount": 0, "hpa": {"enabled": True}}
    t.fails(lambda: t.render(values = values), "must be at least 1 when hpa.enabled")

    values = {"replicaCount": 5, "hpa": {"enabled": True, "maxReplicas": 3}}
    t.fails(lambda: t.render(values = values), "must be at least replicaCount (5)")

    values = {"hpa": {"enabled": True, "cpu": 150}}
    t.fails(lambda: t.render(values = values), ".hpa.cpu")

def test_pdb_needs_more_than_one_replica(t: T) -> None:
    pdb = {"podDisruptionBudget": {"minAvailable": "50%"}}
    t.eq(t.render(values = pdb).find(kind = "PodDisruptionBudget"), None)

    res = t.render(values = dict(pdb, replicaCount = 3))
    budget = res.find(kind = "PodDisruptionBudget")
    t.eq(budget.spec.minAvailable, "50%")
    t.eq(budget.spec.selector.matchLabels, _deploy(res).spec.selector.matchLabels)

    values: dict[str, Any] = {
        "podDisruptionBudget": {"minAvailable": 1, "maxUnavailable": 1},
    }
    t.fails(lambda: t.render(values = values), "not both")

    values = {"podDisruptionBudget": {"minAvailable": "half"}}
    t.fails(lambda: t.render(values = values), "none of the allowed alternatives")

def test_service_monitor_only_when_api_available(t: T) -> None:
    values: dict[str, Any] = {"serviceMonitor": {"enabled": True}}
    t.eq(t.render(values = values).find(kind = "ServiceMonitor"), None)
    t.eq(t.render(api_versions = [MONITORING_API]).find(kind = "ServiceMonitor"), None)

    values = {
        "prefix": "/api",
        "serviceMonitor": {
            "enabled": True,
            "interval": "30s",
            "additionalLabels": {"release": "prometheus"},
        },
    }
    res = t.render(
        api_versions = [MONITORING_API],
        namespace = "apps",
        values = values,
    )
    monitor = res.find(kind = "ServiceMonitor")
    t.eq(monitor.metadata.labels["release"], "prometheus")
    t.eq(monitor.spec.endpoints[0].port, "http")
    t.eq(monitor.spec.endpoints[0].path, "/api/metrics")
    t.eq(monitor.spec.endpoints[0].interval, "30s")
    t.eq(monitor.spec.namespaceSelector.matchNames, ["apps"])
    t.eq(monitor.spec.selector.matchLabels, res.find(kind = "Service").spec.selector)
    t.snapshot("service-monitor", res)

def test_certificate_only_when_api_available(t: T) -> None:
    values = {
        "tls": {"enabled": True},
        "certificate": {"create": True, "dnsNames": ["podinfo", "podinfo.default.svc"]},
    }
    t.eq(t.render(values = values).find(kind = "Certificate"), None)

    res = t.render(api_versions = [CERTIFICATE_API], values = values)
    cert = res.find(kind = "Certificate")
    t.eq(cert.spec.secretName, "podinfo-tls")
    t.eq(cert.spec.issuerRef.kind, "ClusterIssuer")
    t.eq(cert.metadata.namespace, "default")

    # The Deployment mounts the Secret the Certificate writes.
    volumes = _pod(res).volumes
    secrets = [vol.secret.secretName for vol in volumes if vol.name == "tls"]
    t.eq(secrets, ["podinfo-tls"])
    t.snapshot("certificate", res)

def test_ingress(t: T) -> None:
    res = t.render(values = {"ingress": {"enabled": True}})
    ingress = res.find(kind = "Ingress")
    t.eq(ingress.spec.rules[0].host, "podinfo.local")
    t.eq(ingress.spec.rules[0].http.paths[0].pathType, "ImplementationSpecific")
    t.eq(ingress.spec.rules[0].http.paths[0].backend.service.port.number, 9898)
    t.eq(ingress.spec.get("ingressClassName"), None)

def test_ingress_validation(t: T) -> None:
    values: dict[str, Any] = {"ingress": {"enabled": True, "hosts": []}}
    t.fails(lambda: t.render(values = values), "at least one host is required")

    values = {"ingress": {"enabled": True, "hosts": [{"host": "Not A Host"}]}}
    t.fails(lambda: t.render(values = values), "valid hostname")

    values = {"ingress": {"enabled": True}, "service": {"enabled": False}}
    t.fails(lambda: t.render(values = values), "requires service.enabled")

def test_service_disabled(t: T) -> None:
    res = t.render(values = {"service": {"enabled": False}})
    t.eq(_inventory(res), ["Deployment/podinfo"])

def test_node_port_only_for_node_port_services(t: T) -> None:
    svc = t.render(values = {"service": {"nodePort": 31198}}).find(kind = "Service")
    t.eq(svc.spec.ports[0].get("nodePort"), None)

    values = {"service": {"type": "NodePort", "nodePort": 31198}}
    svc = t.render(values = values).find(kind = "Service")
    t.eq(svc.spec.ports[0].nodePort, 31198)

def test_ports_must_differ(t: T) -> None:
    values = {"service": {"grpcPort": 9898}}
    message = "port 9898 is already used by service.httpPort"
    t.fails(lambda: t.render(values = values), message)

def test_disabled_ports(t: T) -> None:
    res = t.render(values = {"service": {"metricsPort": 0, "grpcPort": 0}})
    t.eq([p.name for p in _container(res).ports], ["http"])
    t.eq([p.name for p in res.find(kind = "Service").spec.ports], ["http"])
    t.eq(_flags(res, "--port-metrics") + _flags(res, "--grpc-port"), [])

def test_prefix_in_probes(t: T) -> None:
    container = _container(t.render(values = {"prefix": "/api/"}))
    t.eq(container.livenessProbe.exec.command[-1], "localhost:9898/api/healthz")
    t.eq(container.readinessProbe.exec.command[-1], "localhost:9898/api/readyz")
    t.eq(container.get("startupProbe"), None)

def test_tls_secret(t: T) -> None:
    res = t.render(values = {"tls": {"enabled": True}})
    t.eq(_flags(res, "--cert-path"), ["--cert-path=/data/cert"])
    ports = res.find(kind = "Service").spec.ports
    t.eq([p.name for p in ports], ["http", "https", "grpc"])

def test_spiffe_validation(t: T) -> None:
    values: dict[str, Any] = {"spiffe": {"enabled": True}}
    t.fails(lambda: t.render(values = values), "requires tls.enabled")

    values = {"tls": {"enabled": True}, "spiffe": {"backendMTLS": True}}
    t.fails(lambda: t.render(values = values), "requires spiffe.enabled")

    values = {
        "tls": {"enabled": True},
        "spiffe": {"enabled": True, "backendIDs": ["spiffe://x/y"]},
    }
    t.fails(lambda: t.render(values = values), "requires spiffe.backendMTLS")

def test_host_port_adds_net_bind_service(t: T) -> None:
    container = _container(t.render(values = {"service": {"hostPort": 80}}))
    t.eq(container.securityContext.capabilities.add, ["NET_BIND_SERVICE"])

    # An explicit securityContext wins, as in the chart.
    values = {
        "service": {"hostPort": 80},
        "securityContext": {"runAsNonRoot": True},
    }
    container = _container(t.render(values = values))
    t.eq(container.securityContext.get("capabilities"), None)

def test_pod_annotations_merge_with_prometheus_ones(t: T) -> None:
    values = {
        "podAnnotations": {"a": "b"},
        "service": {"httpPort": 8080, "externalPort": 80},
    }
    annotations = _deploy(t.render(values = values)).spec.template.metadata.annotations
    expected = {
        "a": "b",
        "prometheus.io/port": "8080",
        "prometheus.io/scrape": "true",
    }
    t.eq(annotations, expected)

def test_topology_spread_defaults_label_selector(t: T) -> None:
    values = {
        "topologySpreadConstraints": [
            {
                "maxSkew": 1,
                "topologyKey": "zone",
                "whenUnsatisfiable": "DoNotSchedule",
            },
            {
                "maxSkew": 1,
                "topologyKey": "host",
                "whenUnsatisfiable": "DoNotSchedule",
                "labelSelector": {"matchLabels": {"x": "y"}},
            },
        ],
    }
    res = t.render(values = values)
    constraints = _pod(res).topologySpreadConstraints
    selector = _deploy(res).spec.selector.matchLabels
    t.eq(constraints[0].labelSelector.matchLabels, selector)
    t.eq(constraints[1].labelSelector.matchLabels, {"x": "y"})

def test_notes(t: T) -> None:
    t.contains(t.render().notes, "port-forward deploy/podinfo 8080:9898")
    notes = t.render(values = {"ingress": {"enabled": True}}).notes
    t.contains(notes, "http://podinfo.local/")
    t.contains(t.render(values = {"service": {"type": "NodePort"}}).notes, "NODE_PORT")

def test_passes_policy(t: T) -> None:
    t.eq(t.policy(t.render()), [])

    values: dict[str, Any] = {
        "redis": {"enabled": True},
        "serviceAccount": {"enabled": True},
    }
    t.eq(t.policy(t.render(values = values)), [])

    values = {
        "replicaCount": 2,
        "hpa": {"enabled": True},
        "podDisruptionBudget": {"maxUnavailable": 1},
        "ingress": {"enabled": True},
        "serviceMonitor": {"enabled": True},
        "tls": {"enabled": True},
        "certificate": {"create": True},
    }
    res = t.render(api_versions = [MONITORING_API, CERTIFICATE_API], values = values)
    t.eq(t.policy(res), [])

def test_null_removes_a_default_limit(t: T) -> None:
    res = t.render(values = {"resources": {"limits": {"memory": None}}})
    resources = _container(res).resources
    t.eq(resources.limits, {})
    t.eq(resources.requests["memory"], "16Mi")
    t.eq([violation.rule for violation in t.policy(res)], ["PIRI002"])

def test_partial_resources_keep_default_limit(t: T) -> None:
    values = {"resources": {"requests": {"cpu": "1m", "memory": "16Mi"}}}
    res = t.render(values = values)
    resources = _container(res).resources
    t.eq(resources.requests["cpu"], "1m")
    t.eq(resources.limits["memory"], "128Mi")
    t.eq(t.policy(res), [])
