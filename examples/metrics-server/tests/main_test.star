load("@monitoring", "API")
load("@std//objects", "filter")
load("//lib/workload.star", "PORT_NAME")

def _deploy(res):
    return res.find(kind = "Deployment")

def _container(res):
    return _deploy(res).spec.template.spec.containers[0]

def _rules(violations):
    return sorted([v.rule for v in violations])

def test_default_objects(t):
    res = t.render(namespace = "kube-system")
    kinds = sorted(["%s/%s" % (o.kind, o.metadata.name) for o in res.objects()])
    t.eq(kinds, [
        "APIService/v1beta1.metrics.k8s.io",
        "ClusterRole/system:metrics-server",
        "ClusterRole/system:metrics-server-aggregated-reader",
        "ClusterRoleBinding/metrics-server:system:auth-delegator",
        "ClusterRoleBinding/system:metrics-server",
        "Deployment/metrics-server",
        "RoleBinding/metrics-server-auth-reader",
        "Service/metrics-server",
        "ServiceAccount/metrics-server",
    ])

def test_default_args(t):
    t.eq(_container(t.render()).args, [
        "--secure-port=10250",
        "--cert-dir=/tmp",
        "--kubelet-preferred-address-types=InternalIP,ExternalIP,Hostname",
        "--kubelet-use-node-status-port",
        "--metric-resolution=15s",
    ])

def test_args_assembly(t):
    res = t.render(values = {
        "containerPort": 4443,
        "kubelet": {"preferredAddressTypes": ["Hostname", "InternalIP"], "useNodeStatusPort": False, "insecureTLS": True},
        "metricResolution": "1m",
        "metrics": {"enabled": True},
        "tls": {"type": "existingSecret", "existingSecret": {"name": "tls"}},
        "args": ["--v=4", "--requestheader-allowed-names=front-proxy-client"],
    })
    t.eq(_container(res).args, [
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
    ])
    t.eq(_container(res).ports[0].containerPort, 4443)

def test_managed_flags_rejected_in_args(t):
    t.fails(lambda: t.render(values = {"args": ["--secure-port=4443"]}), "--secure-port is set by the package; use .containerPort instead")
    t.fails(lambda: t.render(values = {"args": ["--kubelet-insecure-tls"]}), "use .kubelet.insecureTLS instead")

def test_metric_resolution_minimum(t):
    t.fails(lambda: t.render(values = {"metricResolution": "5s"}), "must be at least 10s")
    t.fails(lambda: t.render(values = {"metricResolution": "fast"}), "metricResolution")

def test_image_tag_defaults_to_v_app_version(t):
    t.eq(_container(t.render()).image, "registry.k8s.io/metrics-server/metrics-server:v" + t.package.app_version)
    t.eq(_container(t.render(values = {"image": {"tag": "v0.9.1"}})).image, "registry.k8s.io/metrics-server/metrics-server:v0.9.1")

def test_api_service_points_at_service(t):
    res = t.render(name = "ms", namespace = "monitoring", values = {"service": {"port": 8443}})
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

def test_api_service_tls_options(t):
    insecure = t.render().find(kind = "APIService")
    t.eq(insecure.spec.insecureSkipTLSVerify, True)
    t.eq(insecure.spec.get("caBundle"), None)

    pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
    verified = t.render(values = {"apiService": {"insecureSkipTLSVerify": False, "caBundle": pem}}).find(kind = "APIService")
    t.eq(verified.spec.get("insecureSkipTLSVerify"), None)
    t.eq(base64.decode(verified.spec.caBundle), pem)

    t.fails(lambda: t.render(values = {"apiService": {"caBundle": pem}}), "must be false when apiService.caBundle is set")

def test_api_service_can_be_disabled(t):
    t.eq(t.render(values = {"apiService": {"create": False}}).find(kind = "APIService"), None)

