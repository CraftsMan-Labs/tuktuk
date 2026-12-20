import { request, safeSequence, type AgentPreview, type ModelAccount, type Observation, type Summary, type Task } from "./state.js";

export interface Destination { account: string; model: string; binding: string }
export interface SessionItem { id: string; created: string; account: string; model: string; title: string; turns: number }
interface SessionPage { items: SessionItem[]; more: boolean }
export interface Session extends Destination { id: string; messages: string[]; toolCalls?: Observation[] }
interface ChatView extends Summary { tasks: Task[] }
export interface ToolScope { tools: string[]; maxTurns: number; workspace?: string }
export interface ChatPreview { runId: string; taskId: string; seq: number; prompt: string; scope?: ToolScope }
export type FindRequest = {kind: "folder" | "file" | "any"; name: string};
export type FindScope = "home" | "machine";
export type FindDecision = {scope: FindScope | "reject"; token?: never} |
  {scope: "share" | "private"; token: string};
export interface FindFile {path: string; token: string}
export interface FindScan {text: string; ticket: string; mode: "ask" | "selected"; files: FindFile[]}
export interface FindSnapshot {result: string; token: string}

export const sharedFind = (call: Observation) =>
  call.tool === "find_path" && call.result.startsWith("Shared file excerpt:\n");
export interface BoundFind { seq: number; callId: string; request: FindRequest; turn: number }
type WaitingChat = {state: "find"; find: BoundFind; calls: Observation[]};
export type ChatResult = WaitingChat | {state: "completed"; answer: string; calls: Observation[]} |
  {state: "stopped"; warning: string; calls: Observation[]};
export interface PendingChat {
  preview: ChatPreview;
  destination: Destination;
  messages: string[];
  result: WaitingChat;
}

export const sessionPageSize = 30;
export const promptLimit = 16 * 1024;
const encoder = new TextEncoder();
export const promptBytes = (prompt: string) => encoder.encode(prompt).length;
const validRun = (id: unknown): id is string => typeof id === "string" && /^[a-zA-Z0-9_-]{1,64}$/.test(id);
export const validBinding = (binding: unknown): binding is string => typeof binding === "string" && /^[a-f0-9]{64}$/.test(binding);
export const sameDestination = (left: Destination, right: Destination) =>
  left.account === right.account && left.model === right.model && left.binding === right.binding;
export const allowedDestination = (account: ModelAccount, destination: Destination) =>
  account.status === "ready" && account.account === destination.account && account.binding === destination.binding &&
  validBinding(account.binding) && account.models.includes(destination.model);
const validCall = (id: unknown): id is string => typeof id === "string" && /^[a-zA-Z0-9_.:-]{1,128}$/.test(id);

function validObservation(call: Observation | undefined): call is Observation {
  return Boolean(call && validCall(call.callId) && typeof call.tool === "string" &&
    typeof call.input === "string" && typeof call.result === "string");
}

function toolHistory(calls: Observation[] | undefined) {
  if (calls == null) return [];
  if (!Array.isArray(calls) || calls.length > 7 || !calls.every(validObservation)) {
    throw Error("The server returned an invalid tool history.");
  }
  return calls;
}

function chatTask(view: ChatView, runId: string, taskId: string) {
  const task = view?.tasks?.[0];
  return view?.id === runId && view.planId === "chat" && view.tasks?.length === 1 && task?.id === taskId ? task : undefined;
}

function pinnedScope(agent: AgentPreview, scope: ToolScope) {
  return Array.isArray(agent.tools) && agent.tools.length === scope.tools.length &&
    scope.tools.every((tool,i) => agent.tools[i] === tool) &&
    agent.maxTurns === scope.maxTurns && agent.workspace === scope.workspace;
}

