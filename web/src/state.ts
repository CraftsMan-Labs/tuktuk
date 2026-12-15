export type Status = "running" | "pending" | "completed" | "rejected" | "failed" | "cancelled";
export interface Summary { id: string; planId: string; status: Status; created: string }
type Decision = "approve" | "reject";
interface ApprovalDecision {
  approvalSeq: number;
  actor: string;
  commandId: string;
  decision: Decision;
}
export interface Approval { stepId: string; approvalSeq: number; prompt: string }
type Outcome = "completed" | "rejected" | "failed" | "cancelled";
export type Join = "allSettled" | "failFast" | "any";
export type Resolution = "applied" | "notApplied";
export interface EffectIntent {
  action: string;
  target: { url: string; strategy: "idempotent" | "verify" | "manual"; ttlSeconds: number };
  digest: string;
  key: string;
  createdAt: string;
}
interface Checkpoint {
  state: "pending" | "waiting" | "sleeping" | "completing" | Outcome;
  stepId: string;
  phase: "execute" | "approval" | "signal" | "join" | "cleanup" | "effect" | "reconcile" | "done";
}
export interface Task extends Checkpoint {
  id: string;
  until?: string;
  parentId?: string;
  approval?: Approval;
  children?: string[];
  join?: Join;
  winnerId?: string;
  effect?: EffectIntent;
  intentSeq?: number;
}
interface SignalReceipt {
  name: string;
  key: string;
  version: 1;
  digest: string;
  actor: string;
  commandId: string;
  receivedAt: string;
}
type Transition = { version: 1; taskId: string; from: Checkpoint; to: Checkpoint; outcome?: Outcome } & (
  | { kind: "branch" | "completed" | "rejected" }
  | { kind: "approval.requested"; prompt: string }
  | ({ kind: "approval.decided" } & ApprovalDecision)
  | { kind: "failed"; error?: string }
  | { kind: "signal.received"; signal: SignalReceipt }
  | { kind: "signal.sleeping"; wait: { name: string; key: string; until?: string } }
  | { kind: "signal.consumed"; receiptSeq: number }
  | { kind: "signal.timeout"; expiredAt: string }
  | { kind: "parallel.spawn" | "parallel.join"; children: string[]; join: Join; winnerId?: string }
  | { kind: "task.completing"; actor?: string; commandId?: string; children?: string[]; join?: Join; winnerId?: string }
  | { kind: "task.cancelled"; actor?: string }
  | { kind: "effect.intent"; effect: EffectIntent }
  | { kind: "effect.accepted" | "effect.uncertain"; effect: EffectIntent; intentSeq: number }
  | { kind: "effect.resolved"; effect: EffectIntent; intentSeq: number; actor: string; commandId: string; resolution: Resolution }
);
interface JournalEntry<Type extends string, Payload> {
  seq: number;
  type: Type;
  payload: Payload;
  prevHash: string;
  hash: string;
}
type CreatedEntry = JournalEntry<"run.created", {
  plan: unknown; input: unknown; actor: string; commandId: string; digest: string; created: string;
}>;
export type Entry =
  | CreatedEntry
  | JournalEntry<"step.completed", { stepId: string; next: string }>
  | JournalEntry<"approval.requested", { stepId: string; prompt: string }>
  | JournalEntry<"approval.decided", { stepId: string } & ApprovalDecision>
  | JournalEntry<"run.completed" | "run.rejected", { stepId: string }>
  | JournalEntry<"run.failed", { stepId: string; error: string }>
  | JournalEntry<"task.transition", Transition>;
export interface Run extends Summary {
  events: [CreatedEntry, ...Entry[]];
  task: Task;
  tasks: Task[];
  approval?: Approval;
}
interface Widget { id: string; title: string; text: string }
interface Layout { theme: "light" | "dark"; inspectorOpen: boolean }

export async function subscribeUI(render: (widgets: Widget[]) => void) {
  const layout = await request<Layout>("ui/layout");
  const updates = new EventSource("/api/ui/events");
  let version = 0;
  updates.addEventListener("ui.updated", async () => {
    const current = ++version;
    try {
      const widgets = await request<Widget[]>("ui/widgets");
      if (current === version) render(widgets);
    } catch { state.onConnection(false); }
  });
  return layout;
}

