#!/usr/bin/env python3
"""Check live CRUD, provisioning, Prometheus queries, and end-to-end traces."""
import base64
import json
import math
import os
import time
import uuid
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


APPS = {
    "items-postgres": os.getenv("ITEMS_POSTGRES_URL", "http://127.0.0.1:8080"),
    "items-mongodb": os.getenv("ITEMS_MONGODB_URL", "http://127.0.0.1:8081"),
}
DATABASES = {"items-postgres": "postgresql", "items-mongodb": "mongodb"}
DASHBOARD_SERIES = {
    "HTTP p95 latency": ("service_name", set(APPS)),
    "HTTP p99 latency": ("service_name", set(APPS)),
    "Database CPU": ("compose_service", {"postgres", "mongodb"}),
    "Database RAM": ("compose_service", {"postgres", "mongodb"}),
}
GRAFANA = os.getenv("GRAFANA_URL", "http://127.0.0.1:3000").rstrip("/")
USER = os.getenv("GRAFANA_USER", "admin")
PASSWORD = os.getenv("GRAFANA_PASSWORD", "admin")
AUTH = "Basic " + base64.b64encode(f"{USER}:{PASSWORD}".encode()).decode()
PROXY = "/api/datasources/proxy/uid/"
PARENT = "3260b9fc13417a08"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def request(base, path, status=200, method="GET", payload=None, headers=None):
    headers = {"Accept": "application/json", **(headers or {})}
    body = None
    if payload is not None:
        headers["Content-Type"] = "application/json"
        body = json.dumps(payload).encode()
    req = Request(base.rstrip("/") + path, data=body, headers=headers, method=method)
    try:
        response = urlopen(req, timeout=4)
    except HTTPError as error:
        response = error
    with response:
        body = response.read()
        require(response.code == status,
                f"{method} {req.full_url}: HTTP {response.code}, want {status}: {body[:500]!r}")
        return json.loads(body) if body else None, response.headers


def grafana(path, payload=None):
    method = "POST" if payload is not None else "GET"
    return request(GRAFANA, path, method=method, payload=payload,
                   headers={"Authorization": AUTH})[0]


def wait_for(label, action, timeout=75):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        try:
            return action()
        except (RuntimeError, URLError, TimeoutError, OSError) as error:
            last = error
            time.sleep(2)
    raise RuntimeError(f"{label}: {last}")


def crud(service, url):
    wait_for(service + " readiness", lambda: request(url, "/readyz", 204))
    trace_id = uuid.uuid4().hex
    labels = ["smoke-" + trace_id, "second-" + trace_id]
    created = []
    try:
        for label in labels:
            item, headers = request(url, "/items", 201, "POST", {"name": label})
            created.append(item)
            require(headers["Location"] == "/items/" + item["id"], "unexpected Location")
        path = "/items/" + created[0]["id"]
        item, _ = request(url, path, headers={"traceparent": f"00-{trace_id}-{PARENT}-01"})
        require(item == created[0], f"{service}: create/get mismatch")
        page, _ = request(url, "/items?limit=1")
        require(len(page["items"]) == 1 and page["next_cursor"] == page["items"][0]["id"],
                f"{service}: missing or invalid first cursor")
        next_page, _ = request(url, "/items?limit=1&" + urlencode({"after": page["next_cursor"]}))
        require(len(next_page["items"]) == 1 and next_page["items"][0]["id"] > page["next_cursor"],
                f"{service}: second page did not advance")
        updated, _ = request(url, path, 200, "PUT", {"name": "edited", "description": "smoke"})
        got, _ = request(url, path)
        require(got == updated and updated["name"] == "edited"
                and updated["description"] == "smoke" and updated["id"] == item["id"]
                and updated["created_at"] == item["created_at"], f"{service}: invalid update")
        request(url, path, 204, "DELETE")
        created.pop(0)
        request(url, path, 404)
        request(url, path, 404, "DELETE")
    finally:
        for item in created:
            request(url, "/items/" + item["id"], 204, "DELETE")
    print(f"{service}: CRUD, pagination, and missing-item responses passed", flush=True)
    return trace_id


def query(expr):
    payload = grafana(PROXY + "prometheus/api/v1/query?" + urlencode({"query": expr}))
    require(payload["status"] == "success", f"query error: {payload}")
    return [sample for sample in payload["data"]["result"]
            if math.isfinite(float(sample["value"][1]))]


