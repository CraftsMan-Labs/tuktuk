import { request, safeSequence, type ModelAccount, type Summary, type Task } from "./state.js";

export interface Destination { account: string; model: string; binding: string }
export interface SessionItem { id: string; created: string; account: string; model: string; title: string; turns: number }
interface SessionPage { items: SessionItem[]; more: boolean }
export interface Session extends Destination { id: string; messages: string[] }
interface ChatView extends Summary { tasks: Task[] }
export interface ChatPreview { runId: string; taskId: string; seq: number; prompt: string }

export const sessionPageSize = 30;
export const promptLimit = 16 * 1024;
const encoder = new TextEncoder();
export const promptBytes = (prompt: string) => encoder.encode(prompt).length;
const validRun = (id: unknown): id is string => typeof id === "string" && /^[a-zA-Z0-9_-]{1,64}$/.test(id);
export const validBinding = (binding: string) => /^[a-f0-9]{64}$/.test(binding);
export const sameDestination = (left: Destination, right: Destination) =>
  left.account === right.account && left.model === right.model && left.binding === right.binding;
export const allowedDestination = (account: ModelAccount, destination: Destination) =>
  account.status === "ready" && account.account === destination.account && account.binding === destination.binding &&
  validBinding(account.binding) && account.models.includes(destination.model);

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

export async function pinPreview(destination: Destination, prompt: string) {
  const {account,model} = destination;
  const response = await post("sessions?summary=1", {commandId:crypto.randomUUID(),account,model,prompt}, {"X-TukTuk-Chat":"1"});
  if (!response.ok) throw responseError(response,"Conversation preview");
  const view = await response.json() as ChatView;
  const task = view.tasks?.[0];
  const proposal = task?.model;
  if (!validRun(view.id) || view.planId !== "chat" || view.tasks?.length !== 1 || !task ||
      task.id !== view.id || task.state !== "waiting" || task.phase !== "model" || !proposal ||
      proposal.agent || proposal.binding || proposal.warning || proposal.account !== account ||
      proposal.model !== model || proposal.prompt !== prompt || !safeSequence(proposal.seq)) {
    throw Error("The server preview did not match the draft and model. Nothing was sent.");
  }
  return {runId:view.id,taskId:task.id,seq:proposal.seq,prompt};
}

async function readDeltas(response: Response, onDelta: (delta: string) => void): Promise<ChatView> {
  if (!response.body) throw Error("The server did not return a stream.");
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", {fatal:true});
  let line = "";
  let bytes = 0;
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
        const record = JSON.parse(line) as {delta?: unknown; error?: unknown; view?: ChatView};
        line = "";
        start = end + 1;
        if (typeof record.error === "string") throw Error(record.error || "The stream reported an error.");
        if (record.view && record.delta === undefined) {
          if (start !== chunk.length) throw Error("Unexpected data after the recorded reply.");
          final = record.view;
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

export async function sendPreview(preview: ChatPreview, binding: string, onDelta: (delta: string) => void) {
  const {runId,taskId,seq} = preview;
  const response = await post(`runs/${runId}/model?summary=1&stream=1`, {commandId:crypto.randomUUID(),taskId,seq,binding});
  if (!response.ok) throw responseError(response,"Model authorization");
  const type = response.headers.get("content-type")?.split(";",1)[0].trim().toLowerCase();
  let view: ChatView;
  if (type === "application/x-ndjson") view = await readDeltas(response,onDelta);
  else if (type === "application/json") view = await response.json() as ChatView;
  else throw Error("The server returned an unexpected reply format.");
  const task = view.tasks?.[0];
  if (view.id !== runId || view.planId !== "chat" || view.tasks?.length !== 1 || task?.id !== taskId) {
    throw Error("The recorded run did not match the authorized execution.");
  }
  if (view.status !== "completed" || task.state !== "completed" || typeof task.output !== "string" || !task.output.trim() || task.outputKind) {
    throw Error(task.model?.warning || "The execution did not record a complete reply.");
  }
  return task.output;
}
