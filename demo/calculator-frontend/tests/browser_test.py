import json
import os
from pathlib import Path
import socket
import subprocess
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import URLError
from urllib.request import urlopen

from playwright.sync_api import sync_playwright, expect
from opentelemetry.proto.collector.trace.v1.trace_service_pb2 import ExportTraceServiceRequest
from opentelemetry.proto.collector.metrics.v1.metrics_service_pb2 import ExportMetricsServiceRequest
from opentelemetry.proto.collector.logs.v1.logs_service_pb2 import ExportLogsServiceRequest


def read_body(handler):
    if handler.headers.get("Transfer-Encoding") == "chunked":
        body = b""
        while True:
            length = int(handler.rfile.readline().split(b";")[0], 16)
            if length == 0:
                handler.rfile.readline()
                return body
            body += handler.rfile.read(length)
            handler.rfile.read(2)
    return handler.rfile.read(int(handler.headers["Content-Length"]))


class CalculatorBrowserTest(unittest.TestCase):
    def test_interactive_calculations(self):
        self.assertTrue(os.environ.get("DATABASE_URL"), "Set DATABASE_URL to a dedicated empty test database.")
        state = {"price": 0.1, "fail": False, "calls": [], "parents": []}
        exports = {"traces": [], "metrics": [], "logs": []}

        class Collector(BaseHTTPRequestHandler):
            def do_POST(self):
                signal = self.path.removeprefix("/v1/")
                message = {
                    "traces": ExportTraceServiceRequest,
                    "metrics": ExportMetricsServiceRequest,
                    "logs": ExportLogsServiceRequest,
                }[signal]()
                message.ParseFromString(read_body(self))
                exports[signal].append(message)
                self.send_response(200)
                self.send_header("Content-Type", "application/x-protobuf")
                self.end_headers()

            def log_message(self, *args):
                pass

        collector = ThreadingHTTPServer(("127.0.0.1", 0), Collector)
        threading.Thread(target=collector.serve_forever, daemon=True).start()
        self.addCleanup(collector.server_close)
        self.addCleanup(collector.shutdown)
        telemetry_env = {
            "OTEL_EXPORTER_OTLP_ENDPOINT": f"http://127.0.0.1:{collector.server_port}",
            "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
            "OTEL_METRIC_EXPORT_INTERVAL": "200",
            "OTEL_BSP_SCHEDULE_DELAY": "200",
            "OTEL_BLRP_SCHEDULE_DELAY": "200",
            "OTEL_TRACES_SAMPLER": "always_on",
            "OTEL_RESOURCE_ATTRIBUTES": "deployment.environment.name=test",
        }

        class Source(BaseHTTPRequestHandler):
            def do_POST(self):
                state["calls"].append(self.path)
                state["parents"].append(self.headers.get("traceparent"))
                request = json.loads(read_body(self))
                if state["fail"]:
                    response = {"errors": [{"message": "Offline"}]}
                elif "products" in request["query"]:
                    response = {"data": {"products": [
                        {"id": "paid", "productId": "A", "name": "<b>Paid</b>"},
                        {"id": "free", "productId": "B", "name": "Free"},
                        {"id": "undefined", "productId": "C", "name": "Undefined"},
                    ]}}
                else:
                    response = {"data": {"prices": [
                        {"productnumber": "A", "price": state["price"], "defined": True},
                        {"productnumber": "B", "price": 0, "defined": True},
                    ]}}
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(response).encode())

            def log_message(self, *args):
                pass

        source = ThreadingHTTPServer(("127.0.0.1", 0), Source)
        threading.Thread(target=source.serve_forever, daemon=True).start()
        self.addCleanup(source.server_close)
        self.addCleanup(source.shutdown)
        demo = Path(__file__).resolve().parents[2]

        def start(directory, assembly, env):
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                port = sock.getsockname()[1]
            process = subprocess.Popen(
                ["dotnet", f"{assembly}.dll"],
                cwd=demo / directory / "bin/Release/net11.0/publish",
                env={**os.environ, "HTTP_PORT": str(port), **telemetry_env, **env},
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            )

            def stop():
                process.terminate()
                process.wait(timeout=10)

            self.addCleanup(stop)
            base = f"http://127.0.0.1:{port}"
            for _ in range(100):
                try:
                    with urlopen(base + "/health", timeout=1) as response:
                        if response.status == 200:
                            return base
                except URLError:
                    time.sleep(0.05)
            self.fail(f"{assembly} did not start")

        upstream = f"http://127.0.0.1:{source.server_port}"
        backend = start("calculator", "Calculator", {
            "PRODUCT_API_URL": upstream + "/product/api/graphql",
            "PRICING_API_URL": upstream + "/pricing/api/graphql",
        })
        frontend = start("calculator-frontend", "CalculatorFrontend", {
            "CALCULATOR_API_URL": backend + "/calculator/api/graphql",
        })
        with sync_playwright() as playwright:
            browser = playwright.chromium.launch()
            page = browser.new_page()
            page.route("**/assets/demo.css", lambda route: route.fulfill(body="", content_type="text/css"))
            page.route("https://cdn.jsdelivr.net/**", lambda route: route.fulfill(body="", content_type="text/css"))
            errors = []
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.on("console", lambda message: errors.append(message.text) if message.type == "error" else None)
            page.goto(frontend + "/calculator/")
            paid = page.get_by_label("Amount for <b>Paid</b>")
            try:
                expect(paid).to_be_visible()
            except AssertionError:
                self.fail(f"Blazor did not load: {page.content()}; browser errors: {errors}; calls: {state['calls']}")
            expect(page.locator("output")).to_have_text("0")
            self.assertEqual(page.locator("input[type=number]").count(), 2)
            self.assertEqual(page.locator("td b").count(), 0, "Names must be escaped")
            paid.fill("3")
            expect(page.locator("output")).to_have_text("0.3")
            expect(page.locator("tr").filter(has=paid).locator("td").last).to_have_text("0.3")
            page.get_by_label("Amount for Free").fill("5")
            expect(page.locator("output")).to_have_text("0.3")
            state["price"] = 0.2
            paid.fill("4")
            expect(page.locator("output")).to_have_text("0.8")
            save = page.get_by_role("button", name="Save calculation", exact=True)
            expect(save).to_be_enabled()
            save.click()
            entries = page.locator("[data-saved-calculation]")
            expect(entries).to_have_count(1)
            expect(entries.first).to_contain_text("Saved total: 0.8")
            expect(save).to_be_disabled()
            state["price"] = 0.3
            paid.fill("2")
            expect(page.locator("output")).to_have_text("0.6")
            expect(entries.first).to_contain_text("Saved total: 0.8")
            page.reload()
            expect(entries).to_have_count(1)
            expect(entries.first).to_contain_text("Saved total: 0.8")
            expect(page.locator("output")).to_have_text("0")
            entries.first.get_by_role("button", name="Delete calculation").click()
            expect(entries).to_have_count(0)
            state["price"] = 0.2
            paid.fill("1")
            paid.fill("2")
            paid.fill("3")
            expect(page.locator("output")).to_have_text("0.6")
            paid.fill("-1")
            expect(page.get_by_role("alert").filter(has_text="non-negative")).to_be_visible()
            expect(page.locator("output")).to_have_text("Unavailable")
            paid.fill("2")
            expect(page.locator("output")).to_have_text("0.4")
            state["fail"] = True
            paid.fill("4")
            expect(page.get_by_role("alert").filter(has_text="could not be calculated")).to_be_visible()
            expect(page.locator("output")).to_have_text("Unavailable")
            state["fail"] = False
            page.get_by_role("button", name="Reload products").click()
            expect(page.locator("output")).to_have_text("0")
            expect(paid).to_have_value("0")
            page.reload()
            expect(page.locator("output")).to_have_text("0")
            expect(paid).to_have_value("0")
            self.assertIn("/product/api/graphql", state["calls"])
            self.assertIn("/pricing/api/graphql", state["calls"])
            self.assertEqual(errors, [])
            browser.close()

        def service(resource):
            return next(attribute.value.string_value for attribute in resource.attributes
                        if attribute.key == "service.name")

        def signals():
            spans, metrics, logs = {}, {}, {}
            for export in list(exports["traces"]):
                for resource in export.resource_spans:
                    spans.setdefault(service(resource.resource), []).extend(
                        span for scope in resource.scope_spans for span in scope.spans)
            for export in list(exports["metrics"]):
                for resource in export.resource_metrics:
                    metrics.setdefault(service(resource.resource), set()).update(
                        metric.name for scope in resource.scope_metrics for metric in scope.metrics)
            for export in list(exports["logs"]):
                for resource in export.resource_logs:
                    logs.setdefault(service(resource.resource), []).extend(
                        record for scope in resource.scope_logs for record in scope.log_records)
            return spans, metrics, logs

        for _ in range(100):
            spans, metrics, logs = signals()
            expected_traces = {bytes.fromhex(parent.split("-")[1]) for parent in state["parents"] if parent}
            exported_traces = {span.trace_id for span in spans.get("calculator", [])}
            if all(name in spans and name in metrics and name in logs
                   and any(record.severity_number >= 17 and record.trace_id for record in logs[name])
                   for name in ["calculator", "calculator-frontend"]) and expected_traces <= exported_traces:
                break
            time.sleep(0.1)
        for name in ["calculator", "calculator-frontend"]:
            self.assertIn(name, spans, "Service must export traces")
            self.assertIn(name, metrics, "Service must export metrics")
            self.assertIn(name, logs, "Service must export logs")
            self.assertIn("http.server.request.duration", metrics[name])
            self.assertIn("http.client.request.duration", metrics[name])
            self.assertTrue(any(metric.startswith(("process.runtime.dotnet.", "dotnet."))
                                for metric in metrics[name]), "Runtime metrics must be exported")
        self.assertIn("calculator.calculations", metrics["calculator"])
        self.assertIn("calculator.ui.actions", metrics["calculator-frontend"])
        self.assertIn("calculator.persistence.operations", metrics["calculator"])
        self.assertTrue(any(scope.scope.name == "Npgsql"
                            for export in exports["traces"] for resource in export.resource_spans
                            for scope in resource.scope_spans), "Database calls must be instrumented")
        self.assertTrue(any(span.name == "Change calculator amount" for span in spans["calculator-frontend"]))
        self.assertTrue(any(span.name == "Calculate totals" for span in spans["calculator"]))
        self.assertTrue(any("HotChocolate" in scope.scope.name
                            for export in exports["traces"] for resource in export.resource_spans
                            for scope in resource.scope_spans), "GraphQL execution must be instrumented")
        frontend_traces = {span.trace_id for span in spans["calculator-frontend"]
                           if span.name == "Change calculator amount"}
        self.assertTrue(any(span.trace_id in frontend_traces and span.name == "Calculate totals"
                            for span in spans["calculator"]), "Frontend and backend must share a trace")
        for parent in state["parents"]:
            self.assertIsNotNone(parent, "Outgoing source requests must carry W3C trace context")
            trace_id = bytes.fromhex(parent.split("-")[1])
            self.assertTrue(any(span.trace_id == trace_id for span in spans["calculator"]))
        for name in ["calculator", "calculator-frontend"]:
            self.assertTrue(any(record.trace_id and record.span_id and record.severity_number >= 17
                                for record in logs[name]),
                            "Error logs must correlate with traces")
            self.assertTrue(any(span.status.code == 2 for span in spans[name]),
                            "Failures must mark spans as errors")


if __name__ == "__main__":
    unittest.main()
