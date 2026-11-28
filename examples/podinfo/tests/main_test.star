SERVICE_MONITOR = "monitoring.coreos.com/v1/ServiceMonitor"
CERTIFICATE = "cert-manager.io/v1/Certificate"

def _inventory(res):
    return sorted(["%s/%s" % (o.kind, o.metadata.name) for o in res.objects()])

def _deploy(res):
    return res.find(kind = "Deployment", name = "podinfo")

def _container(res):
    return _deploy(res).spec.template.spec.containers[0]

def _flags(res, prefix):
    return [a for a in _container(res).command if a.startswith(prefix)]

def test_default_objects(t):
    t.eq(_inventory(t.render()), ["Deployment/podinfo", "Service/podinfo"])

def test_default_command_matches_chart(t):
    t.eq(list(_container(t.render()).command), [
        "./podinfo",
        "--port=9898",
        "--prefix=/",
        "--port-metrics=9797",
        "--grpc-port=9999",
        "--grpc-service-name=podinfo",
        "--level=info",
        "--random-delay=false",
        "--random-error=false",
    ])

def test_image_tag_defaults_to_app_version(t):
    t.eq(_container(t.render()).image, "ghcr.io/stefanprodan/podinfo:" + t.package.app_version)
    t.eq(_container(t.render(values = {"image": {"tag": "6.0.0"}})).image, "ghcr.io/stefanprodan/podinfo:6.0.0")

def test_fullname(t):
    t.eq(_inventory(t.render(name = "shop")), ["Deployment/shop-podinfo", "Service/shop-podinfo"])

    # A release name that contains the package name is used as is, like the chart.
    t.eq(_inventory(t.render(name = "podinfo-canary")), ["Deployment/podinfo-canary", "Service/podinfo-canary"])

def test_redis_disabled(t):
    res = t.render()
    t.eq([o for o in res.objects() if o.metadata.name.endswith("-redis")], [])
    t.eq(_flags(res, "--cache-server"), [])

def test_redis_enabled(t):
    res = t.render(values = {"redis": {"enabled": True}})
    t.eq(_inventory(res), [
        "ConfigMap/podinfo-redis",
        "Deployment/podinfo",
        "Deployment/podinfo-redis",
        "Service/podinfo",
        "Service/podinfo-redis",
    ])
    t.eq(_flags(res, "--cache-server"), ["--cache-server=tcp://podinfo-redis:6379"])
    redis = res.find(kind = "Deployment", name = "podinfo-redis")
    t.eq(redis.metadata.annotations["piri.dev/source"], "redis@0.1.0")

def test_cache_server_follows_redis_service(t):
    res = t.render(name = "shop", values = {"redis": {"enabled": True, "config": {"service": {"port": 6380}}}})
    t.eq(res.find(kind = "Service", name = "shop-redis").spec.ports[0].port, 6380)
    c = res.find(kind = "Deployment", name = "shop-podinfo").spec.template.spec.containers[0]
    t.eq([a for a in c.command if a.startswith("--cache-server")], ["--cache-server=tcp://shop-redis:6380"])

def test_redis_values_are_forwarded(t):
    res = t.render(values = {"redis": {"enabled": True, "config": {"maxMemory": "32mb"}}})
    t.contains(res.find(kind = "ConfigMap", name = "podinfo-redis").data["redis.conf"], "maxmemory 32mb\n")
    t.fails(lambda: t.render(values = {"redis": {"enabled": True, "config": {"maxmemory": "32mb"}}}), "unknown key")

def test_redis_uses_service_account(t):
    res = t.render(values = {"redis": {"enabled": True}, "serviceAccount": {"enabled": True, "name": "web"}})
    t.eq(res.find(kind = "Deployment", name = "podinfo-redis").spec.template.spec.serviceAccountName, "web")
    t.eq(_deploy(res).spec.template.spec.serviceAccountName, "web")
    t.ne(res.find(kind = "ServiceAccount", name = "web"), None)

    # An explicit Redis ServiceAccount wins.
    res = t.render(values = {
        "redis": {"enabled": True, "config": {"serviceAccountName": "cache"}},
        "serviceAccount": {"enabled": True},
    })
    t.eq(res.find(kind = "Deployment", name = "podinfo-redis").spec.template.spec.serviceAccountName, "cache")

def test_external_cache(t):
    res = t.render(values = {"cache": "tcp://redis.cache:6379"})
    t.eq(_flags(res, "--cache-server"), ["--cache-server=tcp://redis.cache:6379"])
    t.eq(res.find(kind = "ConfigMap"), None)

def test_hpa_replaces_replicas(t):
    t.eq(_deploy(t.render()).spec.replicas, 1)
    t.eq(t.render().find(kind = "HorizontalPodAutoscaler"), None)

    res = t.render(values = {"replicaCount": 2, "hpa": {"enabled": True, "cpu": 80}})
    t.eq(_deploy(res).spec.replicas, None)
    hpa = res.find(kind = "HorizontalPodAutoscaler")
    t.eq(hpa.spec.minReplicas, 2)
    t.eq(hpa.spec.maxReplicas, 10)
    t.eq(hpa.spec.scaleTargetRef.name, "podinfo")
    t.eq(hpa.spec.metrics[0].resource.target.averageUtilization, 80)