def dashboard_queries(dashboard):
    # Produce traffic across scrapes so rate queries have a positive delta.
    for url in APPS.values():
        request(url, "/items?limit=1")
    panels = {panel["title"]: panel["targets"] for panel in dashboard["panels"]}
    require(len(dashboard["panels"]) == len(DASHBOARD_SERIES)
            and panels.keys() == DASHBOARD_SERIES.keys(), "unexpected dashboard panels")
    evidence = {}
    for title, (label, expected) in DASHBOARD_SERIES.items():
        require(len(panels[title]) == 1, f"{title}: expected one query")
        series = query(panels[title][0]["expr"])
        present = {sample["metric"].get(label) for sample in series}
        require(present == expected, f"{title}: expected {expected}, got {present}")
        evidence[title] = len(series)
    return evidence



def verify_range_queries(dashboard):
    queries = []
    for panel in dashboard["panels"]:
        for target in panel["targets"]:
            queries.append({**target, "refId": f"{panel['id']}{target['refId']}",
                            "instant": False, "intervalMs": 5000, "maxDataPoints": 250})
    now = int(time.time() * 1000)
    results = grafana("/api/ds/query", {"from": str(now - 300_000), "to": str(now),
                                       "queries": queries})["results"]
    for query in queries:
        result = results.get(query["refId"], {})
        require(result.get("status") == 200 and result.get("frames"),
                f"Grafana range query failed for {query['expr']}: {result}")
    print(f"Grafana range queries returned data for all {len(queries)} targets", flush=True)


def attribute(obj, key):
    return next((attr["value"].get("stringValue") for attr in obj.get("attributes", [])
                 if attr["key"] == key), None)


def trace_spans(service, trace_id):
    result = grafana(PROXY + f"tempo/api/traces/{trace_id}")
    return [span for batch in result.get("batches", [])
            if attribute(batch["resource"], "service.name") == service
            for scope in batch["scopeSpans"] for span in scope["spans"]]


def verify_trace(service, trace_id):
    spans = trace_spans(service, trace_id)
    system = DATABASES[service]
    remote_parent = base64.b64encode(bytes.fromhex(PARENT)).decode()
    for server in spans:
        if (server["kind"] == "SPAN_KIND_SERVER" and server["name"] == "GET /items/{id}"
                and server.get("parentSpanId") == remote_parent):
            if any(span["kind"] == "SPAN_KIND_CLIENT"
                   and span.get("parentSpanId") == server["spanId"]
                   and attribute(span, "db.system.name") == system
                   and attribute(span, "db.operation.name") == "get" for span in spans):
                return
    raise RuntimeError(f"expected linked HTTP and {system} client spans in trace {trace_id}")


def verify_connection_trace(service):
    system = DATABASES[service]
    traceql = f'{{ resource.service.name = "{service}" && name = "db.connect" }}'
    search = grafana(PROXY + "tempo/api/search?" + urlencode({"q": traceql}))
    for match in search.get("traces", []):
        trace_id = match["traceID"]
        for span in trace_spans(service, trace_id):
            if (span["name"] == "db.connect" and span["kind"] == "SPAN_KIND_CLIENT"
                    and attribute(span, "db.system.name") == system
                    and span.get("status", {}).get("code") != "STATUS_CODE_ERROR"
                    and int(span["endTimeUnixNano"]) > int(span["startTimeUnixNano"])):
                return trace_id
    raise RuntimeError(f"expected a completed {system} startup connection span")


def main():
    traces = {service: crud(service, url) for service, url in APPS.items()}
    provisioned = wait_for("Grafana dashboard",
                           lambda: grafana("/api/dashboards/uid/items-overview"))
    require(provisioned["meta"]["provisioned"], "dashboard must be provisioned from disk")
    for uid in ("prometheus", "tempo"):
        source = grafana(f"/api/datasources/uid/{uid}")
        require(source["type"] == uid, f"incorrect datasource for {uid}")
    evidence = wait_for("Grafana dashboard queries",
                        lambda: dashboard_queries(provisioned["dashboard"]))
    for panel, samples in evidence.items():
        print(f"{panel}: {samples} finite series through Grafana", flush=True)
    verify_range_queries(provisioned["dashboard"])
    for service, trace_id in traces.items():
        wait_for(service + " trace", lambda: verify_trace(service, trace_id))
        print(f"{service}: Tempo trace {trace_id} contains linked HTTP and DB spans", flush=True)
        connection = wait_for(service + " startup trace", lambda: verify_connection_trace(service))
        print(f"{service}: Tempo trace {connection} contains a timed startup connection span", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, URLError, TimeoutError, OSError) as error:
        raise SystemExit(str(error))
