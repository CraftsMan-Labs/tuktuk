import { FindLoginError, FindReviewExpired, promptBytes, type FindDecision, type FindFile, type FindRequest, type FindScan,
  type FindScope, type FindSnapshot } from "./chat-api.js";
import { el, evidenceField, literalCode, modelPrompt } from "./presentation.js";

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

function findPath({kind,name}: FindRequest, scope: FindScope, code: string, signal: AbortSignal) {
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
  suspendReview(): void;
  updateAccess(): void;
  dispose(): void;
  leavePage(): void;
}

interface FindView {
  viewport: HTMLElement;
  context: Element;
  mayMoveFocus(): boolean;
  focusComposer(): void;
}

interface ModelAccess {
  sharing?: "ask" | "selected";
  endpoint?: string;
  check: "available" | "needed" | "checking";
  issue?: string;
}

interface BoundReview {
  account: string;
  model: string;
  access(): ModelAccess;
  refreshAccess(): Promise<void>;
  scan(scope: FindScope, code: string, signal: AbortSignal): Promise<FindScan>;
  preview(token: string, code: string, signal: AbortSignal): Promise<FindSnapshot>;
  turn: number;
  callId: string;
  maxTurns: number;
  submit(decision: FindDecision, code: string, signal: AbortSignal): Promise<{
    text: string;
    shared: boolean;
    advance(follow: boolean, focus: boolean): void;
  }>;
  uncertain(): void;
}

