from __future__ import annotations

from typing import Any, Callable


class CellBoxAutoGenToolkit:
    """AutoGen / AG2 function registration adapter for CellBox."""

    def __init__(self, sandbox: Any) -> None:
        self.sb = sandbox

    def as_autogen_functions(self) -> dict[str, Callable[..., Any]]:
        def run_shell(command: str) -> dict[str, Any]:
            return self.sb.exec(shell=command)

        def run_code(language: str, code: str) -> dict[str, Any]:
            return self.sb.kernel_exec(language, code)

        def read_file(path: str) -> str:
            return self.sb.read_file(path)

        def write_file(path: str, content: str) -> dict[str, Any]:
            return self.sb.write_file(path, content)

        return {
            "cellbox_run_shell": run_shell,
            "cellbox_run_code": run_code,
            "cellbox_read_file": read_file,
            "cellbox_write_file": write_file,
        }