function pendingFind(task: Task, preview: ChatPreview, destination: Destination): WaitingChat | undefined {
  const model = task.model;
  const agent = model?.agent;
  const call = agent?.find;
  const scope = preview.scope;
  if (task.state !== "waiting" || task.phase !== "find" || !scope || !model || !agent || !call ||
      call.tool !== "find_path" || !validCall(call.callId) || call.result ||
      model.account !== destination.account || model.model !== destination.model || model.binding !== destination.binding ||
      model.prompt !== preview.prompt || !safeSequence(model.seq) || model.seq < preview.seq ||
      !Number.isInteger(agent.turn) || agent.turn < 1 || agent.turn >= agent.maxTurns ||
      !pinnedScope(agent,scope) || !scope.tools.includes("find_path")) return;
  let query: FindRequest;
  try { query = JSON.parse(call.input); } catch { return; }
  if (!query || (query.kind !== "folder" && query.kind !== "file" && query.kind !== "any") ||
      typeof query.name !== "string" || !query.name || promptBytes(query.name) > 255) return;
  return {state:"find",find:{seq:model.seq,callId:call.callId,request:query,turn:agent.turn},calls:toolHistory(task.toolCalls)};
}

// Inspect an already-authorized run; this neither authorizes a model nor repeats a decision.
export function pendingChat(view: ChatView): PendingChat | undefined {
  const task = validRun(view.id) && chatTask(view,view.id,view.id);
  if (!task || task.phase !== "find") return;
  const model = task.model;
  const agent = model?.agent;
  if (!model || !agent || !validBinding(model.binding) || !Array.isArray(agent.tools) ||
      !Number.isInteger(agent.maxTurns) || agent.maxTurns < 2 || agent.maxTurns > 8) return;
  const {account,model:name,binding,prompt,seq} = model;
  const destination = {account,model:name,binding};
  const preview = {runId:view.id,taskId:task.id,seq,prompt,
    scope:{tools:agent.tools,maxTurns:agent.maxTurns,workspace:agent.workspace}};
  try {
    const messages: unknown = JSON.parse(prompt);
    if (!Array.isArray(messages) || !messages.length || messages.length % 2 !== 1 ||
        !messages.every(message => typeof message === "string")) return;
    const result = pendingFind(task,preview,destination);
    if (result) return {preview,destination,messages:messages as string[],result};
  } catch { /* Malformed history is never actionable. */ }
}

export function readSessions(offset: number, query: string, signal: AbortSignal) {
  const params = new URLSearchParams({offset:String(offset),limit:String(sessionPageSize),q:query});
  return request<SessionPage>(`v1/sessions?${params}`,undefined,"GET",signal);
}

export async function readSession(id: string) {
  if (!validRun(id)) throw Error("The conversation ID is invalid.");
  const session = await request<Session>(`v1/sessions/${id}`);
  if (session.id !== id || typeof session.account !== "string" || typeof session.model !== "string" ||
      !validBinding(session.binding) || !Array.isArray(session.messages) || !session.messages.length ||
      session.messages.length % 2 !== 0 || !session.messages.every(message => typeof message === "string")) {
    throw Error("The server did not return a complete conversation.");
  }
  if (session.toolCalls != null) toolHistory(session.toolCalls);
  return session;
}

async function post(path: string, body: object, headers: Record<string,string> = {}) {
  return fetch(`/api/v1/${path}`, {
    method:"POST", mode:"same-origin", credentials:"same-origin", redirect:"error",
    headers:{"Content-Type":"application/json", ...headers}, body:JSON.stringify(body),
  });
}

function responseError(response: Response, description: string) {
  switch (response.status) {
    case 401: return Error("Your workspace sign-in expired. Reload and sign in again.");
    case 403: return Error(`${description} is not allowed for this workspace or model account.`);
    case 409: return Error(`${description} is no longer current. Check the execution before sending again.`);
    case 413: return Error("This conversation exceeds the server’s prompt limit. Shorten the draft or branch an earlier turn.");
    default: return Error(`${description} failed (HTTP ${response.status}).`);
  }
}

