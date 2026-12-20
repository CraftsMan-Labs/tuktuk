import { promptBytes } from "./chat-api.js";
import { readableText } from "./chat-text.js";

type Kind = "folder" | "file" | "any";
type Scope = "home" | "machine";
type FindRequest = {kind: Kind; name: string};

const namePattern = /^(?:"(.+)"|([^"\s]+))$/u;
const englishPattern = /^(find|fund)\s+(?:(?:the|a|an)\s+)?(folder|file)\s+(?:(called|named)\s+)?("[^"]+"|[^"\s]+)(?:\s+(?:in|on)\s+(?:(?:this|the|my)\s+)?(?:machine|computer|home(?:\s+(?:directory|folder))?))?$/iu;
const kindPattern = /^(folder|file|any)(?:\s+|$)/u;
const lineBreak = /[\r\n]/u;

function literalName(text: string) {
  const match = namePattern.exec(text);
  const name = match?.[1] ?? match?.[2];
  if (!name || name !== name.trim() || name === "." || name === ".." || name.includes("/") ||
      /[^\p{L}\p{M}\p{N}\p{P}\p{S} ]/u.test(name) || promptBytes(name) > 255) return;
  return name;
}

// A recognized but invalid shortcut must never fall through to a model request.
export function findCommand(value: string): FindRequest | "invalid" | undefined {
  const command = /^\/find(?=\s|$)/u.exec(value.trimStart());
  if (!command) return;
  if (lineBreak.test(value)) return "invalid";
  const args = command.input.slice(command[0].length).trim();
  const mode = kindPattern.exec(args);
  const name = literalName(mode ? args.slice(mode[0].length) : args);
  return name ? {kind: mode ? mode[1] as Kind : "any",name} : "invalid";
}

export function findDraft(value: string): FindRequest | "invalid" | undefined {
  const command = findCommand(value);
  if (command || lineBreak.test(value)) return command;
  const match = englishPattern.exec(value.trim().replace(/\?$/u,""));
  if (!match) return;
  const kind = match[2].toLowerCase() as "folder" | "file";
  if (kind === "file" && match[1].toLowerCase() === "fund") return;
  if (!match[3] && /^(in|on|called|named)$/iu.test(match[4])) return;
  const name = literalName(match[4]);
  if (name) return {kind,name};
}

async function findResponse(response: Response) {
  switch (response.status) {
    case 200: {
      const result = await response.json();
      if (typeof result?.text !== "string" || !result.text) throw Error("The server did not return a search result.");
      return result.text as string;
    }
    case 400:
    case 413: throw Error("The server rejected this search request.");
    case 401: throw Error("Enter the correct server login code.");
    case 403: throw Error("Search was denied. Check the server login code. Restricted and air-gapped deployments block local search.");
    case 429: throw Error("A local search is already running. Wait for it to finish before trying again.");
    case 503: throw Error("Local search is unavailable for this location or server configuration.");
    default: throw Error(`Local search failed (HTTP ${response.status}).`);
  }
}

function findPath({kind,name}: FindRequest, scope: Scope, code: string, signal: AbortSignal) {
  return fetch("/api/ui/find",{
    method:"POST",mode:"same-origin",credentials:"omit",redirect:"error",cache:"no-store",signal,
    headers:{"Content-Type":"application/json",Authorization:`Bearer ${code}`},
    body:JSON.stringify({kind,name,scope}),
  }).then(findResponse,() => { throw Error("Could not reach the server to search this machine."); });
}

export function createFindReview() {
  const get = <T extends HTMLElement = HTMLElement>(id: string) => document.getElementById(id) as T;
  const dialog = get<HTMLDialogElement>("chat-find");
  const form = get<HTMLFormElement>("chat-find-form");
  const fields = get<HTMLDivElement>("chat-find-fields");
  const kind = get("chat-find-kind");
  const name = get("chat-find-name");
  const home = get<HTMLInputElement>("chat-find-home");
  const machine = get<HTMLInputElement>("chat-find-machine");
  const code = get<HTMLInputElement>("chat-find-code");
  const error = get("chat-find-error");
  const status = get("chat-find-status");
  const result = get("chat-find-result");
  const resultTitle = get("chat-find-result-title");
  const text = get("chat-find-text");
  const approve = get<HTMLButtonElement>("chat-find-approve");
  const cancel = get<HTMLButtonElement>("chat-find-cancel");
  let review: {request: FindRequest; opener: HTMLElement; found?: () => HTMLElement} | undefined;
  let running: AbortController | undefined;

  function close(restoreFocus = true) {
    const opener = review?.opener;
    review = undefined;
    running?.abort();
    running = undefined;
    form.reset();
    code.value = text.textContent = error.textContent = status.textContent = kind.textContent = name.textContent = "";
    if (dialog.open) dialog.close();
    if (restoreFocus) opener?.focus({preventScroll:true});
  }

  function show(request: FindRequest, opener: HTMLElement, found?: () => HTMLElement) {
    if (document.querySelector("dialog[open]")) return;
    review = {request,opener,found};
    kind.textContent = request.kind === "any" ? "File or folder" : request.kind === "folder" ? "Folder" : "File";
    name.textContent = readableText(request.name);
    result.hidden = true;
    fields.hidden = fields.inert = approve.hidden = approve.disabled = false;
    cancel.textContent = "Cancel";
    dialog.showModal();
  }

  form.onsubmit = async event => {
    event.preventDefault();
    const submission = review;
    const scope = home.checked ? "home" : machine.checked ? "machine" : undefined;
    if (!submission || running || !result.hidden || !scope || !code.value) return;
    const {signal} = running = new AbortController();
    const search = findPath(submission.request,scope,code.value,signal);
    code.value = "";
    fields.inert = approve.disabled = true;
    error.textContent = "";
    status.textContent = scope === "home" ? "Searching Home…" : "Searching this machine…";
    cancel.textContent = "Cancel search";
    cancel.focus({preventScroll:true});
    try {
      const found = await search;
      if (signal.aborted || !dialog.open) return;
      text.textContent = readableText(found);
      fields.hidden = approve.hidden = true;
      result.hidden = false;
      resultTitle.textContent = scope === "home" ? "Local search results · Home" : "Local search results · Machine";
      resultTitle.focus();
      cancel.textContent = "Close";
      if (submission.found) submission.opener = submission.found();
    } catch (failure) {
      if (signal.aborted || !dialog.open) return;
      error.textContent = failure instanceof Error ? failure.message : "Local search failed.";
      cancel.textContent = "Cancel";
      fields.inert = false;
      code.focus();
    } finally {
      if (!signal.aborted) {
        running = undefined;
        fields.inert = approve.disabled = false;
        status.textContent = "";
      }
    }
  };
  cancel.onclick = () => close();
  dialog.oncancel = event => { event.preventDefault(); close(); };
  window.addEventListener("pagehide",() => close(false));
  return {show, close, get active() { return dialog.open; }};
}
