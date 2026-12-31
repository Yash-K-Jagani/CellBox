from __future__ import annotations

from typing import Any, Callable


class CellBoxLlamaIndexTools:
    """LlamaIndex FunctionTool adapter for a CellBox SandboxSession."""

    def __init__(self, sandbox: Any) -> None:
        self.sb = sandbox

    def as_functions(self) -> list[Callable[..., Any]]:
        def run_shell(command: str) -> dict[str, Any]:
            """Execute a shell command inside CellBox."""
            return self.sb.exec(shell=command)

        def run_code(language: str, code: str) -> dict[str, Any]:
            """Run code inside CellBox stateful kernel."""
            return self.sb.kernel_exec(language, code)

        def read_file(path: str) -> str:
            """Read a UTF-8 file from CellBox."""
            return self.sb.read_file(path)

        def write_file(path: str, content: str) -> dict[str, Any]:
            """Write a UTF-8 file inside CellBox."""
            return self.sb.write_file(path, content)

        return [run_shell, run_code, read_file, write_file]

    def to_llamaindex_tools(self) -> list[Any]:
        fns = self.as_functions()
        try:
            from llama_index.core.tools import FunctionTool  # type: ignore

            return [FunctionTool.from_defaults(fn=fn) for fn in fns]
        except ImportError:
            return fns
