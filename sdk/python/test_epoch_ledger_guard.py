import json
import pathlib
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import epoch_ledger_guard as elg

VECTOR = json.loads((pathlib.Path(__file__).parents[2] / "testdata" / "webhook-vector.json").read_text())


class Fake(BaseHTTPRequestHandler):
    calls = 0

    def do_POST(self):
        Fake.calls += 1
        self.rfile.read(int(self.headers["Content-Length"]))
        key = self.headers["Idempotency-Key"]
        if key == "html":
            self.send_response(404)
            self.send_header("Content-Length", "9")
            self.end_headers()
            self.wfile.write(b"not found")
            return
        if key == "stale":
            status, body = 412, {"error": "old"}
        elif key == "reused":
            status, body = 422, {"error": "conflict"}
        elif key == "busy" and Fake.calls == 1:
            status, body = 503, {"error": "retry"}
        else:
            status, body = 200, {"state": "COMPLETED", "downstream_status": 200, "note": ""}
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


class ClientTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Fake)
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()
        cls.client = elg.Client(f"http://127.0.0.1:{cls.server.server_port}/")

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def submit(self, key):
        return self.client.submit("pay", "t", "a", key, 1, b"{}")

    def test_retries_a_busy_ledger(self):
        Fake.calls = 0
        self.assertEqual(self.submit("busy").state, "COMPLETED")
        self.assertEqual(Fake.calls, 2)

    def test_typed_errors(self):
        with self.assertRaises(elg.Fenced):
            self.submit("stale")
        with self.assertRaises(elg.Conflict):
            self.submit("reused")

    def test_answer_that_is_not_json(self):
        with self.assertRaises(elg.GuardError) as caught:
            self.submit("html")
        self.assertEqual(caught.exception.status, 404)

    def test_signature_vector(self):
        v = VECTOR
        got = elg.sign(v["secret"], v["route"], v["tenant"], v["aggregate"], v["key"], v["epoch"],
                       v["body"].encode(), v["timestamp"])
        self.assertEqual(got, v["signature"])


if __name__ == "__main__":
    unittest.main()
