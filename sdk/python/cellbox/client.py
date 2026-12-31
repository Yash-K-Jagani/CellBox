from __future__ import annotations

import asyncio
import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Iterator


class CellBoxError(RuntimeError):
    def __init__(self, status: int, message: str) -> None:
        super().__init__(f"CellBox API error ({status}): {message}")
        self.status = status
        self.message = message


class SandboxSession:
    """Context-managed handle to a live CellBox sandbox."""

    def __init__(self, client: CellBoxClient, data: dict[str, Any]) -> None:
        self._client = client
        self.data = data
        self.id: str = data["id"]

    def __enter__(self) -> SandboxSession:
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        self.destroy()

    def exec(
        self,
        shell: str | None = None,
        cmd: list[str] | None = None,
        work_dir: str | None = None,
        timeout_sec: float | None = None,
    ) -> dict[str, Any]:
        payload: dict[str, Any] = {}
        if shell is not None:
            payload["shell"] = shell
        if cmd is not None:
            payload["cmd"] = cmd
        if work_dir is not None:
            payload["work_dir"] = work_dir
        if timeout_sec is not None:
            payload["timeout_sec"] = timeout_sec
        return self._client._request("POST", f"/v1/sandboxes/{self.id}/exec", payload)

    def exec_stream(self, shell: str, timeout_sec: float | None = None) -> Iterator[dict[str, Any]]:
        payload: dict[str, Any] = {"shell": shell}
        if timeout_sec is not None:
            payload["timeout_sec"] = timeout_sec
        return self._client._stream_sse(f"/v1/sandboxes/{self.id}/exec/stream", payload)

    def kernel_exec(self, language: str, code: str, timeout_sec: float | None = None) -> dict[str, Any]:
        payload: dict[str, Any] = {"language": language, "code": code}
        if timeout_sec is not None:
            payload["timeout_sec"] = timeout_sec
        return self._client._request("POST", f"/v1/sandboxes/{self.id}/kernel/exec", payload)

    def write_file(self, path: str, content: str) -> dict[str, Any]:
        return self._client._request("POST", f"/v1/sandboxes/{self.id}/files", {"path": path, "content": content})

    def batch_write(self, files: dict[str, str]) -> dict[str, Any]:
        return self._client._request("POST", f"/v1/sandboxes/{self.id}/files/batch", {"files": files})

    def read_file(self, path: str) -> str:
        q = urllib.parse.urlencode({"path": path})
        res = self._client._request("GET", f"/v1/sandboxes/{self.id}/files?{q}")
        return res.get("content", "")

    def list_dir(self, path: str = "/workspace") -> list[dict[str, Any]]:
        q = urllib.parse.urlencode({"path": path, "list": "true"})
        res = self._client._request("GET", f"/v1/sandboxes/{self.id}/files?{q}")
        return res.get("entries", [])

    def snapshot(self, label: str = "") -> dict[str, Any]:
        return self._client._request("POST", f"/v1/sandboxes/{self.id}/snapshots", {"label": label})

    def restore(self, snapshot_id: str) -> dict[str, Any]:
        return self._client._request("POST", f"/v1/sandboxes/{self.id}/snapshots/{snapshot_id}/restore", {})

    def destroy(self) -> None:
        self._client.destroy_sandbox(self.id)


