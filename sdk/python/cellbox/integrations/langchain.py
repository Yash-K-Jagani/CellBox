from __future__ import annotations

import json
from dataclasses import dataclass
from typing import Any, Callable


@dataclass
class LangChainToolAdapter:
    """Lightweight LangChain-compatible tool wrapper when langchain_core is not installed."""

    name: str
    description: str
    func: Callable[..., str]

    def invoke(self, tool_input: dict[str, Any] | str) -> str:
        if isinstance(tool_input, str):
            tool_input = json.loads(tool_input)
        return self.func(**tool_input)

    def __call__(self, **kwargs: Any) -> str:
        return self.func(**kwargs)


class CellBoxLangChainTools:
    """LangChain tool adapter for a CellBox SandboxSession."""

    def __init__(self, sandbox: Any) -> None:
        self.sb = sandbox

    def _run_shell(self, command: str) -> str:
        return json.dumps(self.sb.exec(shell=command))

    def _run_code(self, language: str, code: str) -> str:
        return json.dumps(self.sb.kernel_exec(language, code))

    def _read_file(self, path: str) -> str:
        return self.sb.read_file(path)

    def _write_file(self, path: str, content: str) -> str:
        return json.dumps(self.sb.write_file(path, content))

    def to_langchain_tools(self) -> list[Any]:
        """Return LangChain StructuredTool instances if langchain_core is installed, else adapters."""
        specs = [
            ("cellbox_run_shell", "Execute a shell command inside the CellBox sandbox.", self._run_shell),
            ("cellbox_run_code", "Run stateful code (python, javascript, bash) inside the CellBox sandbox.", self._run_code),
            ("cellbox_read_file", "Read a UTF-8 file from the CellBox sandbox.", self._read_file),
            ("cellbox_write_file", "Write a UTF-8 file inside the CellBox sandbox.", self._write_file),
        ]
        try:
            from langchain_core.tools import StructuredTool  # type: ignore

            return [
                StructuredTool.from_function(func=fn, name=name, description=desc)
                for name, desc, fn in specs
            ]
        except ImportError:
            return [
                LangChainToolAdapter(name=name, description=desc, func=fn)
                for name, desc, fn in specs
            ]