export async function pinPreview(destination: Destination, prompt: string, scope?: ToolScope): Promise<ChatPreview> {
  const {account,model} = destination;
  const response = await post("sessions?summary=1", {
    commandId:crypto.randomUUID(),account,model,prompt,tools:scope?.tools,maxTurns:scope?.maxTurns,
  }, {"X-TukTuk-Chat":"1"});
  if (!response.ok) throw responseError(response,"Conversation preview");
  const view = await response.json() as ChatView;
  const task = view.tasks?.[0];
  const proposal = task?.model;
  const agent = proposal?.agent;
  const exactAgent = scope
    ? agent && agent.turn === 1 && pinnedScope(agent,{tools:scope.tools,maxTurns:scope.maxTurns}) &&
      (agent.history == null || Array.isArray(agent.history) && !agent.history.length) &&
      !agent.proposal && !agent.find && !agent.reviewFinal && !agent.draft
    : !agent;
  if (!validRun(view.id) || view.planId !== "chat" || view.tasks?.length !== 1 || !task ||
      task.id !== view.id || task.state !== "waiting" || task.phase !== "model" || !proposal ||
      !exactAgent || proposal.binding || proposal.warning || proposal.account !== account ||
      proposal.model !== model || proposal.prompt !== prompt || !safeSequence(proposal.seq)) {
    throw Error("The server preview did not match the draft and model. Nothing was sent.");
  }
  return {runId:view.id,taskId:task.id,seq:proposal.seq,prompt,scope};
}

async function readDeltas(response: Response, onDelta: (delta: string) => void,
    onTool: (call: Observation) => void, maxTurns: number): Promise<ChatView> {
  if (!response.body) throw Error("The server did not return a stream.");
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", {fatal:true});
  let line = "";
  let bytes = 0;
  let tools = 0;
  let final: ChatView | undefined;
  try {
    while (true) {
      const {done,value} = await reader.read();
      if (done) {
        if (final && !line && !decoder.decode()) return final;
        throw Error("The reply stream ended without a complete recorded result.");
      }
      if (final) throw Error("Unexpected data after the recorded reply.");
      const chunk = decoder.decode(value,{stream:true});
      let start = 0;
      while (start < chunk.length) {
        const end = chunk.indexOf("\n",start);
        line += chunk.slice(start,end === -1 ? undefined : end);
        if (line.length > 256 * 1024) throw Error("A stream record exceeded the expected size.");
        if (end === -1) break;
        const record = JSON.parse(line) as {delta?: unknown; tool?: Observation; error?: unknown; view?: ChatView};
        line = "";
        start = end + 1;
        if (typeof record.error === "string") throw Error(record.error || "The stream reported an error.");
        if (record.view && record.delta === undefined && record.tool === undefined) {
          if (start !== chunk.length) throw Error("Unexpected data after the recorded reply.");
          final = record.view;
          continue;
        }
        if (record.tool !== undefined) {
          if (record.view || record.delta !== undefined || ++tools >= maxTurns || !validObservation(record.tool)) {
            throw Error("The server returned an invalid tool record.");
          }
          bytes = 0;
          onTool(record.tool);
          continue;
        }
        if (record.view || typeof record.delta !== "string") throw Error("The server returned an invalid stream record.");
        bytes += promptBytes(record.delta);
        if (bytes > promptLimit) throw Error("The provisional reply exceeded the expected size.");
        if (record.delta) onDelta(record.delta);
      }
    }
  } catch (error) {
    void reader.cancel().catch(() => {});
    throw error;
  } finally {
    reader.releaseLock();
  }
}

export async function sendPreview(preview: ChatPreview, destination: Destination, onDelta: (delta: string) => void,
    onTool: (call: Observation) => void) {
  const {runId,taskId,seq,scope} = preview;
  const response = await post(`runs/${runId}/model?summary=1&stream=1`, {
    commandId:crypto.randomUUID(),taskId,seq,binding:destination.binding,maxTurns:scope?.maxTurns,workspace:scope?.workspace,
  });
  if (!response.ok) throw responseError(response,"Model authorization");
  const type = response.headers.get("content-type")?.split(";",1)[0].trim().toLowerCase();
  let view: ChatView;
  if (type === "application/x-ndjson") view = await readDeltas(response,onDelta,onTool,scope?.maxTurns ?? 1);
  else if (type === "application/json") view = await response.json() as ChatView;
  else throw Error("The server returned an unexpected reply format.");
  return readResult(view,preview,destination);
}