type FindAction = FindDecision | {scope: "scan"; location: FindScope} | {scope: "preview"; file: FindFile};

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
  evidenceField(evidence,"Exact name",literalCode(request.name));
  const endpoint = el("code");
  if (bound) {
    evidenceField(evidence,"Account",literalCode(bound.account));
    evidenceField(evidence,"Model",literalCode(bound.model));
    evidenceField(evidence,"Destination",endpoint,true);
    evidenceField(evidence,"Call ID",literalCode(bound.callId));
    evidenceField(evidence,"Call budget",el("span",`${bound.turn} of ${bound.maxTurns} model calls used`));
  }
  const status = el("p","","chat-find-status");
  status.setAttribute("role","status");

  const form = el("form","","chat-find-form");
  form.autocomplete = "off";
  // Only the scope screen submits implicitly. Sharing always requires
  // activating its explicitly labeled button, even with a code filled.
  form.onsubmit = event => {
    event.preventDefault();
    if (!running) scopeAction?.click();
  };
  const fields = el("div","","chat-find-fields");
  const scopes = el("fieldset","","chat-find-scope");
  scopes.append(el("legend","Where to search?"));
  function radio(scope: FindScope, label: string) {
    const input = el("input");
    input.type = "radio";
    input.name = "scope";
    input.value = scope;
    const option = el("label");
    option.append(input,label);
    scopes.append(option);
    return input;
  }
  const home = radio("home","Home");
  const machine = radio("machine","Machine");
  const policy = el("p","Read-only; respects permissions and skips symlinks. Home searches the server user’s home. Machine starts at / and excludes /proc, /sys, /dev, and /run.","chat-find-policy");
  const hint = el("p","","chat-find-policy");
  const password = el("label","Server login code","chat-find-login");
  const code = el("input","","chat-find-code");
  code.type = "password";
  code.autocomplete = "off";
  code.spellcheck = false;
  code.required = true;
  password.append(code);
  const error = el("p","","chat-find-error");
  error.setAttribute("role","alert");
  const actions = el("div","","chat-find-actions");
  form.append(fields,error,actions);
  article.append(title,evidence,status,form);

  let access: ModelAccess | undefined;
  let running: {controller: AbortController; decision: boolean; stop?: HTMLButtonElement} | undefined;
  let location: FindScope | undefined;
  let scan: FindScan | undefined;
  let picked: FindFile | undefined;
  let snapshot: FindSnapshot | undefined;
  let result: HTMLPreElement | undefined;
  let refresh: HTMLButtonElement | undefined;
  let scopeAction: HTMLButtonElement | undefined;
  const ownsFocus = () => article.contains(document.activeElement) && mayMoveFocus();
  const clearCode = () => { code.value = ""; };
  const locationLabel = () => location === "home" ? "Home" : "Machine";

  function button(action: string, label: string, run: () => void, classes = "") {
    const control = el("button",label,classes);
    control.type = "button";
    control.dataset.findAction = action;
    control.onclick = run;
    return control;
  }

  function showResults(text: string, bounded = false) {
    result?.remove();
    result = el("pre",displayPath(text),"chat-find-text");
    result.setAttribute("aria-label","Private local search results");
    if (bounded) {
      result.classList.add("chat-find-results");
      result.tabIndex = 0;
    }
    form.before(result);
  }

  function updateAccess() {
    access = bound?.access();
    if (access?.endpoint) endpoint.textContent = displayPath(access.endpoint);
    else if (!endpoint.textContent) endpoint.textContent = "See the original model authorization";
    if (refresh) {
      refresh.hidden = access?.check === "available";
      refresh.disabled = access?.check === "checking";
      refresh.textContent = refresh.disabled ? "Checking model access…" : "Check model access for sharing";
    }
    if (scopeAction) {
      scopeAction.textContent = access?.sharing ? "Search privately" : "Approve search";
      scopeAction.disabled = access?.check === "checking";
      hint.textContent = bound
        ? access?.sharing ? "Searching shows results only here. Use the code from tuktuk web for each decision."
        : "Only a status goes back to the model. Results stay in this tab. Approving or declining can continue the run within its original budget."
        : "Use the code from tuktuk web to approve this search only.";
      if (access?.issue) hint.append(` ${access.issue}`);
    }
  }

  function renderReview() {
    clearCode();
    refresh = scopeAction = undefined;
    article.dataset.findState = snapshot ? "preview" : scan ? "results" : "review";
    fields.hidden = actions.hidden = false;
    actions.replaceChildren();
    fields.replaceChildren();
    error.textContent = "";
    if (!scan) {
      status.textContent = bound ? "Review required · Nothing has been searched or shared." : "Review search · Not sent to a model or saved";
      fields.append(scopes,password,policy,hint);
      scopeAction = button("search","Approve search",() => {
        const scope = home.checked ? "home" : machine.checked ? "machine" : undefined;
        if (!scope) {
          error.textContent = "Choose Home or Machine.";
          home.focus();
        } else if (bound && access?.sharing) void submit({scope:"scan",location:scope});
        else void submit({scope});
      },"primary chat-find-approve");
      const cancel = button(bound ? "reject" : "cancel",bound ? "Decline search" : "Cancel",
        () => bound ? void submit({scope:"reject"}) : cancelFind(true),"chat-find-cancel");
      actions.append(cancel,scopeAction);
      if (bound && request.kind !== "folder") {
        refresh = button("catalog","Check model access for sharing",async () => {
          if (running) return;
          const focus = ownsFocus();
          clearCode();
          await bound.refreshAccess();
          if (focus && scopeAction && !running && mayMoveFocus() &&
              (document.activeElement === document.body || document.activeElement === refresh)) scopeAction.focus();
        });
        actions.prepend(refresh);
      }
      updateAccess();
      return;
    }

    const sharingWarning = el("p",scan.mode === "ask"
      ? "Approving shares only the tool result below with the account and model above, not the path or other matches. The text will be saved in the run journal. Policy may block sending."
      : "Sharing sends a bounded excerpt of the selected file to the account and model above, not its path or other matches. The text will be saved in the run journal. Policy may block sending.","chat-find-warning");
    const nextCode = el("p","Enter the server login code again for your next action.","chat-find-policy");
    if (snapshot && picked) {
      status.textContent = "Review exact text · Nothing has been shared yet.";
      const preview = el("section","","chat-find-preview");
      preview.append(el("h4","Exact tool result"),literalCode(picked.path),sharingWarning,
        modelPrompt(snapshot.result,"Exact tool result to share"));
      fields.append(preview);
      actions.append(button("back","Choose another file",() => {
        snapshot = picked = undefined;
        renderReview();
        title.focus({preventScroll:true});
        reveal(result);
      }));
    } else {
      status.textContent = `Private search results · ${locationLabel()} · Nothing has been shared.`;
      if (scan.files.length) {
        const files = el("fieldset","","chat-find-files");
        files.append(el("legend","Choose an exact file"));
        for (const file of scan.files) {
          const label = el("label");
          const choice = el("input");
          choice.type = "radio";
          choice.name = "file";
          choice.dataset.findFile = "";
          choice.checked = picked === file;
          choice.onchange = () => { picked = file; error.textContent = ""; };
          label.append(choice,literalCode(file.path));
          files.append(label);
        }
        fields.append(files,scan.mode === "selected" ? sharingWarning :
          el("p","Preview one file to see exactly what could be shared. Previewing does not send it.","chat-find-policy"));
      } else {
        fields.append(el("p","No eligible files to share. You can finish the search privately.","chat-find-policy"));
      }
    }
    actions.append(button("restart","Start over",() => restartReview(true)));
    actions.append(button("private","Keep private",() => {
      if (scan) void submit({scope:"private",token:scan.ticket});
    }));
    if (scan.files.length) {
      const previewing = scan.mode === "ask" && !snapshot;
      actions.append(button(previewing ? "preview" : "share",previewing ? "Preview selected file"
        : snapshot ? "Share this text" : "Share selected file",() => {
          if (!picked || !scan) {
            error.textContent = "Choose one exact file.";
            fields.querySelector<HTMLInputElement>("[data-find-file]")?.focus();
            return;
          }
          if (snapshot) void submit({scope:"share",token:snapshot.token},picked);
          else if (scan.mode === "ask") void submit({scope:"preview",file:picked});
          else void submit({scope:"share",token:picked.token},picked);
        },previewing ? "primary" : "chat-find-disclose"));
    }
    fields.append(nextCode,password);
  }

  function abort() {
    const submission = running;
    running = undefined;
    submission?.stop?.remove();
    submission?.controller.abort();
    clearCode();
  }

  function reveal(output?: HTMLElement) {
    const frame = viewport.getBoundingClientRect();
    const top = frame.top + 12, bottom = frame.bottom - 12;
    const height = bottom - top;
    const card = article.getBoundingClientRect();
    const contextTop = context.getBoundingClientRect().top;
    if (output && card.bottom - contextTop > height) {
      const box = output.getBoundingClientRect();
      const start = Math.max(contextTop,box.top + Math.min(box.height,height/3) - height);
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

  function clearReview() {
    abort();
    scan = picked = snapshot = undefined;
    result?.remove();
    result = undefined;
  }

  function closeForm() {
    fields.replaceChildren();
    actions.replaceChildren();
    scopeAction = refresh = undefined;
    form.remove();
  }

  function restartReview(restoreFocus: boolean) {
    const focused = restoreFocus && ownsFocus();
    clearReview();
    home.checked = machine.checked = false;
    fields.hidden = actions.hidden = false;
    renderReview();
    if (focused) {
      title.focus({preventScroll:true});
      reveal();
    }
  }

  function cancelFind(restoreFocus: boolean) {
    const focused = restoreFocus && ownsFocus();
    clearReview();
    closeForm();
    article.dataset.findState = "canceled";
    status.textContent = "Local search canceled";
    if (focused) focusComposer();
  }

  function unconfirmed() {
    clearReview();
    closeForm();
    article.dataset.findState = "error";
    status.textContent = "Decision not confirmed · Inspect the run before taking further action.";
    bound?.uncertain();
  }

  form.addEventListener("focusout",event => {
    if (event.relatedTarget && !form.contains(event.relatedTarget as Node)) clearCode();
  });

  async function submit(action: FindAction, selected?: FindFile) {
    if (!form.isConnected || running || !code.reportValidity()) return;
    const {scope} = action;
    if (scope === "scan") location = action.location;
    else if (scope === "home" || scope === "machine") location = scope;
    const canCancel = !bound || scope === "scan" || scope === "preview";
    const focused = ownsFocus();
    const stop = canCancel ? button("cancel-pending","Cancel",() => {
      if (bound) restartReview(true);
      else cancelFind(true);
    },"chat-find-cancel") : undefined;
    const submission = running = {controller:new AbortController(),decision:!canCancel,stop};
    const {signal} = submission.controller;
    const bearer = code.value;
    clearCode();
    article.dataset.findState = "searching";
    status.textContent = scope === "preview" ? "Preparing exact text preview…"
      : scope === "scan" || scope === "home" || scope === "machine" ? `Searching · ${locationLabel()}` : "Recording your decision…";
    error.textContent = "";
    fields.hidden = actions.hidden = true;
    if (stop) actions.after(stop);
    if (focused) (stop ?? title).focus({preventScroll:true});
    reveal();
    const scrollTop = viewport.scrollTop, height = viewport.clientHeight;
    try {
      if (scope === "scan") {
        const scanned = await bound!.scan(action.location,bearer,signal);
        if (running !== submission) return;
        scan = scanned;
      } else if (scope === "preview") {
        const preview = await bound!.preview(action.file.token,bearer,signal);
        if (running !== submission) return;
        snapshot = preview;
      } else {
        const resolution = bound && await bound.submit(action,bearer,signal);
        const found = resolution ? resolution.text : await findPath(request,scope as FindScope,bearer,signal);
        if (running !== submission) return;
        const follow = followsSearch(scrollTop,height);
        const focus = ownsFocus();
        running = undefined;
        if (found) showResults(found);
        scan = picked = snapshot = undefined;
        closeForm();
        article.dataset.findState = scope === "reject" ? "declined" : "completed";
        if (resolution?.shared && selected) {
          badge.textContent = "Text shared";
          status.textContent = "File text shared · Match paths remain in this tab.";
          evidenceField(evidence,"Shared file (path stays local)",literalCode(selected.path),true);
        } else if (scope === "share") {
          status.textContent = "File sharing was not recorded · Inspect the execution.";
        } else {
          status.textContent = scope === "reject" ? "Local search declined" :
            result ? `Local search results · ${locationLabel()}${bound ? " · Kept private" : ""}` : "No private results returned";
        }
        if (follow) reveal(result);
        if (resolution) resolution.advance(follow,follow && focus);
        else if (follow && focus) focusComposer();
        return;
      }
      const follow = followsSearch(scrollTop,height);
      const focus = ownsFocus();
      running = undefined;
      if (scope === "scan" && scan) showResults(scan.text,true);
      renderReview();
      if (follow && focus) title.focus({preventScroll:true});
      if (follow) reveal(snapshot ? form.querySelector<HTMLElement>(".chat-find-preview") ?? undefined : result);
    } catch (failure) {
      if (running !== submission) return;
      const follow = followsSearch(scrollTop,height);
      const focus = ownsFocus();
      running = undefined;
      if (failure instanceof FindReviewExpired) restartReview(false);
      else if (submission.decision && !(failure instanceof FindLoginError)) {
        unconfirmed();
        if (follow) reveal();
        return;
      } else {
        article.dataset.findState = snapshot ? "preview" : scan ? "results" : "review";
        status.textContent = bound ? "Still awaiting your decision." : `Search failed · ${locationLabel()}`;
      }
      error.textContent = failure instanceof Error ? failure.message : "Local search failed.";
      if (follow && focus) {
        fields.hidden = false;
        code.focus();
      }
      if (follow && !focus) reveal();
    } finally {
      stop?.remove();
      if (!running) fields.hidden = actions.hidden = false;
    }
  }

  article.onkeydown = event => {
    if (event.key !== "Escape" || event.isComposing || !form.isConnected || running?.decision) return;
    event.preventDefault();
    event.stopPropagation();
    if (!bound) cancelFind(true);
    else if (scan || running) restartReview(true);
    else clearCode();
  };
  renderReview();

  function suspendReview() {
    clearCode();
    if (bound && !running?.decision && form.isConnected && (scan || running)) restartReview(false);
  }

  return {
    article,
    focus: () => title.focus({preventScroll:true}),
    reveal: () => reveal(snapshot ? form.querySelector<HTMLElement>(".chat-find-preview") ?? undefined : result),
    clearCode,
    suspendReview,
    updateAccess,
    dispose() { clearReview(); closeForm(); },
    leavePage() {
      if (running?.decision) unconfirmed();
      else if (bound) suspendReview();
      else if (running) cancelFind(false);
      else clearCode();
    },
  };
}