def test_hpa_validation(t):
    t.fails(lambda: t.render(values = {"replicaCount": 0, "hpa": {"enabled": True}}), "must be at least 1 when hpa.enabled")
    t.fails(lambda: t.render(values = {"replicaCount": 5, "hpa": {"enabled": True, "maxReplicas": 3}}), "must be at least replicaCount (5)")
    t.fails(lambda: t.render(values = {"hpa": {"enabled": True, "cpu": 150}}), ".hpa.cpu")

def test_pdb_needs_more_than_one_replica(t):
    pdb = {"podDisruptionBudget": {"minAvailable": "50%"}}
    t.eq(t.render(values = pdb).find(kind = "PodDisruptionBudget"), None)
    res = t.render(values = dict(pdb, replicaCount = 3))
    p = res.find(kind = "PodDisruptionBudget")
    t.eq(p.spec.minAvailable, "50%")
    t.eq(p.spec.selector.matchLabels, _deploy(res).spec.selector.matchLabels)
    t.fails(lambda: t.render(values = {"podDisruptionBudget": {"minAvailable": 1, "maxUnavailable": 1}}), "not both")
    t.fails(lambda: t.render(values = {"podDisruptionBudget": {"minAvailable": "half"}}), "none of the allowed alternatives")

def test_service_monitor_only_when_api_available(t):
    values = {"serviceMonitor": {"enabled": True}}
    t.eq(t.render(values = values).find(kind = "ServiceMonitor"), None)
    t.eq(t.render(api_versions = [SERVICE_MONITOR]).find(kind = "ServiceMonitor"), None)

    res = t.render(api_versions = [SERVICE_MONITOR], namespace = "apps", values = {
        "prefix": "/api",
        "serviceMonitor": {"enabled": True, "interval": "30s", "additionalLabels": {"release": "prometheus"}},
    })
    sm = res.find(kind = "ServiceMonitor")
    t.eq(sm.metadata.labels["release"], "prometheus")
    t.eq(sm.spec.endpoints[0].port, "http")
    t.eq(sm.spec.endpoints[0].path, "/api/metrics")
    t.eq(sm.spec.endpoints[0].interval, "30s")
    t.eq(sm.spec.namespaceSelector.matchNames, ["apps"])
    t.eq(sm.spec.selector.matchLabels, res.find(kind = "Service").spec.selector)
    t.snapshot("service-monitor", res)

def test_certificate_only_when_api_available(t):
    values = {"tls": {"enabled": True}, "certificate": {"create": True, "dnsNames": ["podinfo", "podinfo.default.svc"]}}
    t.eq(t.render(values = values).find(kind = "Certificate"), None)

    res = t.render(api_versions = [CERTIFICATE], values = values)
    cert = res.find(kind = "Certificate")
    t.eq(cert.spec.secretName, "podinfo-tls")
    t.eq(cert.spec.issuerRef.kind, "ClusterIssuer")
    t.eq(cert.metadata.namespace, "default")

    # The Deployment mounts the Secret the Certificate writes.
    vols = _deploy(res).spec.template.spec.volumes
    t.eq([v.secret.secretName for v in vols if v.name == "tls"], ["podinfo-tls"])
    t.snapshot("certificate", res)

def test_ingress(t):
    res = t.render(values = {"ingress": {"enabled": True}})
    ing = res.find(kind = "Ingress")
    t.eq(ing.spec.rules[0].host, "podinfo.local")
    t.eq(ing.spec.rules[0].http.paths[0].pathType, "ImplementationSpecific")
    t.eq(ing.spec.rules[0].http.paths[0].backend.service.port.number, 9898)
    t.eq(ing.spec.get("ingressClassName"), None)

def test_ingress_validation(t):
    t.fails(lambda: t.render(values = {"ingress": {"enabled": True, "hosts": []}}), "at least one host is required")
    t.fails(lambda: t.render(values = {"ingress": {"enabled": True, "hosts": [{"host": "Not A Host"}]}}), "valid hostname")
    t.fails(lambda: t.render(values = {"ingress": {"enabled": True}, "service": {"enabled": False}}), "requires service.enabled")

def test_service_disabled(t):
    t.eq(_inventory(t.render(values = {"service": {"enabled": False}})), ["Deployment/podinfo"])

def test_node_port_only_for_node_port_services(t):
    t.eq(t.render(values = {"service": {"nodePort": 31198}}).find(kind = "Service").spec.ports[0].get("nodePort"), None)
    svc = t.render(values = {"service": {"type": "NodePort", "nodePort": 31198}}).find(kind = "Service")
    t.eq(svc.spec.ports[0].nodePort, 31198)

