"""Probe constructors returning dicts accepted by Container(readinessProbe = ...)."""

load("@k8s//core/v1", "HTTPGetActionDict", "ProbeDict")

def _common(probe: ProbeDict, initial_delay: int | None, period: int | None, timeout: int | None, failure_threshold: int | None, success_threshold: int | None) -> ProbeDict:
    if initial_delay != None:
        probe["initialDelaySeconds"] = initial_delay
    if period != None:
        probe["periodSeconds"] = period
    if timeout != None:
        probe["timeoutSeconds"] = timeout
    if failure_threshold != None:
        probe["failureThreshold"] = failure_threshold
    if success_threshold != None:
        probe["successThreshold"] = success_threshold
    return probe

def http(path: str, port: int | str, scheme: str | None = None, initial_delay: int | None = None, period: int | None = None, timeout: int | None = None, failure_threshold: int | None = None, success_threshold: int | None = None) -> ProbeDict:
    get: HTTPGetActionDict = {"path": path, "port": port}
    if scheme:
        get["scheme"] = scheme
    return _common({"httpGet": get}, initial_delay, period, timeout, failure_threshold, success_threshold)

def tcp(port: int | str, initial_delay: int | None = None, period: int | None = None, timeout: int | None = None, failure_threshold: int | None = None, success_threshold: int | None = None) -> ProbeDict:
    return _common({"tcpSocket": {"port": port}}, initial_delay, period, timeout, failure_threshold, success_threshold)

def exec(command: Collection[str], initial_delay: int | None = None, period: int | None = None, timeout: int | None = None, failure_threshold: int | None = None, success_threshold: int | None = None) -> ProbeDict:
    return _common({"exec": {"command": list(command)}}, initial_delay, period, timeout, failure_threshold, success_threshold)
