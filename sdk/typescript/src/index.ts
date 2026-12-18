export interface SandboxInfo {
  id: string;
  driver_id: string;
  profile: string;
  image: string;
  status: string;
}

export interface ExecResult {
  exit_code: number;
  stdout: string;
  stderr: string;
  duration: number;
  timed_out: boolean;
}

export interface KernelResult {
  sandbox_id: string;
  language: string;
  stdout: string;
  stderr: string;
  error?: string;
}

export interface CreateSandboxOptions {
  spec?: string;
  profile?: string;
  network_mode?: string;
  workspace_host_path?: string;
}

export class CellBoxError extends Error {
  constructor(public readonly status: number, message: string) {
    super(`CellBox API error (${status}): ${message}`);
  }
}

export class SandboxSession {
  constructor(private readonly client: CellBoxClient, public readonly info: SandboxInfo) {}

  get id(): string {
    return this.info.id;
  }

  exec(shell: string, workDir?: string, timeoutSec?: number): Promise<ExecResult> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/exec`, {
      shell,
      work_dir: workDir,
      timeout_sec: timeoutSec,
    });
  }

  kernelExec(language: "python" | "javascript", code: string, timeoutSec?: number): Promise<KernelResult> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/kernel/exec`, {
      language,
      code,
      timeout_sec: timeoutSec,
    });
  }

  writeFile(path: string, content: string): Promise<{ status: string; path: string }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/files`, { path, content });
  }

  batchWrite(files: Record<string, string>): Promise<{ status: string; count: number }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/files/batch`, { files });
  }

  async readFile(path: string): Promise<string> {
    const q = new URLSearchParams({ path });
    const res = await this.client.request<{ content: string }>("GET", `/v1/sandboxes/${this.id}/files?${q}`);
    return res.content;
  }

  snapshot(label = ""): Promise<{ id: string; size_bytes: number }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/snapshots`, { label });
  }

  restore(snapshotId: string): Promise<{ status: string }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/snapshots/${snapshotId}/restore`, {});
  }

  destroy(): Promise<{ status: string }> {
    return this.client.destroySandbox(this.id);
  }
}

export class CellBoxClient {
  private readonly baseUrl: string;

  constructor(baseUrl = "http://127.0.0.1:8080", private readonly apiKey?: string) {
    this.baseUrl = baseUrl.replace(/\/+$/, "");
  }

  async createSandbox(opts: CreateSandboxOptions = {}): Promise<SandboxSession> {
    const info = await this.request<SandboxInfo>("POST", "/v1/sandboxes", opts);
    return new SandboxSession(this, info);
  }

  runCode(language: "python" | "javascript" | "bash" | "sh", code: string, sandboxId?: string): Promise<ExecResult> {
    return this.request("POST", "/v1/code/run", { language, code, sandbox_id: sandboxId });
  }

  destroySandbox(id: string): Promise<{ status: string }> {
    return this.request("DELETE", `/v1/sandboxes/${id}`);
  }

  async request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const headers: Record<string, string> = { "Content-Type": "application/json" };
    if (this.apiKey) headers["Authorization"] = `Bearer ${this.apiKey}`;

    const res = await fetch(this.baseUrl + path, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    const data = (await res.json().catch(() => ({}))) as T & { error?: string };
    if (!res.ok) {
      throw new CellBoxError(res.status, data.error || res.statusText);
    }
    return data;
  }
}
