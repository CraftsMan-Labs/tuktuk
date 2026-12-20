import { FindLoginError, promptBytes, type FindDecision, type FindRequest } from "./chat-api.js";
import { el, evidenceField } from "./presentation.js";

type Scope = "home" | "machine";

const namePattern = /^(?:"(.+)"|([^"\s]+))$/u;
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
  return name ? {kind: mode ? mode[1] as FindRequest["kind"] : "any",name} : "invalid";
}

async function findResponse(response: Response) {
  switch (response.status) {
    case 200: {
      const result = await response.json().catch(() => undefined);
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

// The response uses line breaks as separators; any controls inside a path are
// quoted by the server. Keep the display literal even if the response is malformed.
const pathControls = /(?!\n)[\p{Cc}\p{Cf}\p{Cs}\u2028\u2029]/gu;
const displayPath = (text: string) => text.replace(pathControls,char => {
  const hex = char.codePointAt(0)!.toString(16);
  return hex.length > 4 ? `\\u{${hex}}` : `\\u${hex.padStart(4,"0")}`;
});

export interface FindTurn {
  article: HTMLElement;
  focus(): void;
  reveal(): void;
  clearCode(): void;
  dispose(): void;
  leavePage(): void;
}

interface FindView {
  viewport: HTMLElement;
  context: Element;
  mayMoveFocus(): boolean;
  focusComposer(): void;
}

interface BoundReview {
  destination: string;
  turn: number;
  callId: string;
  maxTurns: number;
  submit(scope: FindDecision, code: string, signal: AbortSignal): Promise<{
    text: string;
    advance(follow: boolean, focus: boolean): void;
  }>;
  uncertain(): void;
}

export function createFindTurn(request: FindRequest, {viewport,context,mayMoveFocus,focusComposer}: FindView, bound?: BoundReview): FindTurn {
  const article = el("article","","chat-message chat-find");
  if (bound) {
    article.dataset.findBound = "";
    article.dataset.callId = bound.callId;
  }
  const title = el("h3",bound ? "Tool · Local search" : "Local search");
  title.tabIndex = -1;
  const badge = el("span","Local only","chat-find-badge");
  badge.setAttribute("aria-hidden","true");
  title.append(badge);
  const evidence = el("dl","","model-evidence chat-find-evidence");
  evidenceField(evidence,"Kind",el("span",request.kind === "any" ? "File or folder" : request.kind === "folder" ? "Folder" : "File"));
  evidenceField(evidence,"Exact name",el("code",displayPath(request.name)));
  if (bound) {
    evidenceField(evidence,"Model",el("code",displayPath(bound.destination)));
    evidenceField(evidence,"Call ID",el("code",bound.callId));
    evidenceField(evidence,"Call budget",el("span",`${bound.turn} of ${bound.maxTurns} model calls used`));
  }
  const status = el("p",bound
    ? "Review required · Only a status goes back to the model. Paths are shown here and are not saved."
    : "Review search · Not sent to a model or saved","chat-find-status");
  status.setAttribute("role","status");

  const form = el("form","","chat-find-form");
  form.autocomplete = "off";
  const fields = el("div","","chat-find-fields");
  const scopes = el("fieldset","","chat-find-scope");
  scopes.append(el("legend","Where to search?"));
  function radio(scope: Scope, label: string) {
    const input = el("input");
    input.type = "radio";
    input.name = "scope";
    input.value = scope;
    input.required = true;
    const option = el("label");
    option.append(input,label);
    scopes.append(option);
    return input;
  }
  const home = radio("home","Home");
  const machine = radio("machine","Machine");
  const policy = el("p","Read-only; respects permissions and skips symlinks. Home searches the server user’s home. Machine starts at / and excludes /proc, /sys, /dev, and /run.","chat-find-policy");
  const password = el("label","Server login code","chat-find-login");
  const code = el("input","","chat-find-code");
  code.type = "password";
  code.autocomplete = "off";
  code.spellcheck = false;
  code.required = true;
  password.append(code);
  fields.append(scopes,password,policy,el("p",bound
    ? "Approve or decline with the code from tuktuk web. Either decision may continue the model within the original budget."
    : "Use the code from tuktuk web to approve this search only.","chat-find-policy"));
  const error = el("p","","chat-find-error");
  error.setAttribute("role","alert");
  const actions = el("div","","chat-find-actions");
  const cancel = el("button",bound ? "Decline search" : "Cancel","chat-find-cancel");
  cancel.type = "button";
  const approve = el("button","Approve search","primary chat-find-approve");
  approve.type = "submit";
  actions.append(cancel,approve);
  form.append(fields,error,actions);
  article.append(title,evidence,status,form);
  article.dataset.findState = "review";

  let running: AbortController | undefined;
  const ownsFocus = () => article.contains(document.activeElement) && mayMoveFocus();
  const clearCode = () => { code.value = ""; };
  function takeCode() {
    const bearer = code.value;
    clearCode();
    return bearer;
  }
  function abort() {
    const submission = running;
    running = undefined;
    submission?.abort();
    clearCode();
  }

  function reveal(result?: HTMLPreElement) {
    const frame = viewport.getBoundingClientRect();
    const top = frame.top + 12, bottom = frame.bottom - 12;
    const height = bottom - top;
    const card = article.getBoundingClientRect();
    const contextTop = context.getBoundingClientRect().top;
    if (result && card.bottom - contextTop > height) {
      // Keep as much of the request as fits above the first results.
      const output = result.getBoundingClientRect();
      const start = Math.max(contextTop,output.top + Math.min(output.height,height/3) - height);
      viewport.scrollTop += start - top;
    } else if (card.height > height || card.bottom > bottom) {
      viewport.scrollTop += card.bottom - bottom;
    } else {
      const start = card.bottom - contextTop <= height ? contextTop : card.top;
      if (start < top) viewport.scrollTop += start - top;
    }
  }

  function followsSearch(scrollTop: number, height: number) {
    if (!mayMoveFocus() || (viewport.clientHeight === height && Math.abs(viewport.scrollTop - scrollTop) > 2)) return false;
    const card = article.getBoundingClientRect();
    const frame = viewport.getBoundingClientRect();
    return card.top < frame.bottom && card.bottom > frame.top;
  }

  function cancelFind(restoreFocus: boolean) {
    const focused = restoreFocus && ownsFocus();
    abort();
    form.remove();
    article.dataset.findState = "canceled";
    status.textContent = "Local search canceled";
    if (focused) focusComposer();
  }

  form.addEventListener("focusout",event => {
    if (event.relatedTarget && !form.contains(event.relatedTarget as Node)) clearCode();
  });
  async function submit(scope: FindDecision) {
    if (running || !code.reportValidity()) return;
    const focused = ownsFocus();
    const submission = running = new AbortController();
    const location = scope === "home" ? "Home" : "Machine";
    article.dataset.findState = "searching";
    status.textContent = scope === "reject" ? "Recording your decision…" : `Searching · ${location}`;
    error.textContent = "";
    const bearer = takeCode();
    fields.hidden = approve.hidden = true;
    cancel.hidden = Boolean(bound);
    if (!bound) cancel.textContent = "Cancel search";
    if (focused) (bound ? title : cancel).focus({preventScroll:true});
    reveal();
    const scrollTop = viewport.scrollTop, height = viewport.clientHeight;
    try {
      const decision = bound && await bound.submit(scope,bearer,submission.signal);
      const found = decision ? decision.text : await findPath(request,scope as Scope,bearer,submission.signal);
      if (running !== submission) return;
      running = undefined;
      const follow = followsSearch(scrollTop,height);
      const focused = ownsFocus();
      form.remove();
      article.dataset.findState = scope === "reject" ? "declined" : "completed";
      status.textContent = scope === "reject" ? "Local search declined"
        : found ? `Local search results · ${location}` : "No private results returned";
      const result = found ? el("pre",displayPath(found),"chat-find-text") : undefined;
      if (result) article.append(result);
      if (follow) reveal(result);
      if (decision) decision.advance(follow,follow && focused);
      else if (follow && focused) focusComposer();
    } catch (failure) {
      if (running !== submission) return;
      running = undefined;
      const follow = followsSearch(scrollTop,height);
      article.dataset.findState = "error";
      if (bound && !(failure instanceof FindLoginError)) {
        form.remove();
        status.textContent = "Decision not confirmed · Inspect the run before taking further action.";
        bound.uncertain();
        if (follow) reveal();
        return;
      }
      status.textContent = bound ? "Local search still awaiting review" : `Search failed · ${location}`;
      error.textContent = failure instanceof Error ? failure.message : "Local search failed.";
      fields.hidden = approve.hidden = cancel.hidden = false;
      if (!bound) {
        cancel.textContent = "Cancel";
        approve.textContent = "Retry search";
      }
      if (follow) {
        if (ownsFocus()) code.focus({preventScroll:true});
        reveal();
      }
    }
  }
  form.onsubmit = event => {
    event.preventDefault();
    if (home.checked || machine.checked) void submit(home.checked ? "home" : "machine");
  };
  cancel.onclick = () => {
    if (bound) void submit("reject");
    else cancelFind(true);
  };
  article.onkeydown = event => {
    if (event.key === "Escape" && !event.isComposing && form.isConnected) {
      event.preventDefault();
      event.stopPropagation();
      if (bound) clearCode();
      else cancelFind(true);
    }
  };

  return {
    article,
    focus: () => title.focus({preventScroll:true}),
    reveal,
    clearCode,
    dispose: abort,
    leavePage() {
      if (bound && running) {
        abort();
        form.remove();
        article.dataset.findState = "error";
        status.textContent = "Decision not confirmed · Inspect the run before taking further action.";
        bound.uncertain();
      } else if (running) cancelFind(false);
      else clearCode();
    },
  };
}