def test_ports_must_differ(t):
    t.fails(lambda: t.render(values = {"service": {"grpcPort": 9898}}), "port 9898 is already used by service.httpPort")

def test_disabled_ports(t):
    res = t.render(values = {"service": {"metricsPort": 0, "grpcPort": 0}})
    t.eq([p.name for p in _container(res).ports], ["http"])
    t.eq([p.name for p in res.find(kind = "Service").spec.ports], ["http"])
    t.eq(_flags(res, "--port-metrics") + _flags(res, "--grpc-port"), [])

def test_prefix_in_probes(t):
    c = _container(t.render(values = {"prefix": "/api/"}))
    t.eq(c.livenessProbe.exec.command[-1], "localhost:9898/api/healthz")
    t.eq(c.readinessProbe.exec.command[-1], "localhost:9898/api/readyz")
    t.eq(c.get("startupProbe"), None)

def test_tls_secret(t):
    res = t.render(values = {"tls": {"enabled": True}})
    t.eq(_flags(res, "--cert-path"), ["--cert-path=/data/cert"])
    t.eq([p.name for p in res.find(kind = "Service").spec.ports], ["http", "https", "grpc"])

def test_spiffe_validation(t):
    t.fails(lambda: t.render(values = {"spiffe": {"enabled": True}}), "requires tls.enabled")
    t.fails(lambda: t.render(values = {"tls": {"enabled": True}, "spiffe": {"backendMTLS": True}}), "requires spiffe.enabled")
    t.fails(lambda: t.render(values = {"tls": {"enabled": True}, "spiffe": {"enabled": True, "backendIDs": ["spiffe://x/y"]}}), "requires spiffe.backendMTLS")

def test_host_port_adds_net_bind_service(t):
    c = _container(t.render(values = {"service": {"hostPort": 80}}))
    t.eq(c.securityContext.capabilities.add, ["NET_BIND_SERVICE"])

    # An explicit securityContext wins, as in the chart.
    c = _container(t.render(values = {"service": {"hostPort": 80}, "securityContext": {"runAsNonRoot": True}}))
    t.eq(c.securityContext.get("capabilities"), None)

def test_pod_annotations_merge_with_prometheus_ones(t):
    ann = _deploy(t.render(values = {"podAnnotations": {"a": "b"}, "service": {"httpPort": 8080, "externalPort": 80}})).spec.template.metadata.annotations
    t.eq(ann, {"a": "b", "prometheus.io/port": "8080", "prometheus.io/scrape": "true"})

def test_topology_spread_defaults_label_selector(t):
    res = t.render(values = {"topologySpreadConstraints": [
        {"maxSkew": 1, "topologyKey": "zone", "whenUnsatisfiable": "DoNotSchedule"},
        {"maxSkew": 1, "topologyKey": "host", "whenUnsatisfiable": "DoNotSchedule", "labelSelector": {"matchLabels": {"x": "y"}}},
    ]})
    tsc = _deploy(res).spec.template.spec.topologySpreadConstraints
    t.eq(tsc[0].labelSelector.matchLabels, _deploy(res).spec.selector.matchLabels)
    t.eq(tsc[1].labelSelector.matchLabels, {"x": "y"})

def test_notes(t):
    t.contains(t.render().notes, "port-forward deploy/podinfo 8080:9898")
    t.contains(t.render(values = {"ingress": {"enabled": True}}).notes, "http://podinfo.local/")
    t.contains(t.render(values = {"service": {"type": "NodePort"}}).notes, "NODE_PORT")

def test_passes_policy(t):
    t.eq(t.policy(t.render()), [])
    t.eq(t.policy(t.render(values = {"redis": {"enabled": True}, "serviceAccount": {"enabled": True}})), [])
    t.eq(t.policy(t.render(api_versions = [SERVICE_MONITOR, CERTIFICATE], values = {
        "replicaCount": 2,
        "hpa": {"enabled": True},
        "podDisruptionBudget": {"maxUnavailable": 1},
        "ingress": {"enabled": True},
        "serviceMonitor": {"enabled": True},
        "tls": {"enabled": True},
        "certificate": {"create": True},
    })), [])

def test_null_removes_a_default_limit(t):
    res = t.render(values = {"resources": {"limits": {"memory": None}}})
    r = res.find(kind = "Deployment").spec.template.spec.containers[0].resources
    t.eq(r.limits, {})
    t.eq(r.requests["memory"], "16Mi")
    t.eq([v.rule for v in t.policy(res)], ["PIRI002"])

def test_partial_resources_keep_default_limit(t):
    res = t.render(values = {"resources": {"requests": {"cpu": "1m", "memory": "16Mi"}}})
    r = res.find(kind = "Deployment").spec.template.spec.containers[0].resources
    t.eq(r.requests["cpu"], "1m")
    t.eq(r.limits["memory"], "128Mi")
    t.eq(t.policy(res), [])