def test_cert_manager_wiring(t):
    res = t.render(name = "ms", namespace = "kube-system", values = {
        "tls": {"type": "cert-manager"},
        "apiService": {"insecureSkipTLSVerify": False},
    })
    cert = res.find(kind = "Certificate")
    t.eq(cert.spec.issuerRef.name, res.find(kind = "Issuer").metadata.name)
    t.eq(cert.spec.dnsNames, ["ms-metrics-server.kube-system", "ms-metrics-server.kube-system.svc", "ms-metrics-server.kube-system.svc.cluster.local"])
    t.eq(res.find(kind = "APIService").metadata.annotations["cert-manager.io/inject-ca-from"], "kube-system/ms-metrics-server")
    vols = {v.name: v for v in _deploy(res).spec.template.spec.volumes}
    t.eq(vols["certs"].secret.secretName, cert.spec.secretName)

def test_cert_manager_requires_verification(t):
    t.fails(lambda: t.render(values = {"tls": {"type": "cert-manager"}}), "must be false when cert-manager injects the CA bundle")

def test_existing_issuer_skips_issuer(t):
    res = t.render(values = {
        "tls": {"type": "cert-manager", "certManager": {"existingIssuer": {"enabled": True, "kind": "ClusterIssuer", "name": "ca"}}},
        "apiService": {"insecureSkipTLSVerify": False},
    })
    t.eq(res.find(kind = "Issuer"), None)
    t.eq(res.find(kind = "Certificate").spec.issuerRef.kind, "ClusterIssuer")

def test_auth_reader_binding_in_kube_system(t):
    res = t.render(name = "ms", namespace = "monitoring")
    rb = res.find(kind = "RoleBinding", name = "ms-metrics-server-auth-reader")
    t.eq(rb.metadata.namespace, "kube-system")
    t.eq(rb.roleRef.name, "extension-apiserver-authentication-reader")
    t.eq(rb.subjects[0].namespace, "monitoring")
    t.eq(rb.subjects[0].name, res.find(kind = "ServiceAccount").metadata.name)

    # spec.multiNamespace allows it: no PIRI007, in or outside kube-system.
    t.eq([v for v in t.policy(res) if v.rule == "PIRI007"], [])

def test_aggregated_reader_labels(t):
    role = t.render().find(kind = "ClusterRole", name = "system:metrics-server-aggregated-reader")
    for verb in ("admin", "edit", "view"):
        t.eq(role.metadata.labels["rbac.authorization.k8s.io/aggregate-to-" + verb], "true")
    t.eq(role.rules[0].apiGroups, ["metrics.k8s.io"])

def test_rbac_disabled(t):
    res = t.render(values = {"rbac": {"create": False}, "addonResizer": {"enabled": True}})
    t.eq([o.kind for o in res.objects() if o.kind.startswith("Cluster") or o.kind.startswith("Role")], [])

def test_external_service_account(t):
    res = t.render(values = {"serviceAccount": {"create": False}})
    t.eq(res.find(kind = "ServiceAccount"), None)
    t.eq(_deploy(res).spec.template.spec.serviceAccountName, "default")
    t.eq(res.find(kind = "ClusterRoleBinding", name = "system:metrics-server").subjects[0].name, "default")

def test_fullname_overrides(t):
    t.eq(_deploy(t.render(name = "metrics-server-prod")).metadata.name, "metrics-server-prod")
    t.eq(_deploy(t.render(name = "prod")).metadata.name, "prod-metrics-server")
    t.eq(_deploy(t.render(values = {"fullnameOverride": "ms"})).metadata.name, "ms")
    res = t.render(name = "prod", values = {"nameOverride": "metrics"})
    t.eq(_deploy(res).metadata.name, "prod-metrics")
    t.eq(_deploy(res).spec.selector.matchLabels["app.kubernetes.io/name"], "metrics")

def test_pdb(t):
    t.eq(t.render().find(kind = "PodDisruptionBudget"), None)
    pdb = t.render(values = {"podDisruptionBudget": {"enabled": True, "maxUnavailable": "50%"}}).find(kind = "PodDisruptionBudget")
    t.eq(pdb.spec.maxUnavailable, "50%")
    t.eq(pdb.spec.selector.matchLabels, _deploy(t.render()).spec.selector.matchLabels)
    t.fails(lambda: t.render(values = {"podDisruptionBudget": {"enabled": True}}), "set minAvailable or maxUnavailable when enabled")
    t.fails(lambda: t.render(values = {"podDisruptionBudget": {"enabled": True, "minAvailable": 1, "maxUnavailable": 1}}), "not both")

