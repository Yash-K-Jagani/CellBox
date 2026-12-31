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
  template?: string;
  network_mode?: string;
  workspace_host_path?: string;
  region?: string;
  tags?: string[];
}

export interface EvalSuite {
  name: string;
  spec?: string;
  concurrency?: number;
  tasks: Array<{
    name: string;
    files?: Record<string, string>;
    run_cmd?: string;
    check_cmd: string;
    timeout_sec?: number;
  }>;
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

  async execStream(shell: string, onEvent: (ev: { stream: string; data: string }) => void, timeoutSec?: number): Promise<void> {
    const res = await this.client.rawFetch("POST", `/v1/sandboxes/${this.id}/exec/stream`, { shell, timeout_sec: timeoutSec });
    if (!res.body) return;
    const reader = res.body.getReader();
    const dec = new TextDecoder();
    let buf = "";
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      const lines = buf.split("\n");
      buf = lines.pop() ?? "";
      for (const line of lines) {
        if (line.startsWith("data: ")) {
          onEvent(JSON.parse(line.slice(6)));
        }
      }
    }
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

  fork(count = 1): Promise<{ forks: SandboxInfo[] }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/fork`, { count });
  }

  gitStatus(): Promise<ExecResult> {
    return this.client.request("GET", `/v1/sandboxes/${this.id}/git/status`);
  }

  gitDiff(): Promise<ExecResult> {
    return this.client.request("GET", `/v1/sandboxes/${this.id}/git/diff`);
  }

  gitApply(patch: string): Promise<ExecResult> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/git/apply`, { patch });
  }

  gitClone(url: string, branch?: string, dest?: string): Promise<ExecResult> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/git/clone`, { url, branch, dest });
  }

  stats(): Promise<{ sandbox_id: string; driver: string; status: string; memory_bytes: number; cpu_percent: number; pids: number }> {
    return this.client.request("GET", `/v1/sandboxes/${this.id}/stats`);
  }

  pause(): Promise<{ status: string }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/pause`, {});
  }

  unpause(): Promise<{ status: string }> {
    return this.client.request("POST", `/v1/sandboxes/${this.id}/unpause`, {});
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

  runEval(suite: EvalSuite): Promise<{ suite_name: string; total: number; passed: number; failed: number }> {
    return this.request("POST", "/v1/eval", suite);
  }

  runWorkflow(name: string, steps: Array<Record<string, unknown>>): Promise<Record<string, unknown>> {
    return this.request("POST", "/v1/workflows", { name, steps });
  }

  destroySandbox(id: string): Promise<{ status: string }> {
    return this.request("DELETE", `/v1/sandboxes/${id}`);
  }

  listSandboxes(): Promise<{ sandboxes: SandboxInfo[] }> {
    return this.request("GET", "/v1/sandboxes");
  }

  sandboxesSummary(): Promise<Record<string, unknown>> {
    return this.request("GET", "/v1/sandboxes/summary");
  }

  batchCreateSandboxes(count = 2, config: CreateSandboxOptions = {}): Promise<{ sandboxes: SandboxInfo[]; errors?: string[] }> {
    return this.request("POST", "/v1/sandboxes/batch", { action: "create", count, config });
  }

  batchExecSandboxes(shell: string, ids: string[] = [], all = false): Promise<{ results: Array<Record<string, unknown>> }> {
    return this.request("POST", "/v1/sandboxes/batch", { action: "exec", shell, ids, all });
  }

  batchDestroySandboxes(ids: string[] = [], all = false): Promise<{ destroyed: number; errors?: string[] }> {
    return this.request("POST", "/v1/sandboxes/batch", { action: "destroy", ids, all });
  }

  getRecording(id: string): Promise<{ sandbox_id: string; count: number; frames: Array<Record<string, unknown>> }> {
    return this.request("GET", `/v1/sandboxes/${id}/recording`);
  }

  usage(tenantId?: string): Promise<Record<string, unknown>> {
    return this.request("GET", tenantId ? `/v1/usage/${tenantId}` : "/v1/usage");
  }

  clusterWorkers(): Promise<{ workers: Array<Record<string, unknown>> }> {
    return this.request("GET", "/v1/cluster/workers");
  }

  clusterSummary(): Promise<{ workers: number; total_capacity: number; active_sandboxes: number }> {
    return this.request("GET", "/v1/cluster/summary");
  }

  createApiKey(tenantId: string, role: "admin" | "operator" | "readonly" = "operator", maxSandboxes = 0): Promise<{ key: Record<string, unknown>; token: string }> {
    return this.request("POST", "/v1/auth/keys", {
      tenant_id: tenantId,
      role,
      max_sandboxes: maxSandboxes,
    });
  }

  revokeApiKey(keyId: string): Promise<{ status: string }> {
    return this.request("DELETE", `/v1/auth/keys/${keyId}`);
  }

  async rawFetch(method: string, path: string, body?: unknown): Promise<Response> {
    const headers: Record<string, string> = { "Content-Type": "application/json" };
    if (this.apiKey) headers["Authorization"] = `Bearer ${this.apiKey}`;
    const res = await fetch(this.baseUrl + path, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    if (!res.ok) {
      const data = (await res.json().catch(() => ({}))) as { error?: string };
      throw new CellBoxError(res.status, data.error || res.statusText);
    }
    return res;
  }

  async request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const res = await this.rawFetch(method, path, body);
    return (await res.json().catch(() => ({}))) as T;
  }
}
