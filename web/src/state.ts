export type Status = "running" | "pending" | "completed" | "rejected" | "failed" | "cancelled";
interface Connector {
  source: string;
  adapter: "salesforce" | "github" | "generic";
  event: string;
  planId: string;
  callback?: {event: string; signal: string; key: string};
}
export interface Summary { id: string; planId: string; status: Status; created: string; connector?: Connector }
export type Decision = "approve" | "reject";
export type ReviewDecision = Decision | "edit";
export type AgentReviewDecision = "accept" | "reject" | "revise";
export type AgentReviewPhase = "answer" | "workspace";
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
export interface Observation { tool: string; input: string; result: string; feedback?: string; callId?: string }
export interface WorkspaceCheck { path: string; args: string[] | null; sha256: string }
export interface WorkspaceGrant { id: string; files: string[]; tools: string[]; check?: WorkspaceCheck }
export interface WorkspaceProposal { path: string; sha256: string; old?: string; new?: string; wholeFile?: boolean; check?: WorkspaceCheck }
export interface AgentPreview {
  turn: number;
  maxTurns: number;
  tools: string[];
  history: Observation[];
  workspace?: string;
  proposal?: WorkspaceProposal;
  find?: Observation;
  reviewFinal?: boolean;
  draft?: string;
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
  mode: "local" | "api" | "chatgpt" | "custom" | "custom-responses" | "anthropic";
  identity: string;
  url: string;
  models: string[];
  labels?: Record<string,string>;
  workspaces?: Record<string,WorkspaceGrant>;
  localFind?: boolean;
  fileSharing?: Record<string,"ask" | "selected" | "private">;
  binding: string;
  status: "ready" | "disabled" | "unavailable" | "no-models" | "sign-in-required" | "consent-required";
}
interface Checkpoint {
  state: "pending" | "waiting" | "sleeping" | "completing" | Outcome;
  stepId: string;
  phase: "execute" | "approval" | "signal" | "join" | "cleanup" | "effect" | "review" | "reconcile" | "model" | "infer" | "agent" | "workspace" | "apply" | "answer" | "find" | "find_apply" | "done";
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
  outputKind?: "agent";
  toolCalls?: Observation[];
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
  | { kind: "task.completing"; actor?: string; commandId?: string; expiredAt?: string; children?: string[]; join?: Join; winnerId?: string }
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
  | { kind: "agent.proposed"; turn: number; intentSeq: number; proposal: WorkspaceProposal; workspace: string }
  | { kind: "agent.approved" | "agent.rejected"; turn: number; approvalSeq: number; actor: string; commandId: string; decision: Decision }
  | { kind: "agent.observed"; turn: number; intentSeq?: number; observation: Observation }
  | { kind: "agent.find"; turn: number; intentSeq: number; observation: Observation }
  | { kind: "agent.find_decided"; turn: number; approvalSeq: number; actor: string; commandId: string; decision: "home" | "machine" | "reject" }
  | { kind: "agent.find_finished"; turn: number; observation: Observation; resolution: "private" | "incomplete" | "interrupted" }
  | { kind: "agent.completed"; turn: number; intentSeq: number; output: string }
  | { kind: "agent.drafted"; turn: number; intentSeq: number; output: string }
  | { kind: "agent.accepted" | "agent.declined"; turn: number; approvalSeq: number; actor: string; commandId: string; decision: "accept" | "reject" }
  | { kind: "agent.revised"; turn: number; approvalSeq: number; actor: string; commandId: string; decision: "revise"; observation: Observation }
  | { kind: "agent.failed" | "agent.paused" | "agent.uncertain"; turn: number; intentSeq?: number; error: string; modelFailure?: string }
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
interface RunView extends Summary {
  lastSeq: number;
  task: Task;
  tasks: Task[];
  approval?: Approval;
  modelAttemptsRemaining?: number;
  outputTokensRemaining?: number;
  executionDeadline?: string;
}
interface RunPage extends RunView { events: Entry[] | null }
export interface Run extends RunView {
  createdEvent: CreatedEntry;
  recent: Entry[];
}
export const timelineLimit = 64;

export const pendingReview = (task: Task) => task.state==="waiting" && task.phase==="review" ? task.review : undefined;
export const safeSequence = (seq: number) => Number.isSafeInteger(seq) && seq > 0;
function sameCheck(a: WorkspaceCheck | undefined, b: WorkspaceCheck | undefined) {
  if (!a || !b) return a===b;
  const aa = a.args ?? [];
  const ba = b.args ?? [];
  return a.path===b.path && a.sha256===b.sha256 && aa.length===ba.length && aa.every((arg,i) => arg===ba[i]);
}
function sameProposal(a: WorkspaceProposal | undefined, b: WorkspaceProposal | undefined) {
  if (!a || !b) return a===b;
  return a.path===b.path && a.sha256===b.sha256 && a.old===b.old && a.new===b.new && a.wholeFile===b.wholeFile && sameCheck(a.check,b.check);
}
function sameAgent(a: AgentPreview | undefined, b: AgentPreview | undefined) {
  if (!a || !b) return a===b;
  return a.turn===b.turn && a.maxTurns===b.maxTurns && a.tools.length===b.tools.length
    && a.reviewFinal===b.reviewFinal && a.draft===b.draft && a.workspace===b.workspace && sameProposal(a.proposal,b.proposal)
    && a.find?.callId===b.find?.callId && a.find?.input===b.find?.input
    && a.tools.every((tool,i) => tool===b.tools[i]) && a.history.length===b.history.length
    && a.history.every(({tool,input,result,feedback,callId},i) => {
      const prior = b.history[i];
      return tool===prior.tool && input===prior.input && result===prior.result && feedback===prior.feedback && callId===prior.callId;
    });
}
export function sameModel(a: ModelProposal | undefined, b: ModelProposal) {
  return a?.seq===b.seq && a.account===b.account && a.model===b.model && a.prompt===b.prompt
    && a.binding===b.binding && a.warning===b.warning && sameAgent(a.agent,b.agent);
}
export function modelIsCurrent(runId: string, taskId: string, model: ModelProposal, phase: "model" | AgentReviewPhase = "model") {
  if (state.runRead!=="ready" || selectedId!==runId || state.current?.id!==runId) return false;
  const task = state.current.tasks.find(task => task.id===taskId);
  return task?.state==="waiting" && task.phase===phase && sameModel(task.model,model);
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
let selection: {abort: AbortController; stream?: EventSource; retry?: number} | undefined;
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

export async function request<T>(path: string, body?: string, method = body === undefined ? "GET" : "POST", signal?: AbortSignal): Promise<T> {
  const headers: Record<string,string> = {"Content-Type":"application/json"};
  if (path==="models" && method==="GET") headers["X-TukTuk-Discovery"] = "1";
  const response = await fetch(`/api/${path}`, {method,body,headers,signal});
  if (!response.ok) {
    const endpoint = path.split("?")[0];
    const model = endpoint==="models" || endpoint.startsWith("models/") || (method==="POST" && endpoint.endsWith("/model"));
    const message = model ? modelHTTPMessage(response.status,endpoint)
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

async function readPage(id: string, after: number, limit: number, signal?: AbortSignal) {
  const {events, ...view} = await request<RunPage>(`runs/${id}?after=${after}&limit=${limit}`,undefined,"GET",signal);
  return {events:events ?? [],view};
}

export async function readRunEvents(id: string, after: number, limit: number, signal?: AbortSignal) {
  return (await readPage(id,after,limit,signal)).events;
}

async function loadRun(id: string, signal: AbortSignal): Promise<Run> {
  const prior = state.current?.id===id ? state.current : undefined;
  let createdEvent = prior?.createdEvent;
  let recent = prior?.recent ?? [];
  let after = prior?.lastSeq ?? 0;
  if (!createdEvent) {
    const first = await readPage(id,0,1,signal);
    const entry = first.events[0];
    if (entry?.type!=="run.created") throw Error("Run creation is unavailable.");
    createdEvent = entry;
    if (first.view.lastSeq===1) return {...first.view,createdEvent,recent:[entry]};
    if (first.view.lastSeq<=timelineLimit) {
      recent = [entry];
      after = 1;
    } else {
      after = first.view.lastSeq-timelineLimit;
    }
  }
  for (;;) {
    const {events,view} = await readPage(id,after,timelineLimit,signal);
    if (events.length) {
      recent = events.length===timelineLimit ? events : [...recent.slice(Math.max(0,recent.length+events.length-timelineLimit)),...events];
      after = events[events.length-1].seq;
    }
    if (after===view.lastSeq) return {...view,createdEvent,recent};
    if (!events.length) throw Error("Run history is unavailable.");
  }
}

export async function select(id: string) {
  selection?.abort.abort();
  selection?.stream?.close();
  clearTimeout(selection?.retry);
  selectedId = id;
  const watch: NonNullable<typeof selection> = {abort:new AbortController()};
  selection = watch;

  function retry(error?: unknown) {
    if (watch!==selection) return;
    state.onConnection(false);
    if (error instanceof HTTPError && error.status<500) return;
    watch.retry = window.setTimeout(() => void update().catch(retry), 2000);
  }

  async function update() {
    if (watch!==selection) return;
    setRunRead("loading");
    let run: Run;
    try {
      run = await loadRun(id,watch.abort.signal);
    } catch (error) {
      if (watch!==selection) return;
      setRunRead("unavailable");
      throw error;
    }
    if (watch!==selection) return;
    state.onConnection(true);
    if (state.current?.id===id && state.current.lastSeq===run.lastSeq) {
      setRunRead("ready");
    } else {
      state.current = run;
      state.runRead = "ready";
      const i = state.runs.findIndex(summary => summary.id===id);
      if (i!==-1 && state.runs[i].status!==run.status) {
        const {id,planId,status,created,connector} = run;
        state.runs[i] = {id,planId,status,created,connector};
      }
      state.onRun();
      state.onList();
    }
    if (run.status!=="pending" && run.status!=="running") return;
    const stream = new EventSource(`/api/runs/${id}/events?notify=1&after=${run.lastSeq}`);
    watch.stream = stream;
    stream.onopen = () => { if (watch===selection && watch.stream===stream) state.onConnection(true); };
    stream.onmessage = () => {
      if (watch!==selection || watch.stream!==stream) return;
      stream.close();
      watch.stream = undefined;
      void update().catch(retry);
    };
    stream.onerror = () => {
      if (watch!==selection || watch.stream!==stream) return;
      if (stream.readyState===EventSource.CLOSED) {
        watch.stream = undefined;
        retry();
      } else {
        state.onConnection(false);
      }
    };
  }

  try {
    await update();
  } catch (error) {
    if (state.current?.id===id) retry(error);
    throw error;
  }
}

// Resolve ambiguous command replies from the committed suffix, even if other
// tasks have advanced far enough to evict the command from the visible window.
async function committedSince(id: string, after: number, match: (entry: Entry) => boolean) {
  const run = state.current;
  if (run?.id!==id || selectedId!==id || state.runRead!=="ready") return false;
  if (run.recent.some(entry => entry.seq>after && match(entry))) return true;
  const end = run.recent[0].seq-1;
  const signal = selection?.abort.signal;
  try {
    while (after<end) {
      const events = await readRunEvents(id,after,Math.min(timelineLimit,end-after),signal);
      if (signal?.aborted || !events.length) return false;
      if (events.some(match)) return true;
      after += events.length;
    }
  } catch { /* No confirmation; preserve the command's original error. */ }
  return false;
}

export class UnconfirmedStart extends Error {}

export async function start(planId: string, input: string, commandId: string) {
  const value = JSON.parse(input);
  if (!value || typeof value !== "object" || Array.isArray(value)) throw Error("Enter a JSON object.");
  // Preserve the original number tokens; JSON.stringify would round large IDs.
  const body = `{"planId":${JSON.stringify(planId)},"commandId":${JSON.stringify(commandId)},"input":${input}}`;
  try {
    return (await request<Summary>("runs?summary=1",body)).id;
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
    await request(`runs/${runId}/review?summary=1`,body);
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

export async function authorizeModel(runId: string, taskId: string, model: ModelProposal, binding: string, commandId: string, workspace?: string) {
  const {seq} = model;
  if (!safeSequence(seq) || !modelIsCurrent(runId,taskId,model)) {
    throw Error("This model proposal is no longer current. Check the task.");
  }
  const reload = () => selectedId===runId ? select(runId) : Promise.resolve();
  let result: RunView;
  try {
    result = await request<RunView>(`runs/${runId}/model?summary=1`,JSON.stringify({taskId,seq,binding,commandId,maxTurns:model.agent?.maxTurns,workspace}));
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

export class UnconfirmedWorkspace extends Error {}

export async function decideWorkspace(runId: string, taskId: string, model: ModelProposal, decision: Decision, commandId: string) {
  const {seq} = model;
  if (!safeSequence(seq) || !modelIsCurrent(runId,taskId,model,"workspace")) {
    throw Error("This workspace proposal is no longer current. Check the task.");
  }
  const reload = () => selectedId===runId ? select(runId) : Promise.resolve();
  const after = state.current!.lastSeq;
  try {
    await request(`runs/${runId}/workspace?summary=1`,JSON.stringify({taskId,seq,commandId,decision}));
  } catch (error) {
    await reload().catch(() => state.onConnection(false));
    if (await committedSince(runId,after,entry => {
      if (entry.type!=="task.transition") return false;
      const p = entry.payload;
      return (p.kind==="agent.approved" || p.kind==="agent.rejected") && p.taskId===taskId
        && p.approvalSeq===seq && p.commandId===commandId && p.decision===decision;
    })) return true;
    if (error instanceof HTTPError) {
      switch (error.status) {
        case 400: case 413: throw Error("The server rejected this workspace decision.");
        case 401: case 403: throw Error("This workspace decision is not allowed. Check your operator session and access.");
        case 404: throw Error("The workspace task or run was not found.");
        case 409: throw Error("This workspace proposal is no longer current. Check the task.");
      }
    }
    throw new UnconfirmedWorkspace("The workspace decision could not be confirmed.");
  }
  const [view,list] = await Promise.allSettled([reload(),refresh()]);
  if (view.status==="rejected" || list.status==="rejected") state.onConnection(false);
  return view.status==="fulfilled";
}

export class UnconfirmedAgentReview extends Error {}

export async function reviewAgent(runId: string, taskId: string, model: ModelProposal, phase: AgentReviewPhase,
    decision: AgentReviewDecision, commandId: string, feedback?: string) {
  const {seq} = model;
  if (!safeSequence(seq) || !modelIsCurrent(runId,taskId,model,phase)) {
    throw Error("This agent review is no longer current. Check the task.");
  }
  if (decision==="revise" && state.current!.modelAttemptsRemaining===0) {
    throw Error("No model attempts remain for this run. Revision is unavailable.");
  }
  const reload = () => selectedId===runId ? select(runId) : Promise.resolve();
  const after = state.current!.lastSeq;
  try {
    await request(`runs/${runId}/agent-review?summary=1`,JSON.stringify({taskId,seq,commandId,decision,feedback}));
  } catch (error) {
    await reload().catch(() => state.onConnection(false));
    if (await committedSince(runId,after,entry => {
      if (entry.type!=="task.transition") return false;
      const p = entry.payload;
      if (p.taskId!==taskId) return false;
      switch (p.kind) {
        case "agent.revised":
        case "agent.accepted":
        case "agent.declined":
          return p.approvalSeq===seq && p.commandId===commandId && p.decision===decision
            && (p.kind!=="agent.revised" || p.observation.feedback===feedback);
        default: return false;
      }
    })) return true;
    if (error instanceof HTTPError) {
      switch (error.status) {
        case 400: case 413:
          throw Error(decision==="revise"
            ? "The server rejected this revision. Feedback must fit within 2048 bytes and the next prompt within 16 KiB."
            : "The server rejected this agent decision.");
        case 401: case 403: throw Error("This agent decision is not allowed. Check your operator session and access.");
        case 404: throw Error("The agent task or run was not found.");
        case 409:
          if (decision==="revise" && modelIsCurrent(runId,taskId,model,phase)) {
            throw Error("The server refused this revision. The next prompt may exceed 16 KiB.");
          }
          throw Error("This agent review is no longer current. Check the task.");
      }
    }
    throw new UnconfirmedAgentReview("The agent decision could not be confirmed.");
  }
  const [view,list] = await Promise.allSettled([reload(),refresh()]);
  if (view.status==="rejected" || list.status==="rejected") state.onConnection(false);
  return view.status==="fulfilled";
}

async function command(run: Run, action: "decision" | "cancel" | "resolve", data: object) {
  const body = JSON.stringify({...data,commandId:crypto.randomUUID()});
  await request(`runs/${run.id}/${action}?summary=1`,body);
  if (selectedId===run.id) await select(run.id);
  await refresh();
}
