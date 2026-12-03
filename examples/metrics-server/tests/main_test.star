load("@k8s//apps/v1", "Deployment")
load("@k8s//core/v1", "Container", "PodSpec")
load("@monitoring", MONITORING_API = "API")
load("@std//objects", "filter")
load("//lib/workload.star", "PORT_NAME")

_IMAGE = "registry.k8s.io/metrics-server/metrics-server"

def _deploy(res: RenderResult) -> Deployment:
    return res.find(kind = "Deployment")

def _pod(res: RenderResult) -> PodSpec:
    return _deploy(res).spec.template.spec

def _container(res: RenderResult) -> Container:
    return _pod(res).containers[0]

def _rules(violations: list[Any]) -> list[str]:
    return sorted([violation.rule for violation in violations])

def test_default_objects(t: T) -> None:
    res = t.render(namespace = "kube-system")
    kinds = sorted(["%s/%s" % (o.kind, o.metadata.name) for o in res.objects()])
    expected = [
        "APIService/v1beta1.metrics.k8s.io",
        "ClusterRole/system:metrics-server",
        "ClusterRole/system:metrics-server-aggregated-reader",
        "ClusterRoleBinding/metrics-server:system:auth-delegator",
        "ClusterRoleBinding/system:metrics-server",
        "Deployment/metrics-server",
        "RoleBinding/metrics-server-auth-reader",
        "Service/metrics-server",
        "ServiceAccount/metrics-server",
    ]
    t.eq(kinds, expected)

def test_default_args(t: T) -> None:
    expected = [
        "--secure-port=10250",
        "--cert-dir=/tmp",
        "--kubelet-preferred-address-types=InternalIP,ExternalIP,Hostname",
        "--kubelet-use-node-status-port",
        "--metric-resolution=15s",
    ]
    t.eq(_container(t.render()).args, expected)

def test_args_assembly(t: T) -> None:
    values = {
        "containerPort": 4443,
        "kubelet": {
            "preferredAddressTypes": ["Hostname", "InternalIP"],
            "useNodeStatusPort": False,
            "insecureTLS": True,
        },
        "metricResolution": "1m",
        "metrics": {"enabled": True},
        "tls": {"type": "existingSecret", "existingSecret": {"name": "tls"}},
        "args": ["--v=4", "--requestheader-allowed-names=front-proxy-client"],
    }
    res = t.render(values = values)
    expected = [
        "--secure-port=4443",
        "--cert-dir=/tmp",
        "--kubelet-preferred-address-types=Hostname,InternalIP",
        "--kubelet-insecure-tls",
        "--metric-resolution=1m",
        "--authorization-always-allow-paths=/metrics",
        "--tls-cert-file=/tmp/tls-certs/tls.crt",
        "--tls-private-key-file=/tmp/tls-certs/tls.key",
        "--v=4",
        "--requestheader-allowed-names=front-proxy-client",
    ]
    t.eq(_container(res).args, expected)
    t.eq(_container(res).ports[0].containerPort, 4443)

def test_managed_flags_rejected_in_args(t: T) -> None:
    t.fails(
        lambda: t.render(values = {"args": ["--secure-port=4443"]}),
        "--secure-port is set by the package; use .containerPort instead",
    )
    t.fails(
        lambda: t.render(values = {"args": ["--kubelet-insecure-tls"]}),
        "use .kubelet.insecureTLS instead",
    )

def test_metric_resolution_minimum(t: T) -> None:
    too_short = {"metricResolution": "5s"}
    t.fails(lambda: t.render(values = too_short), "must be at least 10s")
    not_a_duration = {"metricResolution": "fast"}
    t.fails(lambda: t.render(values = not_a_duration), "metricResolution")

def test_image_tag_defaults_to_v_app_version(t: T) -> None:
    t.eq(_container(t.render()).image, _IMAGE + ":v" + t.package.app_version)

    res = t.render(values = {"image": {"tag": "v0.9.1"}})
    t.eq(_container(res).image, _IMAGE + ":v0.9.1")

