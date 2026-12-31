import asyncio
import io
import json
import unittest
from unittest.mock import patch

from cellbox import AsyncCellBoxClient, CellBoxClient, CellBoxError
from cellbox.integrations import (
    CellBoxADKToolset,
    CellBoxAutoGenToolkit,
    CellBoxCrewAITools,
    CellBoxLangChainTools,
    CellBoxToolkit,
)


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

    def test_toolkit_dispatch(self):
        class DummySB:
            def exec(self, shell=None):
                return {"exit_code": 0, "stdout": shell}
            def kernel_exec(self, lang, code):
                return {"stdout": "ok"}
            def read_file(self, path):
                return "content"
            def write_file(self, path, content):
                return {"status": "ok"}

        tk = CellBoxToolkit(DummySB())
        self.assertEqual(len(tk.openai_tools()), 4)
        self.assertEqual(len(tk.as_callables()), 4)
        out = json.loads(tk.dispatch("run_shell", '{"command": "ls"}'))
        self.assertEqual(out["stdout"], "ls")

    def test_langchain_and_adk_integrations(self):
        class DummySB:
            def exec(self, shell=None):
                return {"exit_code": 0, "stdout": f"sh:{shell}"}
            def kernel_exec(self, lang, code):
                return {"stdout": f"{lang}:{code}"}
            def read_file(self, path):
                return f"read:{path}"
            def write_file(self, path, content):
                return {"status": "ok", "path": path, "bytes": len(content)}

        sb = DummySB()
        lc_tools = CellBoxLangChainTools(sb).to_langchain_tools()
        self.assertEqual(len(lc_tools), 4)
        shell_out = json.loads(lc_tools[0].invoke({"command": "pwd"}))
        self.assertEqual(shell_out["stdout"], "sh:pwd")

        adk_tools = CellBoxADKToolset(sb).as_adk_tools()
        self.assertEqual(len(adk_tools), 4)
        self.assertEqual(adk_tools[1]("python", "1+1")["stdout"], "python:1+1")
        self.assertEqual(adk_tools[2]("/workspace/a.txt")["content"], "read:/workspace/a.txt")

    def test_fleet_management_methods(self):
        def fake_urlopen(req, timeout=60.0):
            if req.full_url.endswith("/v1/sandboxes/summary"):
                return _FakeResp(json.dumps({"total": 2, "running": 2}).encode())
            if req.full_url.endswith("/v1/sandboxes/batch"):
                return _FakeResp(json.dumps({"results": [{"id": "s1", "exit_code": 0}]}).encode())
            return _FakeResp(json.dumps({"sandboxes": [{"id": "s1"}]}).encode())

        client = CellBoxClient("http://127.0.0.1:8080")
        with patch("urllib.request.urlopen", side_effect=fake_urlopen):
            self.assertEqual(len(client.list_sandboxes()), 1)
            self.assertEqual(client.sandboxes_summary()["total"], 2)
            res = client.batch_exec_sandboxes("pwd", all_sandboxes=True)
            self.assertEqual(res["results"][0]["exit_code"], 0)

    def test_async_client_and_workflow(self):
        def fake_urlopen(req, timeout=60.0):
            if req.full_url.endswith("/v1/workflows"):
                return _FakeResp(json.dumps({"name": "wf", "succeeded": 1}).encode())
            if req.full_url.endswith("/v1/sandboxes"):
                return _FakeResp(json.dumps({"id": "cb-async", "status": "running"}).encode())
            if req.full_url.endswith("/exec"):
                return _FakeResp(json.dumps({"exit_code": 0, "stdout": "ok"}).encode())
            return _FakeResp(b"{}")

        async def run():
            ac = AsyncCellBoxClient("http://127.0.0.1:8080")
            wf = await ac.run_workflow("wf", [{"id": "s1", "shell": "echo ok"}])
            self.assertEqual(wf["succeeded"], 1)
            async with ac.sandbox(spec="coding") as sb:
                ex = await sb.exec("echo ok")
                self.assertEqual(ex["stdout"], "ok")

        with patch("urllib.request.urlopen", side_effect=fake_urlopen):
            asyncio.run(run())

    def test_crewai_and_autogen_integrations(self):
        class DummySB:
            def exec(self, shell=None):
                return {"exit_code": 0, "stdout": f"sh:{shell}"}
            def kernel_exec(self, lang, code):
                return {"stdout": f"{lang}:{code}"}
            def read_file(self, path):
                return f"read:{path}"
            def write_file(self, path, content):
                return {"status": "ok"}

        sb = DummySB()
        crew_tools = CellBoxCrewAITools(sb).as_crewai_tools()
        self.assertEqual(len(crew_tools), 4)
        self.assertEqual(json.loads(crew_tools[0].run(command="ls"))["stdout"], "sh:ls")

        ag_funcs = CellBoxAutoGenToolkit(sb).as_autogen_functions()
        self.assertEqual(len(ag_funcs), 4)
        self.assertEqual(ag_funcs["cellbox_run_code"]("python", "1+1")["stdout"], "python:1+1")


if __name__ == "__main__":
    unittest.main()
