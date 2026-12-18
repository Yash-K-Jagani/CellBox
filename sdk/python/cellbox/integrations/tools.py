from __future__ import annotations

import json
from typing import Any, Callable

from ..client import SandboxSession


class CellBoxToolkit:
    """Framework-agnostic tool adapter for OpenAI Agents, LangGraph, CrewAI, and Google ADK."""

    def __init__(self, session: SandboxSession) -> None:
        self.sb = session

    def run_shell(self, command: str) -> str:
        """Execute a shell command inside the sandbox /workspace and return stdout/stderr."""
        res = self.sb.exec(shell=command)
        return json.dumps(res)

    def run_python(self, code: str) -> str:
        """Execute Python code in a persistent stateful REPL kernel inside the sandbox."""
        res = self.sb.kernel_exec("python", code)
        return json.dumps(res)

    def read_file(self, path: str) -> str:
        """Read a file from the sandbox."""
        return self.sb.read_file(path)

    def write_file(self, path: str, content: str) -> str:
        """Write a file into the sandbox."""
        return json.dumps(self.sb.write_file(path, content))

    def as_callables(self) -> list[Callable[..., str]]:
        """Return plain Python functions suitable for Google ADK, LangGraph, or PydanticAI."""
        return [self.run_shell, self.run_python, self.read_file, self.write_file]

    def openai_tools(self) -> list[dict[str, Any]]:
        """Return OpenAI-compatible function-calling tool definitions."""
        return [
            {
                "type": "function",
                "function": {
                    "name": "run_shell",
                    "description": "Execute a shell command inside the isolated CellBox sandbox.",
                    "parameters": {
                        "type": "object",
                        "required": ["command"],
                        "properties": {"command": {"type": "string"}},
                    },
                },
            },
            {
                "type": "function",
                "function": {
                    "name": "run_python",
                    "description": "Run Python code in a persistent stateful REPL kernel inside the sandbox.",
                    "parameters": {
                        "type": "object",
                        "required": ["code"],
                        "properties": {"code": {"type": "string"}},
                    },
                },
            },
            {
                "type": "function",
                "function": {
                    "name": "read_file",
                    "description": "Read a file from the sandbox.",
                    "parameters": {
                        "type": "object",
                        "required": ["path"],
                        "properties": {"path": {"type": "string"}},
                    },
                },
            },
            {
                "type": "function",
                "function": {
                    "name": "write_file",
                    "description": "Write a file into the sandbox.",
                    "parameters": {
                        "type": "object",
                        "required": ["path", "content"],
                        "properties": {
                            "path": {"type": "string"},
                            "content": {"type": "string"},
                        },
                    },
                },
            },
        ]

    def dispatch(self, name: str, arguments: str | dict[str, Any]) -> str:
        args = json.loads(arguments) if isinstance(arguments, str) else arguments
        fn_map: dict[str, Callable[..., str]] = {
            "run_shell": self.run_shell,
            "run_python": self.run_python,
            "read_file": self.read_file,
            "write_file": self.write_file,
        }
        if name not in fn_map:
            raise ValueError(f"Unknown tool: {name}")
        return fn_map[name](**args)
