import { SandboxSession } from "./index.js";

/**
 * Vercel AI SDK compatible tool factory backed by a CellBox SandboxSession.
 */
export function createCellBoxVercelTools(sb: SandboxSession) {
  return {
    cellbox_shell: {
      description: "Execute a shell command inside the CellBox sandbox.",
      execute: async ({ command }: { command: string }) => sb.exec(command),
    },
    cellbox_code: {
      description: "Execute stateful Python or JavaScript code inside the CellBox sandbox.",
      execute: async ({ language, code }: { language: "python" | "javascript"; code: string }) =>
        sb.kernelExec(language, code),
    },
    cellbox_read_file: {
      description: "Read a UTF-8 file from the CellBox sandbox workspace.",
      execute: async ({ path }: { path: string }) => ({ path, content: await sb.readFile(path) }),
    },
    cellbox_write_file: {
      description: "Write a UTF-8 file inside the CellBox sandbox workspace.",
      execute: async ({ path, content }: { path: string; content: string }) => sb.writeFile(path, content),
    },
  };
}