def test_topology_spread_defaults_label_selector(t):
    spread = {"maxSkew": 1, "topologyKey": "topology.kubernetes.io/zone", "whenUnsatisfiable": "ScheduleAnyway"}
    custom = dict(spread, labelSelector = {"matchLabels": {"app": "x"}})
    res = t.render(values = {"topologySpreadConstraints": [spread, custom]})
    got = _deploy(res).spec.template.spec.topologySpreadConstraints
    t.eq(got[0].labelSelector.matchLabels, _deploy(res).spec.selector.matchLabels)
    t.eq(got[1].labelSelector.matchLabels, {"app": "x"})

def test_host_network(t):
    res = t.render(values = {"hostNetwork": {"enabled": True}, "containerPort": 4443})
    t.eq(_deploy(res).spec.template.spec.hostNetwork, True)
    t.eq(_rules(t.policy(res)), ["PIRI002", "PIRI003"])
    t.fails(lambda: t.render(values = {"hostNetwork": {"enabled": True}}), "10250 is the kubelet's port")
    t.fails(lambda: t.render(values = {"hostNetwork": {"enabled": True}, "containerPort": 4443, "hostUsers": False}), "can't use a user namespace")

def test_addon_resizer(t):
    res = t.render(values = {"addonResizer": {"enabled": True}})
    containers = _deploy(res).spec.template.spec.containers
    t.eq([c.name for c in containers], ["metrics-server", "metrics-server-nanny"])
    t.contains(containers[1].command, "--deployment=metrics-server")
    cm = res.find(kind = "ConfigMap", name = "metrics-server-nanny-config")
    t.contains(cm.data["NannyConfiguration"], "memoryPerNode: 2Mi")
    role = res.find(kind = "Role")
    t.eq(role.rules[1].resourceNames, [_deploy(res).metadata.name])

def test_service_monitor_only_when_api_available(t):
    values = {"metrics": {"enabled": True}, "serviceMonitor": {"enabled": True, "additionalLabels": {"release": "prom"}}}
    t.eq(t.render(values = values, api_versions = []).find(kind = "ServiceMonitor"), None)

    res = t.render(values = values, api_versions = [API], namespace = "kube-system")
    sm = res.find(kind = "ServiceMonitor")
    t.ne(sm, None)
    t.eq(sm.spec.selector.matchLabels, res.find(kind = "Service").spec.selector)
    t.eq(sm.spec.namespaceSelector.matchNames, ["kube-system"])
    t.eq(sm.spec.endpoints[0].port, PORT_NAME)
    t.eq(sm.spec.endpoints[0].interval, "1m")
    t.eq(sm.metadata.labels["release"], "prom")

def test_service_monitor_relabelings(t):
    values = {"metrics": {"enabled": True}, "serviceMonitor": {
        "enabled": True,
        "metricRelabelings": [{"action": "drop", "sourceLabels": ["__name__"], "regex": "go_.*"}],
    }}
    ep = t.render(values = values, api_versions = [API]).find(kind = "ServiceMonitor").spec.endpoints[0]
    t.eq(ep.metricRelabelings[0].action, "drop")
    t.eq(ep.metricRelabelings[0].sourceLabels, ["__name__"])
    t.eq(ep.get("relabelings"), None)

def test_service_monitor_requires_metrics(t):
    t.fails(lambda: t.render(values = {"serviceMonitor": {"enabled": True}}, api_versions = [API]), "needs metrics.enabled")

def test_policy(t):
    # Only PIRI002: upstream sets no memory limit (see README).
    t.eq(_rules(t.policy(t.render())), ["PIRI002"])
    limited = t.render(values = {"resources": {"requests": {"cpu": "100m", "memory": "200Mi"}, "limits": {"memory": "400Mi"}}})
    t.eq(t.policy(limited), [])

def test_pod_template_has_only_selector_and_pod_labels(t):
    res = t.render(values = {"podLabels": {"team": "platform"}, "commonLabels": {"cost": "infra"}})
    d = _deploy(res)
    t.eq(d.spec.template.metadata.labels, d.spec.selector.matchLabels | {"team": "platform"})
    t.eq(d.metadata.labels["cost"], "infra")
    t.eq(len(filter(res.objects(), kind = "ClusterRole")), 2)