def test_api_service_points_at_service(t: T) -> None:
    values = {"service": {"port": 8443}}
    res = t.render(name = "ms", namespace = "monitoring", values = values)
    svc = res.find(kind = "Service")
    api = res.find(kind = "APIService", name = "v1beta1.metrics.k8s.io")
    t.eq(api.spec.service.name, svc.metadata.name)
    t.eq(api.spec.service.namespace, svc.metadata.namespace)
    t.eq(api.spec.service.port, svc.spec.ports[0].port)
    t.eq(api.spec.service.port, 8443)
    t.eq(svc.spec.ports[0].targetPort, PORT_NAME)
    t.eq(_container(res).ports[0].name, PORT_NAME)
    t.eq(api.spec.group, "metrics.k8s.io")
    t.eq(api.spec.version, "v1beta1")

def test_api_service_tls_options(t: T) -> None:
    insecure = t.render().find(kind = "APIService")
    t.eq(insecure.spec.insecureSkipTLSVerify, True)
    t.eq(insecure.spec.get("caBundle"), None)

    pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
    values = {"apiService": {"insecureSkipTLSVerify": False, "caBundle": pem}}
    verified = t.render(values = values).find(kind = "APIService")
    t.eq(verified.spec.get("insecureSkipTLSVerify"), None)
    t.eq(base64.decode(verified.spec.caBundle), pem)

    t.fails(
        lambda: t.render(values = {"apiService": {"caBundle": pem}}),
        "must be false when apiService.caBundle is set",
    )

def test_api_service_can_be_disabled(t: T) -> None:
    res = t.render(values = {"apiService": {"create": False}})
    t.eq(res.find(kind = "APIService"), None)

def test_cert_manager_wiring(t: T) -> None:
    values = {
        "tls": {"type": "cert-manager"},
        "apiService": {"insecureSkipTLSVerify": False},
    }
    res = t.render(name = "ms", namespace = "kube-system", values = values)
    cert = res.find(kind = "Certificate")
    t.eq(cert.spec.issuerRef.name, res.find(kind = "Issuer").metadata.name)
    dns_names = [
        "ms-metrics-server.kube-system",
        "ms-metrics-server.kube-system.svc",
        "ms-metrics-server.kube-system.svc.cluster.local",
    ]
    t.eq(cert.spec.dnsNames, dns_names)

    annotations = res.find(kind = "APIService").metadata.annotations
    inject_from = annotations["cert-manager.io/inject-ca-from"]
    t.eq(inject_from, "kube-system/ms-metrics-server")

    volumes = {volume.name: volume for volume in _pod(res).volumes}
    t.eq(volumes["certs"].secret.secretName, cert.spec.secretName)

def test_cert_manager_requires_verification(t: T) -> None:
    t.fails(
        lambda: t.render(values = {"tls": {"type": "cert-manager"}}),
        "must be false when cert-manager injects the CA bundle",
    )

def test_existing_issuer_skips_issuer(t: T) -> None:
    issuer = {"enabled": True, "kind": "ClusterIssuer", "name": "ca"}
    values = {
        "tls": {
            "type": "cert-manager",
            "certManager": {"existingIssuer": issuer},
        },
        "apiService": {"insecureSkipTLSVerify": False},
    }
    res = t.render(values = values)
    t.eq(res.find(kind = "Issuer"), None)
    t.eq(res.find(kind = "Certificate").spec.issuerRef.kind, "ClusterIssuer")

