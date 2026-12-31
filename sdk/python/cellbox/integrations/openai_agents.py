from __future__ import annotations

from typing import Any


class CellBoxOpenAIAgentsTools:
    """OpenAI Agents SDK tool specification & dispatcher for CellBox."""

    def __init__(self, sandbox: Any) -> None:
        self.sb = sandbox

    def tool_definitions(self) -> list[dict[str, Any]]:
        return [
            {
                "type": "function",
                "name": "cellbox_exec",
                "description": "Execute a shell command inside the CellBox sandbox.",
                "parameters": {
                    "type": "object",
                    "properties": {"command": {"type": "string"}},
                    "required": ["command"],
                },
            },
            {
                "type": "function",
                "name": "cellbox_run_code",
                "description": "Execute stateful code inside the CellBox sandbox.",
                "parameters": {
                    "type": "object",
                    "properties": {
                        "language": {"type": "string"},
                        "code": {"type": "string"},
                    },
                    "required": ["language", "code"],
                },
            },
        ]

    def execute_tool(self, name: str, arguments: dict[str, Any]) -> Any:
        if name == "cellbox_exec":
            return self.sb.exec(shell=arguments["command"])
        if name == "cellbox_run_code":
            return self.sb.kernel_exec(arguments["language"], arguments["code"])
        raise ValueError(f"Unknown CellBox tool: {name}")
