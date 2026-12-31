from __future__ import annotations

import json
from dataclasses import dataclass
from typing import Any, Callable


@dataclass
class CrewAIToolAdapter:
    """Lightweight CrewAI-compatible tool wrapper when crewai is not installed."""

    name: str
    description: str
    func: Callable[..., str]

    def run(self, **kwargs: Any) -> str:
        return self.func(**kwargs)


class CellBoxCrewAITools:
    """CrewAI toolset backed by a CellBox SandboxSession."""

    def __init__(self, sandbox: Any) -> None:
        self.sb = sandbox

    def as_crewai_tools(self) -> list[Any]:
        specs = [
            ("cellbox_shell", "Run a shell command in the CellBox sandbox.", lambda command: json.dumps(self.sb.exec(shell=command))),
            ("cellbox_code", "Execute code in the CellBox sandbox.", lambda language, code: json.dumps(self.sb.kernel_exec(language, code))),
            ("cellbox_read", "Read a file from the CellBox sandbox.", lambda path: self.sb.read_file(path)),
            ("cellbox_write", "Write a file to the CellBox sandbox.", lambda path, content: json.dumps(self.sb.write_file(path, content))),
        ]
        try:
            from crewai.tools import BaseTool  # type: ignore  # noqa: F401
        except ImportError:
            pass
        return [CrewAIToolAdapter(name=n, description=d, func=f) for n, d, f in specs]
