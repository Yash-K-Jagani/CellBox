import io
import json
import unittest
from unittest.mock import patch

from cellbox import CellBoxClient, CellBoxError


class _FakeResp(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class TestCellBoxPythonSDK(unittest.TestCase):
    def test_sandbox_context_manager(self):
        calls = []

        def fake_urlopen(req, timeout=60.0):
            calls.append((req.method, req.full_url, req.headers.get("Authorization")))
            if req.method == "POST" and req.full_url.endswith("/v1/sandboxes"):
                return _FakeResp(json.dumps({"id": "cb-123", "status": "running"}).encode())
            if req.method == "POST" and req.full_url.endswith("/kernel/exec"):
                return _FakeResp(json.dumps({"stdout": "42\n", "stderr": "", "error": ""}).encode())
            if req.method == "DELETE":
                return _FakeResp(json.dumps({"status": "destroyed"}).encode())
            return _FakeResp(b"{}")

        client = CellBoxClient("http://127.0.0.1:8080", api_key="tok")
        with patch("urllib.request.urlopen", side_effect=fake_urlopen):
            with client.sandbox(spec="coding") as sb:
                res = sb.kernel_exec("python", "print(42)")
                self.assertEqual(res["stdout"], "42\n")

        self.assertEqual(len(calls), 3)
        self.assertEqual(calls[0][2], "Bearer tok")
        self.assertEqual(calls[2][0], "DELETE")


if __name__ == "__main__":
    unittest.main()