class CellBoxClient:
    """Zero-dependency Python client for the CellBox HTTP/SSE daemon."""

    def __init__(self, base_url: str = "http://127.0.0.1:8080", api_key: str | None = None, timeout: float = 60.0) -> None:
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout

    def health(self) -> dict[str, Any]:
        return self._request("GET", "/healthz")

    def specs(self) -> list[dict[str, Any]]:
        return self._request("GET", "/v1/specs").get("specs", [])

    def stats(self) -> dict[str, Any]:
        return self._request("GET", "/v1/stats")

    def sandbox(
        self,
        spec: str | None = None,
        profile: str | None = None,
        network_mode: str | None = None,
        workspace_host_path: str | None = None,
        region: str | None = None,
        tags: list[str] | None = None,
    ) -> SandboxSession:
        payload: dict[str, Any] = {}
        if spec:
            payload["spec"] = spec
        if profile:
            payload["profile"] = profile
        if network_mode:
            payload["network_mode"] = network_mode
        if workspace_host_path:
            payload["workspace_host_path"] = workspace_host_path
        if region:
            payload["region"] = region
        if tags:
            payload["tags"] = tags
        data = self._request("POST", "/v1/sandboxes", payload)
        return SandboxSession(self, data)

    def usage(self, tenant_id: str | None = None) -> dict[str, Any]:
        if tenant_id:
            return self._request("GET", f"/v1/usage/{tenant_id}")
        return self._request("GET", "/v1/usage")

    def cluster_workers(self) -> list[dict[str, Any]]:
        return self._request("GET", "/v1/cluster/workers").get("workers", [])

    def cluster_summary(self) -> dict[str, Any]:
        return self._request("GET", "/v1/cluster/summary")

    def create_api_key(self, tenant_id: str, role: str = "operator", max_sandboxes: int = 0) -> dict[str, Any]:
        return self._request("POST", "/v1/auth/keys", {
            "tenant_id": tenant_id,
            "role": role,
            "max_sandboxes": max_sandboxes,
        })

    def revoke_api_key(self, key_id: str) -> dict[str, Any]:
        return self._request("DELETE", f"/v1/auth/keys/{key_id}")

    def run_code(
        self,
        language: str,
        code: str,
        sandbox_id: str | None = None,
        timeout_sec: float | None = None,
    ) -> dict[str, Any]:
        payload: dict[str, Any] = {"language": language, "code": code}
        if sandbox_id:
            payload["sandbox_id"] = sandbox_id
        if timeout_sec is not None:
            payload["timeout_sec"] = timeout_sec
        return self._request("POST", "/v1/code/run", payload)

    def destroy_sandbox(self, sandbox_id: str) -> dict[str, Any]:
        return self._request("DELETE", f"/v1/sandboxes/{sandbox_id}")

    def list_sandboxes(self) -> list[dict[str, Any]]:
        return self._request("GET", "/v1/sandboxes").get("sandboxes", [])

    def sandboxes_summary(self) -> dict[str, Any]:
        return self._request("GET", "/v1/sandboxes/summary")

    def batch_create_sandboxes(self, count: int = 2, config: dict[str, Any] | None = None) -> dict[str, Any]:
        return self._request("POST", "/v1/sandboxes/batch", {
            "action": "create",
            "count": count,
            "config": config or {},
        })

    def batch_exec_sandboxes(self, shell: str, ids: list[str] | None = None, all_sandboxes: bool = False) -> dict[str, Any]:
        return self._request("POST", "/v1/sandboxes/batch", {
            "action": "exec",
            "shell": shell,
            "ids": ids or [],
            "all": all_sandboxes,
        })

    def batch_destroy_sandboxes(self, ids: list[str] | None = None, all_sandboxes: bool = False) -> dict[str, Any]:
        return self._request("POST", "/v1/sandboxes/batch", {
            "action": "destroy",
            "ids": ids or [],
            "all": all_sandboxes,
        })

    def get_recording(self, sandbox_id: str) -> dict[str, Any]:
        return self._request("GET", f"/v1/sandboxes/{sandbox_id}/recording")

    def run_workflow(self, name: str, steps: list[dict[str, Any]]) -> dict[str, Any]:
        return self._request("POST", "/v1/workflows", {"name": name, "steps": steps})

    def _headers(self) -> dict[str, str]:
        h = {"Content-Type": "application/json"}
        if self.api_key:
            h["Authorization"] = f"Bearer {self.api_key}"
        return h

    def _request(self, method: str, path: str, body: dict[str, Any] | None = None) -> dict[str, Any]:
        data = json.dumps(body).encode("utf-8") if body is not None else None
        req = urllib.request.Request(self.base_url + path, data=data, headers=self._headers(), method=method)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw) if raw else {}
        except urllib.error.HTTPError as e:
            raw = e.read().decode("utf-8", errors="replace")
            try:
                msg = json.loads(raw).get("error", raw)
            except Exception:
                msg = raw
            raise CellBoxError(e.code, msg) from e

    def _stream_sse(self, path: str, body: dict[str, Any]) -> Iterator[dict[str, Any]]:
        data = json.dumps(body).encode("utf-8")
        req = urllib.request.Request(self.base_url + path, data=data, headers=self._headers(), method="POST")
        with urllib.request.urlopen(req, timeout=self.timeout) as resp:
            for raw_line in resp:
                line = raw_line.decode("utf-8", errors="replace").strip()
                if line.startswith("data: "):
                    yield json.loads(line[6:])


class AsyncSandboxSession:
    """Async context-managed handle wrapping SandboxSession."""

    def __init__(self, sync_session: SandboxSession) -> None:
        self._sb = sync_session
        self.id = sync_session.id

    async def __aenter__(self) -> AsyncSandboxSession:
        return self

    async def __aexit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        await self.destroy()

    async def exec(self, shell: str | None = None, cmd: list[str] | None = None) -> dict[str, Any]:
        return await asyncio.to_thread(self._sb.exec, shell=shell, cmd=cmd)

    async def kernel_exec(self, language: str, code: str) -> dict[str, Any]:
        return await asyncio.to_thread(self._sb.kernel_exec, language, code)

    async def write_file(self, path: str, content: str) -> dict[str, Any]:
        return await asyncio.to_thread(self._sb.write_file, path, content)

    async def read_file(self, path: str) -> str:
        return await asyncio.to_thread(self._sb.read_file, path)

    async def destroy(self) -> dict[str, Any]:
        return await asyncio.to_thread(self._sb.destroy)


class AsyncCellBoxClient:
    """Zero-dependency asyncio client for CellBox."""

    def __init__(self, base_url: str = "http://127.0.0.1:8080", api_key: str | None = None, timeout: float = 60.0) -> None:
        self._sync = CellBoxClient(base_url=base_url, api_key=api_key, timeout=timeout)

    def sandbox(self, **kwargs: Any) -> _AsyncSandboxCM:
        return _AsyncSandboxCM(self._sync, kwargs)

    async def run_code(self, language: str, code: str, sandbox_id: str | None = None) -> dict[str, Any]:
        return await asyncio.to_thread(self._sync.run_code, language, code, sandbox_id)

    async def run_workflow(self, name: str, steps: list[dict[str, Any]]) -> dict[str, Any]:
        return await asyncio.to_thread(self._sync.run_workflow, name, steps)

    async def sandboxes_summary(self) -> dict[str, Any]:
        return await asyncio.to_thread(self._sync.sandboxes_summary)


class _AsyncSandboxCM:
    def __init__(self, sync_client: CellBoxClient, kwargs: dict[str, Any]) -> None:
        self._sync = sync_client
        self._kwargs = kwargs
        self._sess: AsyncSandboxSession | None = None

    async def __aenter__(self) -> AsyncSandboxSession:
        sb = await asyncio.to_thread(self._sync.sandbox, **self._kwargs)
        self._sess = AsyncSandboxSession(sb)
        return self._sess

    async def __aexit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        if self._sess is not None:
            await self._sess.destroy()