function readResult(view: ChatView, preview: ChatPreview, destination: Destination): ChatResult {
  const task = chatTask(view,preview.runId,preview.taskId);
  if (!task) throw Error("The recorded run did not match the authorized execution.");
  if (task.phase === "find") {
    const pending = pendingFind(task,preview,destination);
    if (!pending) throw Error("The pending review did not match the authorized execution.");
    return pending;
  }
  const calls = toolHistory(task.toolCalls);
  if (calls.length >= (preview.scope?.maxTurns ?? 1)) throw Error("The tool history exceeded the authorized budget.");
  if (view.status === "completed" && task.state === "completed" && typeof task.output === "string" && task.output.trim() && !task.outputKind) {
    return {state:"completed",answer:task.output,calls};
  }
  return {state:"stopped",warning:task.model?.warning || "The execution did not record a complete reply.",calls};
}

// Credentials rejected before a decision was submitted.
export class FindLoginError extends Error {}
export class FindReviewExpired extends Error {}

const validFindToken = (token: unknown): token is string => typeof token === "string" && /^[a-f0-9]{64}$/.test(token);

function findPost(path: string, preview: ChatPreview, find: BoundFind, action: object, code: string, signal: AbortSignal) {
  const {runId,taskId} = preview;
  return fetch(`/api/ui/find${path}`, {
    method:"POST",mode:"same-origin",credentials:"omit",redirect:"error",cache:"no-store",signal,
    headers:{"Content-Type":"application/json",Authorization:`Bearer ${code}`},
    body:JSON.stringify({runId,taskId,seq:find.seq,...action}),
  });
}

function checkFindLogin(response: Response) {
  if (response.status === 401) throw new FindLoginError("Enter the correct server login code.");
}

function checkFindReview(response: Response) {
  if (response.status === 409) throw new FindReviewExpired("This file review is no longer current. Search again for fresh results, or inspect the run.");
  if (response.status === 403) throw new FindReviewExpired("File sharing is no longer available for this run. Check the model access or inspect the run.");
}

async function requestFindReview(preview: ChatPreview, find: BoundFind, action: {scope: FindScope} | {token: string},
    code: string, signal: AbortSignal) {
  const response = await findPost("/review",preview,find,action,code,signal);
  checkFindLogin(response);
  checkFindReview(response);
  if (response.status === 429) throw Error("A local search is already running. Wait for it to finish before trying again.");
  if (!response.ok) throw responseError(response,"Local file review");
  return response.json();
}

export async function scanFind(preview: ChatPreview, find: BoundFind, scope: FindScope, code: string, signal: AbortSignal): Promise<FindScan> {
  const result = await requestFindReview(preview,find,{scope},code,signal) as Partial<FindScan> | null;
  if (!result || typeof result.text !== "string" || !result.text || !validFindToken(result.ticket) ||
      (result.mode !== "ask" && result.mode !== "selected") || !Array.isArray(result.files) || result.files.length > 20 ||
      !result.files.every(file => file && typeof file.path === "string" && file.path.startsWith("/") && validFindToken(file.token))) {
    throw Error("The server did not return a valid private search result.");
  }
  return result as FindScan;
}

export async function previewFind(preview: ChatPreview, find: BoundFind, token: string, code: string, signal: AbortSignal): Promise<FindSnapshot> {
  const snapshot = await requestFindReview(preview,find,{token},code,signal) as Partial<FindSnapshot> | null;
  if (!snapshot || typeof snapshot.result !== "string" || !snapshot.result || promptBytes(snapshot.result) > 8192 ||
      !validFindToken(snapshot.token)) {
    throw Error("The server did not return a valid text preview.");
  }
  return snapshot as FindSnapshot;
}

export async function decideFind(preview: ChatPreview, destination: Destination, find: BoundFind,
    decision: FindDecision, code: string, signal: AbortSignal) {
  const {seq} = find;
  const {scope} = decision;
  const response = await findPost("?summary=1",preview,find,{commandId:crypto.randomUUID(),...decision},code,signal);
  checkFindLogin(response);
  if (decision.token) checkFindReview(response);
  if (!response.ok) throw responseError(response,"Local search decision");
  const {text,view} = await response.json() as {text: string; view: ChatView};
  if (typeof text !== "string" || (scope === "reject" && text)) throw Error("The search decision returned an invalid reply.");
  const result = readResult(view,preview,destination);
  if (result.state === "find" && (result.find.seq <= seq || result.find.turn <= find.turn)) {
    throw Error("The next review was not recorded after this decision.");
  }
  return {text,result};
}
