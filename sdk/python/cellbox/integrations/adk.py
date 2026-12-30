from __future__ import annotations

from typing import Any, Callable


class CellBoxADKToolset:
    """Google ADK (Agent Development Kit) toolset for a CellBox SandboxSession."""

    def __init__(self, sandbox: Any) -> None:
        self.sb = sandbox

    def as_adk_tools(self) -> list[Callable[..., Any]]:
        """Return typed Python tool callables compatible with Google ADK agents."""

        def run_shell(command: str) -> dict[str, Any]:
            """Execute a shell command inside the CellBox sandbox.

            Args:
                command: Shell command to run.
            """
            return self.sb.exec(shell=command)

        def run_code(language: str, code: str) -> dict[str, Any]:
            """Execute stateful code inside the CellBox sandbox.

            Args:
                language: Programming language (e.g. python, javascript, bash).
                code: Source code to execute.
            """
            return self.sb.kernel_exec(language, code)

        def read_file(path: str) -> dict[str, str]:
            """Read a file from the CellBox sandbox workspace.

            Args:
                path: Absolute path inside the sandbox.
            """
            return {"path": path, "content": self.sb.read_file(path)}

        def write_file(path: str, content: str) -> dict[str, Any]:
            """Write a file inside the CellBox sandbox workspace.

            Args:
                path: Absolute path inside the sandbox.
                content: UTF-8 file contents.
            """
            return self.sb.write_file(path, content)

        return [run_shell, run_code, read_file, write_file]

    def as_function_tools(self) -> list[Any]:
        """Wrap callables in google.adk.tools.FunctionTool when google-adk is installed."""
        callables = self.as_adk_tools()
        try:
            from google.adk.tools import FunctionTool  # type: ignore

            return [FunctionTool(func=fn) for fn in callables]
        except ImportError:
            return callables
