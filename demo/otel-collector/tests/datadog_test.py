"""Exercise the real Collector against local mock OTLP destinations."""

import gzip
import json
from pathlib import Path
import subprocess
import threading
import time
import unittest
from http.client import RemoteDisconnected
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import URLError
from urllib.request import Request, urlopen
from uuid import uuid4


CONFIG_DIR = Path(__file__).resolve().parents[1]
IMAGE = "otel/opentelemetry-collector-contrib:0.165.0"


class DatadogExportTest(unittest.TestCase):
    def test_logs_and_traces_reach_both_destinations_metrics_only_openobserve(self):
        received = []
        lock = threading.Lock()

        class Receiver(BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers["Content-Length"]))
                with lock:
                    received.append((self.path, dict(self.headers), body))
                self.send_response(200)
                self.send_header("Content-Type", "application/x-protobuf")
                self.send_header("Content-Length", "0")
                self.end_headers()

            def log_message(self, *_args):
                pass

        server = ThreadingHTTPServer(("0.0.0.0", 0), Receiver)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        container = f"democomp-datadog-test-{uuid4().hex[:12]}"
        mock_url = f"http://host.docker.internal:{server.server_port}"
        started = False
        try:
            subprocess.run(
                [
                    "docker", "run", "--detach", "--name", container,
                    "--add-host=host.docker.internal:host-gateway",
                    "--publish", "127.0.0.1::4318",
                    "--env", "OPENOBSERVE_EMAIL=test@example.com",
                    "--env", "OPENOBSERVE_PASSWORD=test-only",
                    "--env", "POSTGRES_USER=test-only",
                    "--env", "POSTGRES_PASSWORD=test-only",
                    "--env", "DEPLOYMENT_ENVIRONMENT=local",
                    "--env", "DD_SITE=datadoghq.eu",
                    "--env", "DD_API_KEY=test-only",
                    "--env", "OTEL_RESOURCE_ATTRIBUTES=host.name=democomp-test",
                    "--volume", f"{CONFIG_DIR}:/config:ro",
                    IMAGE,
                    "--config=/config/config.yaml",
                    "--config=/config/datadog.yaml",
                    f"--set=exporters::otlp_http/openobserve::endpoint={mock_url}/openobserve",
                    f"--set=exporters::otlp_http/datadog::endpoint={mock_url}/datadog",
                ],
                check=True, capture_output=True, text=True,
            )
            started = True
            port = subprocess.check_output(
                ["docker", "port", container, "4318/tcp"], text=True
            ).strip().rsplit(":", 1)[1]
            collector = f"http://127.0.0.1:{port}"
            resource = {
                "attributes": [
                    {"key": "service.name", "value": {"stringValue": "datadog-test"}},
                ]
            }
            now = time.time_ns()

            def histogram(name, address):
                return {
                    "name": name,
                    "unit": "s",
                    "histogram": {
                        "aggregationTemporality": 2,
                        "dataPoints": [{
                            "attributes": [
                                {"key": "server.address", "value": {"stringValue": address}},
                            ],
                            "startTimeUnixNano": str(now - 1000000000),
                            "timeUnixNano": str(now),
                            "count": "1",
                            "sum": 0.01,
                            "bucketCounts": ["1", "0"],
                            "explicitBounds": [0.1],
                        }],
                    },
                }

            payloads = {
                "traces": {
                    "resourceSpans": [{
                        "resource": resource,
                        "scopeSpans": [{"spans": [{
                            "traceId": uuid4().hex,
                            "spanId": uuid4().hex[:16],
                            "name": "datadog forwarding test",
                            "kind": 2,
                            "startTimeUnixNano": str(now),
                            "endTimeUnixNano": str(now + 1000000),
                        }]}],
                    }]
                },
                "logs": {
                    "resourceLogs": [{
                        "resource": resource,
                        "scopeLogs": [{"logRecords": [{
                            "timeUnixNano": str(now),
                            "body": {"stringValue": "datadog forwarding test"},
                            "severityNumber": 9,
                        }]}],
                    }]
                },
                "metrics": {
                    "resourceMetrics": [{
                        "resource": resource,
                        "scopeMetrics": [{"metrics": [{
                            "name": "datadog.test.counter",
                            "sum": {
                                "aggregationTemporality": 2,
                                "isMonotonic": True,
                                "dataPoints": [{
                                    "startTimeUnixNano": str(now - 1000000000),
                                    "timeUnixNano": str(now),
                                    "asInt": "1",
                                }],
                            },
                        }, histogram("http.client.request.duration", "app-backend.test")]}],
                    }, {
                        # filter/traefik-client-duration drops only Traefik's
                        # client histogram.
                        "resource": {"attributes": [
                            {"key": "service.name", "value": {"stringValue": "traefik"}},
                        ]},
                        "scopeMetrics": [{"metrics": [
                            histogram("http.client.request.duration", "traefik-backend.test"),
                            histogram("http.server.request.duration", "traefik-host.test"),
                        ]}],
                    }]
                },
            }
            deadline = time.monotonic() + 20
            for signal, payload in payloads.items():
                request = Request(
                    f"{collector}/v1/{signal}",
                    data=json.dumps(payload).encode(),
                    headers={"Content-Type": "application/json"},
                )
                while True:
                    try:
                        with urlopen(request, timeout=2) as response:
                            self.assertEqual(response.status, 200)
                        break
                    except (URLError, RemoteDisconnected, ConnectionResetError, TimeoutError):
                        if time.monotonic() >= deadline:
                            raise
                        time.sleep(0.2)

            expected = {
                "/openobserve/v1/traces", "/openobserve/v1/logs",
                "/openobserve/v1/metrics",
                "/datadog/v1/traces", "/datadog/v1/logs",
            }
            deadline = time.monotonic() + 25
            while time.monotonic() < deadline:
                with lock:
                    paths = {path for path, _headers, _body in received}
                if expected <= paths:
                    break
                time.sleep(0.2)
            self.assertTrue(expected <= paths, f"Missing exports: {expected - paths}")
            # Metrics stay in OpenObserve.
            self.assertNotIn("/datadog/v1/metrics", paths)
            with lock:
                requests = list(received)
            openobserve_payloads = {}
            for path, headers, body in requests:
                self.assertTrue(body, f"Empty payload for {path}")
                headers = {key.lower(): value for key, value in headers.items()}
                if path.startswith("/datadog/"):
                    self.assertEqual(headers.get("dd-api-key"), "test-only")
                    self.assertEqual(headers.get("content-encoding"), "zstd")
                    if path == "/datadog/v1/traces":
                        self.assertEqual(headers.get("compute_stats"), "true")
                else:
                    self.assertNotIn("dd-api-key", headers)
                    self.assertNotIn("compute_stats", headers)
                    if headers.get("content-encoding") == "gzip":
                        body = gzip.decompress(body)
                    openobserve_payloads.setdefault(path, bytearray()).extend(body)
                    self.assertNotIn(b"democomp-test", body)
                    # The OTLP KeyValue; the exporter writes the value first.
                    self.assertIn(
                        b"\x12\x07\x0a\x05local\x0a\x1bdeployment.environment.name",
                        body,
                    )
            metrics = openobserve_payloads["/openobserve/v1/metrics"]
            self.assertIn(b"datadog.test.counter", metrics)
            self.assertIn(b"app-backend.test", metrics)
            self.assertIn(b"traefik-host.test", metrics)
            self.assertNotIn(b"traefik-backend.test", metrics)
        except Exception:
            if started:
                subprocess.run(["docker", "logs", container], check=False)
            raise
        finally:
            if started:
                subprocess.run(
                    ["docker", "rm", "--force", container],
                    check=True, capture_output=True,
                )
            server.shutdown()
            server.server_close()
            thread.join()


if __name__ == "__main__":
    unittest.main()