def test_auth_reader_binding_in_kube_system(t: T) -> None:
    res = t.render(name = "ms", namespace = "monitoring")
    binding = res.find(kind = "RoleBinding", name = "ms-metrics-server-auth-reader")
    t.eq(binding.metadata.namespace, "kube-system")
    t.eq(binding.roleRef.name, "extension-apiserver-authentication-reader")
    t.eq(binding.subjects[0].namespace, "monitoring")
    t.eq(binding.subjects[0].name, res.find(kind = "ServiceAccount").metadata.name)

    # spec.multiNamespace allows it: no PIRI007, in or outside kube-system.
    t.eq([violation for violation in t.policy(res) if violation.rule == "PIRI007"], [])

def test_aggregated_reader_labels(t: T) -> None:
    res = t.render()
    name = "system:metrics-server-aggregated-reader"
    role = res.find(kind = "ClusterRole", name = name)
    for verb in ("admin", "edit", "view"):
        label = "rbac.authorization.k8s.io/aggregate-to-" + verb
        t.eq(role.metadata.labels[label], "true")
    t.eq(role.rules[0].apiGroups, ["metrics.k8s.io"])

def test_rbac_disabled(t: T) -> None:
    values = {"rbac": {"create": False}, "addonResizer": {"enabled": True}}
    res = t.render(values = values)
    rbac_kinds = [
        o.kind
        for o in res.objects()
        if o.kind.startswith("Cluster") or o.kind.startswith("Role")
    ]
    t.eq(rbac_kinds, [])

def test_external_service_account(t: T) -> None:
    res = t.render(values = {"serviceAccount": {"create": False}})
    t.eq(res.find(kind = "ServiceAccount"), None)
    t.eq(_pod(res).serviceAccountName, "default")

    binding = res.find(kind = "ClusterRoleBinding", name = "system:metrics-server")
    t.eq(binding.subjects[0].name, "default")

def test_fullname_overrides(t: T) -> None:
    prod = _deploy(t.render(name = "metrics-server-prod"))
    t.eq(prod.metadata.name, "metrics-server-prod")
    t.eq(_deploy(t.render(name = "prod")).metadata.name, "prod-metrics-server")
    t.eq(_deploy(t.render(values = {"fullnameOverride": "ms"})).metadata.name, "ms")

    res = t.render(name = "prod", values = {"nameOverride": "metrics"})
    t.eq(_deploy(res).metadata.name, "prod-metrics")
    t.eq(_deploy(res).spec.selector.matchLabels["app.kubernetes.io/name"], "metrics")

def test_pdb(t: T) -> None:
    t.eq(t.render().find(kind = "PodDisruptionBudget"), None)

    values = {"podDisruptionBudget": {"enabled": True, "maxUnavailable": "50%"}}
    pdb = t.render(values = values).find(kind = "PodDisruptionBudget")
    t.eq(pdb.spec.maxUnavailable, "50%")
    t.eq(pdb.spec.selector.matchLabels, _deploy(t.render()).spec.selector.matchLabels)

    t.fails(
        lambda: t.render(values = {"podDisruptionBudget": {"enabled": True}}),
        "set minAvailable or maxUnavailable when enabled",
    )
    both = {"enabled": True, "minAvailable": 1, "maxUnavailable": 1}
    t.fails(lambda: t.render(values = {"podDisruptionBudget": both}), "not both")

def test_topology_spread_defaults_label_selector(t: T) -> None:
    spread = {
        "maxSkew": 1,
        "topologyKey": "topology.kubernetes.io/zone",
        "whenUnsatisfiable": "ScheduleAnyway",
    }
    custom = spread | {"labelSelector": {"matchLabels": {"app": "x"}}}
    res = t.render(values = {"topologySpreadConstraints": [spread, custom]})
    got = _pod(res).topologySpreadConstraints
    t.eq(got[0].labelSelector.matchLabels, _deploy(res).spec.selector.matchLabels)
    t.eq(got[1].labelSelector.matchLabels, {"app": "x"})