export const state = {
  runs: [] as Summary[], current: undefined as Run | undefined,
  onList: () => {}, onRun: () => {}, onConnection: (_online: boolean) => {},
};
let stream: EventSource | undefined;
let selection = 0;
let listVersion = 0;

class HTTPError extends Error {
  constructor(readonly status: number, message: string) { super(message); }
}

export async function request<T>(path: string, body?: string, method = body === undefined ? "GET" : "POST"): Promise<T> {
  const response = await fetch(`/api/${path}`, {method, body, headers: {"Content-Type":"application/json"}});
  if (!response.ok) {
    const message = response.status === 409 ? "This action is no longer available. Check the current run."
      : response.status === 400 || response.status === 413 ? "Check the workflow and JSON input (object, up to 64 KiB)."
      : `Request failed: ${response.status} ${response.statusText}`;
    throw new HTTPError(response.status,message);
  }
  if (response.status === 204) return undefined as T;
  if (path.startsWith("runs/") && method === "GET" && "rawJSON" in JSON) {
    // Preserve numeric tokens in the inspector, including IDs beyond Number.MAX_SAFE_INTEGER.
    const raw = JSON as JSON & {rawJSON: (source: string) => unknown};
    return JSON.parse(await response.text(), (key, value, context?: {source?: string}) => {
      if (typeof value === "number" && context?.source && !Number.isSafeInteger(value)) {
        return raw.rawJSON(context.source);
      }
      return value;
    });
  }
  return response.json();
}

export async function refresh() {
  const version = ++listVersion;
  const runs = await request<Summary[]>("runs");
  if (version !== listVersion) return;
  state.onConnection(true);
  if (version === 1 || runs.length !== state.runs.length || runs.some((r,i) => r.id !== state.runs[i].id || r.status !== state.runs[i].status)) {
    state.runs = runs;
    state.onList();
  }
}

export async function select(id: string) {
  const version = ++selection;
  const run = await request<Run>(`runs/${id}`);
  if (version !== selection) return;
  stream?.close();
  state.current = run;
  state.onRun();
  state.onList();
  if (run.status !== "pending" && run.status !== "running") return;
  const events = new EventSource(`/api/runs/${id}/events?after=${run.events.at(-1)!.seq}`);
  stream = events;
  events.onmessage = () => {
    if (version !== selection) return;
    events.close();
    // Read the committed view, including any events written during this callback.
    Promise.all([select(id),refresh()]).catch(() => state.onConnection(false));
  };
  events.onerror = () => state.onConnection(false);
  events.onopen = () => state.onConnection(true);
}

export class UnconfirmedStart extends Error {}

export async function start(planId: string, input: string, commandId: string) {
  const value = JSON.parse(input);
  if (!value || typeof value !== "object" || Array.isArray(value)) throw Error("Enter a JSON object.");
  // Preserve the original number tokens; JSON.stringify would round large IDs.
  const body = `{"planId":${JSON.stringify(planId)},"commandId":${JSON.stringify(commandId)},"input":${input}}`;
  try {
    return (await request<Summary>("runs",body)).id;
  } catch (error) {
    if (error instanceof HTTPError) {
      switch (error.status) {
        case 400: case 401: case 403: case 409: case 413: throw error;
      }
    }
    // A failed response can follow a durable run creation.
    throw new UnconfirmedStart("Start not confirmed.");
  }
}

export async function decide(run: Run, {stepId, approvalSeq}: Approval, decision: Decision) {
  await command(run, "decision", {runId:run.id,stepId,approvalSeq,decision});
}

export async function cancelTask(run: Run, taskId: string) {
  await command(run, "cancel", {taskId});
}

export async function resolveEffect(run: Run, taskId: string, intentSeq: number, resolution: Resolution) {
  await command(run, "resolve", {taskId,intentSeq,resolution});
}

async function command(run: Run, action: "decision" | "cancel" | "resolve", data: object) {
  const body = JSON.stringify({...data,commandId:crypto.randomUUID()});
  await request(`runs/${run.id}/${action}`,body);
  if (state.current === run) await select(run.id);
  await refresh();
}
