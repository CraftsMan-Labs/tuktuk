export type Status = "running" | "pending" | "completed" | "rejected" | "failed" | "cancelled";
interface Connector {
  source: string;
  adapter: "salesforce" | "github" | "generic";
  event: string;
  planId: string;
  callback?: {event: string; signal: string; key: string};
}
export interface Summary { id: string; planId: string; status: Status; created: string; connector?: Connector }
type Decision = "approve" | "reject";
export type ReviewDecision = Decision | "edit";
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
interface EffectTarget { url: string; strategy: "idempotent" | "verify" | "manual"; ttlSeconds: number }
export interface Review {
  stepId: string;
  approvalSeq: number;
  action: string;
  target: EffectTarget;
  body: string;
  digest: string;
  policyVersion: string;
  policyDigest: string;
  allowEdit: boolean;
}
export interface EffectIntent {
  action: string;
  target: EffectTarget;
  digest: string;
  key: string;
  createdAt: string;
}
export interface Observation { tool: string; input: string; result: string }
export interface AgentPreview {
  turn: number;
  maxTurns: number;
  tools: string[];
  history: Observation[];
}
export interface ModelProposal {
  account: string;
  model: string;
  prompt: string;
  seq: number;
  binding?: string;
  warning?: string;
  agent?: AgentPreview;
}
export interface ModelAccount {
  account: string;
  mode: "local" | "api" | "chatgpt";
  identity: string;
  url: string;
  models: string[];
  labels?: Record<string,string>;
  binding: string;
  status: "ready" | "disabled" | "unavailable" | "no-models" | "sign-in-required" | "consent-required";
}
interface Checkpoint {
  state: "pending" | "waiting" | "sleeping" | "completing" | Outcome;
  stepId: string;
  phase: "execute" | "approval" | "signal" | "join" | "cleanup" | "effect" | "review" | "reconcile" | "model" | "infer" | "agent" | "done";
}
export interface Task extends Checkpoint {
  id: string;
  until?: string;
  parentId?: string;
  approval?: Approval;
  review?: Review;
  children?: string[];
  join?: Join;
  winnerId?: string;
  effect?: EffectIntent;
  intentSeq?: number;
  model?: ModelProposal;
  output?: string;
}
interface SignalReceipt {
  name: string;
  key: string;
  version: 1;
  digest: string;
  actor: string;
  commandId: string;
  receivedAt: string;
  event?: string;
  parentId?: string;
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
  | { kind: "review.requested" | "review.invalidated"; review: Review; gate: unknown }
  | { kind: "review.edited"; review: Review; actor: string; commandId: string; approvalSeq: number; body: unknown }
  | { kind: "review.decided"; review: Review; actor: string; commandId: string; decision: Decision }
  | { kind: "effect.intent"; effect: EffectIntent; approvalSeq?: number }
  | { kind: "effect.accepted" | "effect.uncertain"; effect: EffectIntent; intentSeq: number }
  | { kind: "effect.resolved"; effect: EffectIntent; intentSeq: number; actor: string; commandId: string; resolution: Resolution }
  | { kind: "model.requested"; prompt: string }
  | { kind: "model.intent"; model: {seq: number; binding: string}; actor: string; commandId: string }
  | { kind: "model.completed"; intentSeq: number; output: string }
  | { kind: "model.paused" | "model.uncertain"; intentSeq: number; error: string }
  | { kind: "agent.requested"; prompt: string }
  | { kind: "agent.intent"; turn: number; prompt: string; model: {seq: number; binding: string; maxTurns: number}; actor?: string }
  | { kind: "agent.observed"; turn: number; intentSeq: number; observation: Observation }
  | { kind: "agent.completed"; turn: number; intentSeq: number; output: string }
  | { kind: "agent.failed" | "agent.paused" | "agent.uncertain"; turn: number; intentSeq?: number; error: string }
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
  connector?: Connector;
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

export const pendingReview = (task: Task) => task.state==="waiting" && task.phase==="review" ? task.review : undefined;
export const safeSequence = (seq: number) => Number.isSafeInteger(seq) && seq > 0;
function sameAgent(a: AgentPreview | undefined, b: AgentPreview | undefined) {
  if (!a || !b) return a===b;
  return a.turn===b.turn && a.maxTurns===b.maxTurns && a.tools.length===b.tools.length
    && a.tools.every((tool,i) => tool===b.tools[i]) && a.history.length===b.history.length
    && a.history.every(({tool,input,result},i) => {
      const prior = b.history[i];
      return tool===prior.tool && input===prior.input && result===prior.result;
    });
}
export function modelIsCurrent(runId: string, taskId: string, model: ModelProposal) {
  if (state.runRead!=="ready" || selectedId!==runId || state.current?.id!==runId) return false;
  const task = state.current.tasks.find(task => task.id===taskId);
  const current = task?.model;
  return task?.state==="waiting" && task.phase==="model" && current?.seq===model.seq && current.account===model.account
    && current.model===model.model && current.prompt===model.prompt && current.binding===model.binding
    && current.warning===model.warning && sameAgent(current.agent,model.agent);
}
export function sameReview(a: Review | undefined, b: Review) {
  return a?.approvalSeq===b.approvalSeq && a.stepId===b.stepId && a.digest===b.digest && a.policyDigest===b.policyDigest;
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

type RunRead = "loading" | "ready" | "unavailable";
export const state = {
  runs: [] as Summary[], current: undefined as Run | undefined,
  runRead: "loading" as RunRead, onRunRead: () => {},
  onList: () => {}, onRun: () => {}, onConnection: (_online: boolean) => {},
};
let stream: EventSource | undefined;
let selection = 0;
let selectedId: string | undefined;
let listVersion = 0;

class HTTPError extends Error {
  constructor(readonly status: number, message: string) { super(message); }
}

function modelHTTPMessage(status: number, path: string) {
  if (status===502 && path==="models/logout") {
    return "Signed out locally, but OpenAI session revocation was not confirmed. Disconnect TukTuk in ChatGPT Settings.";
  }
  switch (status) {
    case 400: case 413: return "The server rejected this model request.";
    case 401: case 403: return "This operation is not allowed. Check your operator session and model access.";
    case 404: return "The model account or run was not found.";
    case 409: return "This model request is no longer current. Check the task and refresh the catalog.";
    default: return "Model access is unavailable. Check the server configuration and refresh the catalog.";
  }
}

export async function request<T>(path: string, body?: string, method = body === undefined ? "GET" : "POST"): Promise<T> {
  const headers: Record<string,string> = {"Content-Type":"application/json"};
  if (path==="models" && method==="GET") headers["X-TukTuk-Discovery"] = "1";
  const response = await fetch(`/api/${path}`, {method,body,headers});
  if (!response.ok) {
    const model = path==="models" || path.startsWith("models/") || (method==="POST" && path.endsWith("/model"));
    const message = model ? modelHTTPMessage(response.status,path)
      : response.status === 409 ? "This action is no longer available. Check the current run."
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

function setRunRead(read: RunRead) {
  state.runRead = read;
  state.onRunRead();
}

export async function select(id: string) {
  selectedId = id;
  const version = ++selection;
  setRunRead("loading");
  let run: Run;
  try {
    run = await request<Run>(`runs/${id}`);
  } catch (error) {
    if (version === selection) setRunRead("unavailable");
    throw error;
  }
  if (version !== selection) return;
  stream?.close();
  state.current = run;
  state.runRead = "ready";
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

export async function reviewEffect(runId: string, taskId: string, review: Review, decision: ReviewDecision, replacement: string) {
  const {stepId,approvalSeq,digest,policyDigest} = review;
  if (!safeSequence(approvalSeq)) throw Error("This review sequence cannot be represented exactly.");
  if (state.runRead!=="ready" || selectedId!==runId || state.current?.id!==runId ||
      !state.current.tasks.some(task => task.id===taskId && sameReview(pendingReview(task),review))) {
    throw Error("This review is no longer current. Check the current task.");
  }
  let body = JSON.stringify({taskId,stepId,approvalSeq,digest,policyDigest,decision,commandId:crypto.randomUUID()});
  if (decision==="edit") {
    if (!review.allowEdit) throw Error("The action policy does not allow edits.");
    const max = 64 * 1024;
    if (replacement.length > max || new TextEncoder().encode(replacement).length > max) {
      throw Error("The replacement JSON must be at most 64 KiB.");
    }
    try {
      if (!/^[\t\n\r ]*\{/.test(replacement)) throw Error();
      JSON.parse(replacement);
    } catch { throw Error("Enter a valid JSON object."); }
    // Validate syntax without reserializing the object: number tokens are part of the proposal.
    body = `${body.slice(0,-1)},"body":${replacement}}`;
  }
  const reload = () => selectedId===runId ? select(runId) : Promise.resolve();
  try {
    await request(`runs/${runId}/review`,body);
  } catch (error) {
    if (error instanceof HTTPError) {
      if (error.status===403) throw Error(decision==="edit" ? "This edit is not allowed." : "This review decision is not allowed.");
      if (error.status===400 || error.status===413) {
        throw Error(decision==="edit" ? "The server rejected the replacement JSON. Check the object and its size." : "The server rejected this review decision.");
      }
    }
    await reload().catch(() => state.onConnection(false));
    if (error instanceof HTTPError && error.status===409) throw Error("This review is no longer current. Check the current task.");
    throw Error("The review submission could not be confirmed. Check the current task before trying again.");
  }
  const updated = await Promise.allSettled([reload(),refresh()]);
  if (updated.some(result => result.status==="rejected")) {
    state.onConnection(false);
    throw Error("The review was recorded, but the console could not reload.");
  }
}

export class UnconfirmedModel extends Error {}

export async function authorizeModel(runId: string, taskId: string, model: ModelProposal, binding: string, commandId: string) {
  const {seq} = model;
  if (!safeSequence(seq) || !modelIsCurrent(runId,taskId,model)) {
    throw Error("This model proposal is no longer current. Check the task.");
  }
  const reload = () => selectedId===runId ? select(runId) : Promise.resolve();
  let result: Run;
  try {
    result = await request<Run>(`runs/${runId}/model`,JSON.stringify({taskId,seq,binding,commandId,maxTurns:model.agent?.maxTurns}));
  } catch (error) {
    await reload().catch(() => state.onConnection(false));
    if (error instanceof HTTPError && [400,401,403,404,409,413].includes(error.status)) throw error;
    throw new UnconfirmedModel("The request outcome could not be confirmed. Check the current task. If the model already ran, another attempt may bill you twice.");
  }
  const updates = await Promise.allSettled([reload(),refresh()]);
  if (updates.some(update => update.status==="rejected")) {
    state.onConnection(false);
    throw Error("The server accepted the authorization, but the console could not reload. Check the current run before deciding again.");
  }
  return result.tasks.find(task => task.id===taskId)?.model?.warning;
}

async function command(run: Run, action: "decision" | "cancel" | "resolve", data: object) {
  const body = JSON.stringify({...data,commandId:crypto.randomUUID()});
  await request(`runs/${run.id}/${action}`,body);
  if (state.current === run) await select(run.id);
  await refresh();
}
