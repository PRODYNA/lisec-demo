"""Requires a dedicated empty DATABASE_URL and Docker. Owns its temporary Service Bus emulator containers."""
import asyncio
import json
import os
from pathlib import Path
import socket
import subprocess
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.request import Request, urlopen
from uuid import uuid4

from azure.servicebus import ServiceBusClient
from opentelemetry.proto.collector.trace.v1.trace_service_pb2 import ExportTraceServiceRequest


class EventsTest(unittest.IsolatedAsyncioTestCase):
    async def test_saved_calculation_event_and_outage_recovery(self):
        self.assertTrue(os.environ.get("DATABASE_URL"), "Set DATABASE_URL to a dedicated empty test database.")
        name = "calculator-events-test-" + uuid4().hex[:12]
        ports = []
        for _ in range(2):
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                ports.append(sock.getsockname()[1])
        amqp_port, health_port = ports
        password = "Test-" + uuid4().hex
        config = Path(__file__).resolve().parents[2] / "servicebus/config.json"

        def docker(*args):
            subprocess.run(["docker", *args], check=True, stdout=subprocess.DEVNULL)

        docker("network", "create", name)
        self.addCleanup(lambda: docker("network", "rm", name))
        docker("run", "-d", "--name", name + "-sql", "--network", name, "-e", "ACCEPT_EULA=Y",
               "-e", "MSSQL_SA_PASSWORD=" + password, "mcr.microsoft.com/azure-sql-edge:1.0.7")
        self.addCleanup(lambda: docker("rm", "-f", name + "-sql"))
        docker("run", "-d", "--name", name, "--network", name,
               "-p", f"127.0.0.1:{amqp_port}:5672", "-p", f"127.0.0.1:{health_port}:5300",
               "-e", "SQL_SERVER=" + name + "-sql", "-e", "MSSQL_SA_PASSWORD=" + password, "-e", "ACCEPT_EULA=Y",
               "-v", f"{config}:/ServiceBus_Emulator/ConfigFiles/Config.json:ro",
               "mcr.microsoft.com/azure-messaging/servicebus-emulator:2.0.1")
        self.addCleanup(lambda: docker("rm", "-f", name))
        connection_string = (f"Endpoint=sb://127.0.0.1:{amqp_port};SharedAccessKeyName=RootManageSharedAccessKey;"
                             "SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;")

        async def emulator_ready():
            for _ in range(180):
                try:
                    with urlopen(f"http://127.0.0.1:{health_port}/health", timeout=2) as response:
                        if response.status == 200:
                            return
                except OSError:
                    pass
                await asyncio.sleep(1)
            self.fail("Service Bus emulator did not become healthy")

        await emulator_ready()

        class Sources(BaseHTTPRequestHandler):
            def do_POST(self):
                body = b""
                if self.headers.get("Transfer-Encoding") == "chunked":
                    while True:
                        length = int(self.rfile.readline().split(b";")[0], 16)
                        if not length:
                            self.rfile.readline()
                            break
                        body += self.rfile.read(length)
                        self.rfile.read(2)
                else:
                    body = self.rfile.read(int(self.headers["Content-Length"]))
                query = json.loads(body)["query"]
                data = {"products": [{"id": "source", "productId": "A", "name": "Product"}]} if "products" in query else {
                    "prices": [{"productnumber": "A", "price": 0.1, "defined": True}]}
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps({"data": data}).encode())

            def log_message(self, *args):
                pass

        sources = ThreadingHTTPServer(("127.0.0.1", 0), Sources)
        threading.Thread(target=sources.serve_forever, daemon=True).start()
        self.addCleanup(sources.server_close)
        self.addCleanup(sources.shutdown)
        spans = []

        class Collector(BaseHTTPRequestHandler):
            def do_POST(self):
                body = b""
                if self.headers.get("Transfer-Encoding") == "chunked":
                    while True:
                        length = int(self.rfile.readline().split(b";")[0], 16)
                        if not length:
                            self.rfile.readline()
                            break
                        body += self.rfile.read(length)
                        self.rfile.read(2)
                else:
                    body = self.rfile.read(int(self.headers["Content-Length"]))
                if self.path == "/v1/traces":
                    message = ExportTraceServiceRequest()
                    message.ParseFromString(body)
                    spans.extend(span for resource in message.resource_spans
                                 for scope in resource.scope_spans for span in scope.spans)
                self.send_response(200)
                self.send_header("Content-Type", "application/x-protobuf")
                self.end_headers()

            def log_message(self, *args):
                pass

        collector = ThreadingHTTPServer(("127.0.0.1", 0), Collector)
        threading.Thread(target=collector.serve_forever, daemon=True).start()
        self.addCleanup(collector.server_close)
        self.addCleanup(collector.shutdown)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            http_port = sock.getsockname()[1]
        directory = Path(__file__).resolve().parents[1] / "bin/Release/net11.0/publish"
        env = {**os.environ, "HTTP_PORT": str(http_port), "SERVICEBUS_CONNECTION_STRING": connection_string, "SERVICEBUS_PUBLISH_TOPIC": "calculation",
               "OTEL_EXPORTER_OTLP_ENDPOINT": f"http://127.0.0.1:{collector.server_port}",
               "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
               "OTEL_BSP_SCHEDULE_DELAY": "200",
               "OTEL_TRACES_SAMPLER": "always_on",
               "PRODUCT_API_URL": f"http://127.0.0.1:{sources.server_port}/product",
               "PRICING_API_URL": f"http://127.0.0.1:{sources.server_port}/pricing"}
        process = subprocess.Popen(["dotnet", "Calculator.dll"], cwd=directory, env=env,
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

        def stop():
            process.terminate()
            process.wait(timeout=15)

        self.addCleanup(stop)
        api = f"http://127.0.0.1:{http_port}/calculator/api/graphql"

        def query(operation, variables=None):
            request = Request(api, data=json.dumps({"query": operation, "variables": variables}).encode(),
                              headers={"Content-Type": "application/json",
                                       "traceparent": "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"})
            with urlopen(request, timeout=15) as response:
                result = json.load(response)
            self.assertNotIn("errors", result, result)
            return result["data"]

        for attempt in range(100):
            try:
                query("{products{id}}")
                break
            except OSError:
                if attempt == 99:
                    raise
                await asyncio.sleep(0.1)
        def stored():
            # A fresh receiver peeks from the start of the subscription without removing anything.
            with ServiceBusClient.from_connection_string(connection_string) as client:
                with client.get_subscription_receiver("calculation", "messages") as receiver:
                    return receiver.peek_messages(max_message_count=10)

        async def count(expected):
            messages = []
            for _ in range(100):
                try:
                    messages = await asyncio.to_thread(stored)
                    if len(messages) == expected:
                        return messages
                except Exception:
                    pass
                await asyncio.sleep(0.3)
            self.fail(f"Expected {expected} stored messages, found {len(messages)}")

        def properties(message):
            return {(k.decode() if isinstance(k, bytes) else k): (v.decode() if isinstance(v, bytes) else v)
                    for k, v in (message.application_properties or {}).items()}

        await count(0)
        await asyncio.sleep(2.5)
        self.assertFalse(any(
            "pg_advisory_xact_lock" in attribute.value.string_value
            or "FROM calculator.event_outbox ORDER BY" in attribute.value.string_value
            for span in spans for attribute in span.attributes
        ), "Idle outbox polling must not produce database spans")
        snapshot = query('{calculate(items:[{productId:"source",amount:3}]){snapshot}}')["calculate"]["snapshot"]
        save = "mutation($snapshot:String!){saveCalculation(snapshot:$snapshot){id}}"
        saved = query(save, {"snapshot": snapshot})["saveCalculation"]["id"]
        self.addCleanup(lambda: query("mutation($id:ID!){deleteCalculation(id:$id)}", {"id": saved}))
        message = (await count(1))[0]
        event = json.loads(b"".join(message.body))
        self.assertEqual(message.subject, "calculation/" + saved)
        self.assertEqual(event["specversion"], "1.0")
        self.assertEqual(event["source"], "urn:democomp:calculator")
        self.assertEqual(event["type"], "com.democomp.calculation.created.v1")
        self.assertEqual(event["subject"], "calculation/" + saved)
        self.assertEqual(event["data"], {"id": saved})
        self.assertEqual(event["datacontenttype"], "application/json")
        self.assertIn("time", event)
        self.assertEqual(message.content_type, "application/cloudevents+json")
        self.assertEqual(message.message_id, event["id"])
        self.assertEqual(properties(message)["traceparent"], event["traceparent"])
        self.assertEqual(event["traceparent"].split("-")[1], "0123456789abcdef0123456789abcdef")
        self.assertEqual(query(save, {"snapshot": snapshot})["saveCalculation"]["id"], saved)
        await asyncio.sleep(1.5)
        await count(1)

        docker("stop", name)
        second_snapshot = query('{calculate(items:[{productId:"source",amount:4}]){snapshot}}')["calculate"]["snapshot"]
        second = query(save, {"snapshot": second_snapshot})["saveCalculation"]["id"]
        self.assertTrue(query("mutation($id:ID!){deleteCalculation(id:$id)}", {"id": second})["deleteCalculation"])
        await asyncio.sleep(1)
        docker("start", name)
        await emulator_ready()
        # The emulator recreates its entities on start, so earlier messages are gone;
        # only the event committed during the outage must arrive, exactly once.
        async def published(calculation_id):
            for _ in range(100):
                try:
                    matches = [m for m in await asyncio.to_thread(stored)
                               if json.loads(b"".join(m.body))["data"] == {"id": calculation_id}]
                    if matches:
                        return matches
                except Exception:
                    pass
                await asyncio.sleep(0.3)
            self.fail("Deletion must not discard an already committed creation event")

        await published(second)
        await asyncio.sleep(1.5)
        self.assertEqual(len(await published(second)), 1, "Outbox recovery must publish the event once")
        for _ in range(100):
            producers = [span for span in spans if span.name == "calculation publish"]
            deletes = [span for span in spans if any(
                "DELETE FROM calculator.event_outbox" in attribute.value.string_value
                for attribute in span.attributes
            )]
            if len(producers) >= 2 and len(deletes) >= 2:
                break
            await asyncio.sleep(0.1)
        self.assertGreaterEqual(len(producers), 2, "Actual publication must still be traced")
        self.assertGreaterEqual(len(deletes), 2, "Publication database work must still be traced")
        for span in producers:
            self.assertEqual(span.trace_id.hex(), "0123456789abcdef0123456789abcdef")
            self.assertTrue(span.parent_span_id)
        self.assertTrue(all(
            any(span.parent_span_id == producer.span_id and span.trace_id == producer.trace_id
                for producer in producers)
            for span in deletes
        ), "Outbox deletion spans must be children of publication")
        self.assertFalse(any(
            "pg_advisory_xact_lock" in attribute.value.string_value
            or "FROM calculator.event_outbox ORDER BY" in attribute.value.string_value
            for span in spans for attribute in span.attributes
        ), "Polling spans must stay suppressed when there are queued events")


if __name__ == "__main__":
    unittest.main()