def test_host_network(t: T) -> None:
    res = t.render(values = {"hostNetwork": {"enabled": True}, "containerPort": 4443})
    t.eq(_pod(res).hostNetwork, True)
    t.eq(_rules(t.policy(res)), ["PIRI002", "PIRI003"])

    t.fails(
        lambda: t.render(values = {"hostNetwork": {"enabled": True}}),
        "10250 is the kubelet's port",
    )
    values = {
        "hostNetwork": {"enabled": True},
        "containerPort": 4443,
        "hostUsers": False,
    }
    t.fails(lambda: t.render(values = values), "can't use a user namespace")

def test_addon_resizer(t: T) -> None:
    res = t.render(values = {"addonResizer": {"enabled": True}})
    containers = _pod(res).containers
    t.eq([c.name for c in containers], ["metrics-server", "metrics-server-nanny"])
    t.contains(containers[1].command, "--deployment=metrics-server")

    config = res.find(kind = "ConfigMap", name = "metrics-server-nanny-config")
    t.contains(config.data["NannyConfiguration"], "memoryPerNode: 2Mi")

    role = res.find(kind = "Role")
    t.eq(role.rules[1].resourceNames, [_deploy(res).metadata.name])

def test_service_monitor_only_when_api_available(t: T) -> None:
    values = {
        "metrics": {"enabled": True},
        "serviceMonitor": {"enabled": True, "additionalLabels": {"release": "prom"}},
    }
    res = t.render(values = values, api_versions = [])
    t.eq(res.find(kind = "ServiceMonitor"), None)

    res = t.render(
        values = values,
        api_versions = [MONITORING_API],
        namespace = "kube-system",
    )
    monitor = res.find(kind = "ServiceMonitor")
    t.ne(monitor, None)
    t.eq(monitor.spec.selector.matchLabels, res.find(kind = "Service").spec.selector)
    t.eq(monitor.spec.namespaceSelector.matchNames, ["kube-system"])
    t.eq(monitor.spec.endpoints[0].port, PORT_NAME)
    t.eq(monitor.spec.endpoints[0].interval, "1m")
    t.eq(monitor.metadata.labels["release"], "prom")

def test_service_monitor_relabelings(t: T) -> None:
    values = {
        "metrics": {"enabled": True},
        "serviceMonitor": {
            "enabled": True,
            "metricRelabelings": [
                {"action": "drop", "sourceLabels": ["__name__"], "regex": "go_.*"},
            ],
        },
    }
    res = t.render(values = values, api_versions = [MONITORING_API])
    endpoint = res.find(kind = "ServiceMonitor").spec.endpoints[0]
    t.eq(endpoint.metricRelabelings[0].action, "drop")
    t.eq(endpoint.metricRelabelings[0].sourceLabels, ["__name__"])
    t.eq(endpoint.get("relabelings"), None)

def test_service_monitor_requires_metrics(t: T) -> None:
    values = {"serviceMonitor": {"enabled": True}}
    t.fails(
        lambda: t.render(values = values, api_versions = [MONITORING_API]),
        "needs metrics.enabled",
    )

def test_policy(t: T) -> None:
    # Only PIRI002: upstream sets no memory limit (see README).
    t.eq(_rules(t.policy(t.render())), ["PIRI002"])

    resources = {
        "requests": {"cpu": "100m", "memory": "200Mi"},
        "limits": {"memory": "400Mi"},
    }
    limited = t.render(values = {"resources": resources})
    t.eq(t.policy(limited), [])

def test_pod_template_has_only_selector_and_pod_labels(t: T) -> None:
    values = {
        "podLabels": {"team": "platform"},
        "commonLabels": {"cost": "infra"},
    }
    res = t.render(values = values)
    deploy = _deploy(res)
    expected = deploy.spec.selector.matchLabels | {"team": "platform"}
    t.eq(deploy.spec.template.metadata.labels, expected)
    t.eq(deploy.metadata.labels["cost"], "infra")
    t.eq(len(filter(res.objects(), kind = "ClusterRole")), 2)
