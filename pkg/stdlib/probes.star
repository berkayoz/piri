"""Probe constructors returning dicts accepted by Container(readinessProbe = ...)."""

def _common(probe, initial_delay, period, timeout, failure_threshold, success_threshold):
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

def http(path, port, scheme = None, initial_delay = None, period = None, timeout = None, failure_threshold = None, success_threshold = None):
    get = {"path": path, "port": port}
    if scheme:
        get["scheme"] = scheme
    return _common({"httpGet": get}, initial_delay, period, timeout, failure_threshold, success_threshold)

def tcp(port, initial_delay = None, period = None, timeout = None, failure_threshold = None, success_threshold = None):
    return _common({"tcpSocket": {"port": port}}, initial_delay, period, timeout, failure_threshold, success_threshold)

def exec(command, initial_delay = None, period = None, timeout = None, failure_threshold = None, success_threshold = None):
    return _common({"exec": {"command": list(command)}}, initial_delay, period, timeout, failure_threshold, success_threshold)
