import { agentObservation, el, evidenceField, literalCode, modelPrompt } from "./presentation.js";
import type { ModelAccount, Observation, Run } from "./state.js";
import { allowedDestination, decideFind, FindReviewExpired, pinPreview, previewFind, promptBytes, promptLimit, readSession,
  readSessions, sameDestination, scanFind, sendPreview, sharedFind, validBinding, type BoundFind, type ChatPreview,
  type ChatResult, type Destination, type FindRequest, type PendingChat, type SessionItem, type ToolScope } from "./chat-api.js";
import { chatText, readableText, streamText } from "./chat-text.js";
import type { BuiltinCheckpoint } from "./builtins.js";
import { createFindTurn, findCommand, type FindTurn } from "./chat-find.js";
import { modelEndpoint } from "./providers.js";

interface Options {
  catalog: {accounts?: ModelAccount[]; busy: boolean; message: string; error: string};
  refreshCatalog: () => Promise<void>;
  showAccounts: () => void;
  modelEvidence: (account: ModelAccount, name: string) => HTMLDListElement;
  refreshRuns: () => Promise<void>;
}

const get = <T extends HTMLElement = HTMLElement>(id: string) => document.getElementById(id) as T;
const button = (id: string) => get<HTMLButtonElement>(id);
const errorText = (error: unknown, fallback: string) => readableText(error instanceof Error ? error.message : fallback);
const wording = (node: HTMLElement, value: string) => { if (node.textContent !== value) node.textContent = value; };
const workspaceCommand = (value:string) => /^\/omt(?:\s+([\s\S]*))?$/.exec(value.trim());
const titleFrom = (message: string) => {
  const title = readableText(message).replace(/\s+/g," ").trim();
  return title.length > 76 ? `${title.slice(0,75)}…` : title;
};
const dateLabel = (iso: string) => {
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? "" : date.toLocaleDateString([], {month:"short",day:"numeric",year:"numeric"});
};
const provider = {local:"Local endpoint",api:"OpenAI API key",chatgpt:"ChatGPT plan",
  custom:"Custom API · Chat Completions","custom-responses":"Custom API · Responses",anthropic:"Anthropic Messages"};

const modelCallLimit = 4;
const stagedReads: Record<string,true> = {find:true,read:true,ls:true,grep:true,read_file:true,search:true,go_diagnostics:true};
interface ToolChoice extends ToolScope { files?: string[] }

function toolChoice(account: ModelAccount, model: string): ToolChoice {
  const tools = ["calculate","text_stats"];
  if (account.localFind) tools.push("find_path");
  const grants = account.mode === "local" ? account.workspaces : undefined;
  const grant = grants && Object.hasOwn(grants,model) ? grants[model] : undefined;
  const staged = grant?.tools.filter(tool => Object.hasOwn(stagedReads,tool));
  if (grant && staged?.length) {
    tools.push(...staged);
    return {tools,maxTurns:modelCallLimit,workspace:grant.id,files:grant.files};
  }
  return {tools,maxTurns:modelCallLimit};
}

function toolEvidence(choice: ToolChoice) {
  const list = el("dl","","model-evidence chat-tool-scope");
  evidenceField(list,"Model calls",el("strong",`Up to ${choice.maxTurns}, including the final reply`));
  const tools = el("ul","","agent-tools");
  for (const tool of choice.tools) {
    const item = el("li");
    item.append(literalCode(tool));
    tools.append(item);
  }
  evidenceField(list,"Enabled tools",tools,true);
  if (choice.workspace) {
    evidenceField(list,"Read-only staged grant",literalCode(choice.workspace),true);
    const files = el("ul","","chat-grant-files");
    for (const file of choice.files ?? []) {
      const item = el("li");
      item.append(literalCode(file));
      files.append(item);
    }
    evidenceField(list,"Exact granted paths",files,true);
  }
  return list;
}

function toolRow(call: Observation) {
  const row = el("details","","chat-tool");
  row.dataset.tool = call.tool;
  if (call.callId) row.dataset.callId = call.callId;
  const label = el("summary");
  label.append(sharedFind(call) ? "Shared file text · " : "Tool · ",literalCode(call.tool));
  row.append(label,agentObservation(call));
  return row;
}

interface Pending {
  account: ModelAccount;
  destination: Destination;
  draft: string;
  preview: ChatPreview;
}

interface Progress {
  preview: ChatPreview;
  destination: Destination;
  text: string;
  pair: HTMLLIElement;
  tools: HTMLElement;
  reply: HTMLElement;
  calls: Observation[];
  bound?: { find: BoundFind; search: FindTurn };
}

export function createChat({catalog,refreshCatalog,showAccounts,modelEvidence,refreshRuns}: Options) {
  const navigation = get("chat-nav");
  const panel = get("chat-panel");
  const heading = get("chat-heading");
  const description = get("chat-description");
  const empty = get("chat-empty");
  const viewport = get("chat-viewport");
  const transcript = get("chat-messages");
  const lastExecution = get("chat-execution");
  const inspector = get("chat-inspector");
  const history = button("chat-history-toggle");
  const search = get<HTMLInputElement>("chat-search");
  const sessions = get("chat-sessions");
  const sessionStatus = get("chat-session-status");
  const more = button("chat-more");
  const fresh = button("chat-new");
  const draft = get<HTMLTextAreaElement>("chat-draft");
  const form = get<HTMLFormElement>("chat-composer");
  const reviewButton = button("chat-review-open");
  const modelButton = button("chat-model-open");
  const modelLabel = get("chat-model-label");
  const toolsButton = button("chat-tools-toggle");
  const clear = button("chat-clear");
  const guide = get("chat-guide");
  const error = get("chat-error");
  const unlock = button("chat-unlock");

  const picker = get<HTMLDialogElement>("chat-model-picker");
  const filter = get<HTMLInputElement>("chat-model-search");
  const modelRows = get("chat-model-results");
  const modelStatus = get("chat-model-status");
  const modelError = get("chat-model-error");
  const refreshModels = button("chat-model-refresh");
  const review = get<HTMLDialogElement>("chat-review");
  const reviewTitle = get("chat-review-title");
  const reviewDescription = get("chat-review-description");
  const reviewEvidence = get("chat-review-evidence");
  const reviewError = get("chat-review-error");
  const authorize = button("chat-authorize");

  let active = false;
  let listStarted = false;
  let listRequest: AbortController | undefined;
  let listTimer: number | undefined;
  let nextOffset = 0;
  let messages: string[] = [];
  let target: Destination | undefined;
  let draftSource: Destination | undefined;
  let checkpoint: string | undefined;
  let branch = false;
  let pending: Pending | undefined;
  let progress: Progress | undefined;
  let toolsOn = true;
  const unconfirmedFinds = new Map<string,number>();
  let busy: "opening" | "pinning" | "sending" | undefined;
  let mustInspect = false;
  let reviewOrigin: HTMLElement | undefined;
  let execution: {id: string; state: string} | undefined;
  const turnRuns = new Map<number,string>();
  const turnTools = new Map<number,Observation[]>();
  const localTurns: {search: FindTurn; remove: () => void}[] = [];
  const recents: Destination[] = [];

  const openHistory = (open: boolean) => {
    navigation.dataset.historyOpen = String(open);
    history.setAttribute("aria-expanded",String(open));
  };
  const scrollEnd = () => { viewport.scrollTop = viewport.scrollHeight; };
  const selectingTranscript = () => {
    const selection = document.getSelection();
    return selection && !selection.isCollapsed &&
      (viewport.contains(selection.anchorNode) || viewport.contains(selection.focusNode));
  };
  const reviewResize = new ResizeObserver(() => {
    const search = progress?.bound?.search;
    if (!active || !search || selectingTranscript() || search.article.dataset.findState === "searching" ||
        !search.article.querySelector("form")) return;
    const card = search.article.getBoundingClientRect();
    const frame = viewport.getBoundingClientRect();
    if (search.article.contains(document.activeElement) || (card.bottom > frame.top && card.top < frame.bottom)) search.reveal();
  });
  const currentAccount = () => {
    const selection = target;
    return selection && catalog.accounts?.find(account => allowedDestination(account,selection));
  };

  function inspectButton(id: string) {
    const control = el("button","Inspect execution","chat-inspect-link");
    control.type = "button";
    control.onclick = () => document.dispatchEvent(new CustomEvent<string>("tuktuk:run",{detail:id}));
    return control;
  }

  function updateComposer() {
    const account = currentAccount();
    const label = target && account?.labels && Object.hasOwn(account.labels,target.model) ? account.labels[target.model] : target?.model;
    wording(modelLabel, label ? readableText(label) : "Choose model");
    modelButton.title = target ? readableText(`${target.account} / ${target.model}`) : "Choose a model";
    const workspace = workspaceCommand(draft.value) !== null;
    const localSearch = findCommand(draft.value);
    reviewButton.disabled = Boolean(busy || (!workspace && (mustInspect || (!localSearch && (!account || !draft.value.trim())))));
    wording(reviewButton,workspace ? "Open workspace" : localSearch ? "Review local search" : "Review request");
    reviewButton.setAttribute("aria-controls",workspace ? "workspace-dialog" : localSearch ? "chat-messages" : "chat-review");
    if (localSearch) reviewButton.removeAttribute("aria-haspopup");
    else reviewButton.setAttribute("aria-haspopup","dialog");
    draft.readOnly = Boolean(busy || mustInspect);
    modelButton.disabled = Boolean(busy);
    toolsButton.disabled = !account || Boolean(busy || mustInspect);
    toolsButton.setAttribute("aria-pressed",String(Boolean(account && toolsOn)));
    wording(toolsButton,!target ? "Tools" : toolsOn ? `Tools on · up to ${modelCallLimit} model requests` : "Tools off");
    fresh.disabled = Boolean(busy);
    clear.hidden = !draft.value || Boolean(busy || mustInspect);
    form.hidden = Boolean(progress?.bound);
    if (form.hidden) reviewResize.observe(viewport);
    else reviewResize.disconnect();
    unlock.hidden = !mustInspect || Boolean(progress?.bound);
    const hint = busy === "pinning" ? "Checking the exact preview. No request has been sent to the model."
      : busy === "sending" ? "Waiting for the recorded reply. Provisional text cannot be reused."
      : busy === "opening" ? "Opening the completed conversation…"
      : progress?.bound ? "Review the local search, or inspect the run to check its status or cancel it."
      : mustInspect ? "Check the execution before deciding whether to send another request."
      : workspace ? "Enter opens Agent workspace without sending a message."
      : localSearch ? "Enter reviews a local search. No model is contacted."
      : !target ? "Choose a model to review a message, or use /find to search without one."
      : !account ? messages.length ? "Refresh the catalog. This conversation can only use its original account and model access."
      : "Refresh the catalog or choose a currently available model."
      : "Ctrl/⌘ + Enter to review · Enter adds a line · /find reviews a local search";
    wording(guide,hint);
  }

  function renderExecution() {
    const {id,state} = execution ?? {};
    lastExecution.replaceChildren();
    lastExecution.hidden = !id;
    if (id && state) lastExecution.append(el("span",state),inspectButton(id));
    inspector.replaceChildren();
    if (!target) {
      inspector.append(el("p","Choose a model to see where conversation requests will go."));
      return;
    }
    const account = currentAccount();
    if (account) inspector.append(modelEvidence(account,target.model));
    else {
      const meta = el("dl","","model-evidence");
      evidenceField(meta,"Account",el("code",readableText(target.account)));
      evidenceField(meta,"Model",el("code",readableText(target.model)));
      inspector.append(meta,el("p","Refresh the catalog to verify the original model access."));
    }
    if (id && state) inspector.append(el("p",`${state} · #${id.slice(0,8)}`,"chat-inspector-state"),inspectButton(id));
  }

  function renderHeading(inFlight?: string) {
    const first = messages[0] ?? inFlight;
    const localOnly = first === undefined && localTurns.length > 0;
    const started = first !== undefined || localOnly;
    wording(heading,first !== undefined ? titleFrom(first) || "Conversation" : localOnly ? "Local search" : "Talk to a model.");
    wording(description,branch ? "Branch from a completed turn. The original conversation is unchanged."
      : localOnly ? "Searches stay in this tab and are not part of model conversation history."
      : first === undefined ? "Choose where each request goes. Review exactly what it contains." : "Follow-up requests use the original model access.");
    empty.hidden = started;
    viewport.setAttribute("aria-label",started ? "Conversation transcript" : "Conversation");
  }

  function changeConversation() {
    return !busy && !review.open && (progress?.bound
      ? window.confirm("Leave this conversation? Its run stays available in Workflows.")
      : !draft.value || window.confirm("Discard the unsent draft and switch conversations?"));
  }

  function messagePair(index: number) {
    const pair = el("li","","chat-turn");
    const calls = turnTools.get(index / 2 + 1);
    pair.append(message(messages[index],false));
    if (calls?.length) {
      const tools = el("div","","chat-tool-list");
      for (const call of calls) tools.append(toolRow(call));
      pair.append(tools);
    }
    pair.append(message(messages[index+1],true),turnActions(index));
    return pair;
  }

  function turnActions(index: number) {
    const turn = index / 2 + 1;
    const actions = el("div","","chat-turn-actions");
    const fork = el("button","Branch from here","chat-branch");
    fork.type = "button";
    fork.ariaLabel = `Branch after turn ${turn}`;
    fork.onclick = () => {
      if (!changeConversation()) return;
      messages = messages.slice(0,index+2);
      for (const key of turnRuns.keys()) if (key > turn) turnRuns.delete(key);
      for (const key of turnTools.keys()) if (key > turn) turnTools.delete(key);
      const id = turnRuns.get(turn);
      branch = true;
      checkpoint = undefined;
      execution = id ? {id,state:"Branch point"} : undefined;
      resetDraft();
      rebuild();
      viewport.focus({preventScroll:true});
    };
    const id = turnRuns.get(turn);
    if (id) {
      const details = el("details","","chat-execution-details");
      details.append(el("summary","Execution details"),el("p",`Recorded run #${id.slice(0,8)} · ${readableText(target?.account ?? "")} / ${readableText(target?.model ?? "")}`),inspectButton(id));
      actions.append(details);
    }
    actions.append(fork);
    return actions;
  }

  function message(text: string, assistant: boolean) {
    const article = el("article","",assistant ? "chat-message chat-answer" : "chat-message chat-question");
    const name = el("h3",assistant ? "Assistant" : "You");
    article.append(name,chatText(text,assistant));
    return article;
  }

  function addFind(request: FindRequest, row: HTMLLIElement) {
    const search = createFindTurn(request,{
      viewport,
      context: row.lastElementChild ?? row,
      mayMoveFocus: () => active && !busy && document.hasFocus() && !selectingTranscript() && !document.querySelector("dialog[open]"),
      focusComposer: () => draft.focus({preventScroll:true}),
    });
    row.append(search.article);
    localTurns.push({search,remove() { search.dispose(); row.remove(); }});
    if (localTurns.length > 8) localTurns.shift()!.remove();
    return search;
  }

  function clearFindCodes() {
    for (const {search} of localTurns) search.clearCode();
    progress?.bound?.search.clearCode();
  }
  document.addEventListener("visibilitychange",() => {
    if (document.hidden) clearFindCodes();
  });
  window.addEventListener("pagehide",() => {
    for (const {search} of localTurns) search.leavePage();
    progress?.bound?.search.leavePage();
  });

  function rebuild() {
    progress?.bound?.search.dispose();
    progress = undefined;
    for (const turn of localTurns) turn.remove();
    localTurns.length = 0;
    const rows = document.createDocumentFragment();
    for (let index = 0; index < messages.length; index += 2) rows.append(messagePair(index));
    transcript.replaceChildren(rows);
    renderHeading();
    renderExecution();
    updateComposer();
    markCurrentSession();
    scrollEnd();
  }

  function resetDraft() {
    mustInspect = false;
    pending = undefined;
    draftSource = undefined;
    draft.value = "";
    error.textContent = "";
  }

  function markCurrentSession() {
    for (const control of Array.from(sessions.querySelectorAll<HTMLButtonElement>("[data-session]"))) {
      if (control.dataset.session === checkpoint) control.setAttribute("aria-current","true");
      else control.removeAttribute("aria-current");
    }
  }

  async function loadHistory(append = false) {
    clearTimeout(listTimer);
    listRequest?.abort();
    const request = new AbortController();
    const query = search.value.trim();
    listRequest = request;
    listStarted = true;
    more.disabled = true;
    if (!append) {
      nextOffset = 0;
      more.hidden = true;
    }
    const offset = nextOffset;
    if (promptBytes(query) > 256) {
      sessionStatus.textContent = "Shorten the search to 256 bytes or fewer.";
      listRequest = undefined;
      return;
    }
    sessionStatus.textContent = "Loading conversations…";
    try {
      const {items,more:hasMore} = await readSessions(offset,query,request.signal);
      if (request.signal.aborted) return;
      const focused = sessions.contains(document.activeElement) ? (document.activeElement as HTMLElement).dataset.session : undefined;
      const focusedMore = document.activeElement === more;
      if (!append) sessions.replaceChildren();
      const shown = new Set(Array.from(sessions.querySelectorAll<HTMLElement>("[data-session]"),row => row.dataset.session));
      let first: HTMLElement | undefined;
      for (const session of items) {
        if (shown.has(session.id)) continue;
        shown.add(session.id);
        const row = sessionRow(session);
        first ??= row.firstElementChild as HTMLElement;
        sessions.append(row);
      }
      nextOffset += items.length;
      more.hidden = !hasMore;
      sessionStatus.textContent = sessions.childElementCount ? "" : query ? "No matching conversations." : "Completed conversations will appear here.";
      if (focused) {
        const current = sessions.querySelector<HTMLElement>(`[data-session="${CSS.escape(focused)}"]`);
        (current ?? search).focus({preventScroll:true});
      } else if (focusedMore && first) {
        first.focus({preventScroll:true});
      }
    } catch (failure) {
      if (!request.signal.aborted) sessionStatus.textContent = errorText(failure,"Could not load conversation history.");
    } finally {
      if (request === listRequest) {
        listRequest = undefined;
        more.disabled = false;
      }
    }
  }

  function sessionRow(session: SessionItem) {
    const row = el("li");
    const control = el("button","","chat-session");
    control.type = "button";
    control.dataset.session = session.id;
    if (session.id === checkpoint) control.setAttribute("aria-current","true");
    const date = dateLabel(session.created);
    control.append(el("strong",readableText(session.title) || "Untitled conversation"),
      el("span",`${session.turns} ${session.turns === 1 ? "turn" : "turns"}${date ? ` · ${date}` : ""}`),
      el("code",readableText(`${session.account} / ${session.model}`)));
    control.onclick = () => { void resume(session.id); };
    row.append(control);
    return row;
  }

  async function resume(id: string) {
    if (id === checkpoint) {
      openHistory(false);
      viewport.focus({preventScroll:true});
      return;
    }
    if (!changeConversation()) return;
    clearFindCodes();
    busy = "opening";
    error.textContent = "";
    updateComposer();
    try {
      const session = await readSession(id);
      if (!target || !sameDestination(target,session)) toolsOn = true;
      target = {account:session.account,model:session.model,binding:session.binding};
      messages = session.messages;
      checkpoint = id;
      branch = false;
      execution = {id,state:"Recorded reply"};
      turnRuns.clear();
      turnRuns.set(messages.length / 2,id);
      turnTools.clear();
      if (session.toolCalls?.length) turnTools.set(messages.length / 2,session.toolCalls);
      resetDraft();
      openHistory(false);
    } catch (failure) {
      error.textContent = errorText(failure,"Could not open this conversation.");
      return;
    } finally {
      busy = undefined;
      updateComposer();
    }
    rebuild();
    if (active) viewport.focus({preventScroll:true});
  }

  function choose(model: Destination) {
    if (!catalog.accounts?.some(account => allowedDestination(account,model))) return;
    if (draftSource && !sameDestination(draftSource,model)) {
      modelError.textContent = "This draft can only use its original model account. Clear it or start a new chat to switch.";
      return;
    }
    const changedDestination = !target || !sameDestination(target,model);
    const switching = changedDestination && (messages.length > 0 || Boolean(target && localTurns.length));
    if (switching) {
      const prompt = localTurns.length ? "Start a new chat with this model? Your draft stays, but local searches are cleared and previous messages are not sent."
        : "Start a new chat with this model? Your draft stays, but previous messages will not be sent.";
      if (mustInspect || !window.confirm(prompt)) return;
      messages = [];
      checkpoint = execution = undefined;
      branch = false;
      turnRuns.clear();
      turnTools.clear();
    }
    const index = recents.findIndex(recent => sameDestination(recent,model));
    if (index !== -1) recents.splice(index,1);
    recents.unshift(model);
    if (recents.length > 5) recents.pop();
    if (changedDestination) {
      pending = undefined;
      toolsOn = true;
    }
    target = model;
    picker.close();
    error.textContent = "";
    if (switching) rebuild();
    else {
      renderExecution();
      updateComposer();
    }
    if (!draft.readOnly) draft.focus();
  }

  function renderPicker() {
    if (!picker.open) return;
    const query = filter.value.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const focused = modelRows.contains(document.activeElement) ? (document.activeElement as HTMLElement).dataset.model : undefined;
    const rows = document.createDocumentFragment();
    const recent = el("div","","chat-model-group");
    const choices = el("div","","chat-model-group");
    const startsNewChat = Boolean(messages.length || target && localTurns.length);
    recent.append(el("h3","Recent choices"));
    choices.append(el("h3","Catalog"));
    const all = new Map<string,{destination: Destination; account: ModelAccount; label: string}>();
    for (const account of catalog.accounts ?? []) {
      if (account.status !== "ready" || !validBinding(account.binding)) continue;
      for (const model of account.models) {
        const destination = {account:account.account,model,binding:account.binding};
        if (mustInspect && (!target || !sameDestination(target,destination))) continue;
        const label = account.labels && Object.hasOwn(account.labels,model) ? account.labels[model] : model;
        const haystack = `${label} ${model} ${account.account} ${provider[account.mode]} ${account.identity}`.toLowerCase();
        if (query.every(token => haystack.includes(token))) all.set(`${account.account}/${model}`,{destination,account,label});
      }
    }
    function option(key: string, {destination,account,label}: {destination: Destination; account: ModelAccount; label: string}) {
      const control = el("button","","chat-model-choice");
      control.type = "button";
      control.dataset.model = key;
      const selected = target && sameDestination(target,destination);
      control.append(el("strong",readableText(label)),el("code",readableText(`${destination.account} / ${destination.model}`)),
        el("span",`${provider[account.mode]}${selected ? " · Selected" : startsNewChat ? " · New chat" : ""}`));
      control.onclick = () => choose(destination);
      return control;
    }
    for (const model of recents) {
      const key = `${model.account}/${model.model}`;
      const entry = all.get(key);
      if (entry && sameDestination(entry.destination,model)) {
        recent.append(option(key,entry));
        all.delete(key);
      }
    }
    for (const [key,entry] of all) choices.append(option(key,entry));
    if (recent.childElementCount > 1) rows.append(recent);
    if (choices.childElementCount > 1) rows.append(choices);
    const found = rows.childElementCount > 0;
    modelRows.replaceChildren(rows);
    if (focused) (modelRows.querySelector<HTMLElement>(`[data-model="${CSS.escape(focused)}"]`) ?? filter).focus({preventScroll:true});
    refreshModels.setAttribute("aria-disabled",String(catalog.busy));
    wording(modelStatus,catalog.busy ? catalog.message : mustInspect ? "Inspect the last request before switching models."
      : found ? startsNewChat ? "Switching models starts a new chat and keeps your draft." : "Catalog choices do not authorize requests."
      : catalog.accounts ? query.length ? "No matching models." : "No ready models. Check the configured model accounts."
      : catalog.message);
    wording(modelError,catalog.error);
  }

  function updateReview() {
    if (!review.open || !pending) return;
    const ready = pending.account === currentAccount() && target && sameDestination(pending.destination,target) &&
      toolsOn === Boolean(pending.preview.scope);
    authorize.disabled = !ready;
    wording(reviewError,ready ? "" : "Model access changed. Return to the draft and verify the current model; nothing was sent.");
  }

  async function prepareReview() {
    if (reviewButton.disabled || review.open || !target) return;
    if (draftSource && !sameDestination(draftSource,target)) {
      error.textContent = "This draft can only use its original model account.";
      return;
    }
    const account = currentAccount();
    if (!account) return;
    const destination = target;
    const text = draft.value;
    const choice = toolsOn ? toolChoice(account,destination.model) : undefined;
    const prompt = text.length <= promptLimit ? JSON.stringify([...messages,text]) : "";
    if (!prompt || promptBytes(prompt) > promptLimit) {
      error.textContent = "The exact prompt exceeds 16 KiB. Shorten the draft or branch from an earlier turn.";
      return;
    }
    reviewOrigin = document.activeElement === draft ? draft : reviewButton;
    error.textContent = "";
    busy = "pinning";
    updateComposer();
    try {
      const preview = await pinPreview(destination,prompt,choice);
      pending = {account,destination,draft:text,preview};
      if (currentAccount() !== account) throw Error("Model access changed while preparing the review. Nothing was sent.");
      if (active) {
        wording(reviewTitle,choice ? "Authorize a bounded tool run?" : "Authorize one request?");
        wording(reviewDescription,choice
          ? "Review the exact prompt, tool access and model call budget. Each attempt may incur usage or charges under the billing mode shown. Tool results can go to this model. Local searches require separate approval; sharing file text requires its own decision and match paths stay private."
          : "Review the destination and exact prompt, including any previous turns. Policy may block or redact the prompt. Tools are off. Workflow inputs are not added automatically.");
        wording(authorize,choice ? `Authorize up to ${choice.maxTurns} model requests` : "Authorize one request");
        reviewEvidence.replaceChildren(modelEvidence(account,destination.model));
        if (choice) reviewEvidence.append(el("h3","Tool access"),toolEvidence(choice));
        reviewEvidence.append(el("h3","Exact prompt"),modelPrompt(preview.prompt));
        review.showModal();
        updateReview();
      }
    } catch (failure) {
      error.textContent = errorText(failure,"Could not prepare the exact preview. Nothing was sent.");
    } finally {
      busy = undefined;
      updateComposer();
      if (active && !review.open && document.activeElement === document.body) (reviewButton.disabled ? modelButton : reviewOrigin)?.focus({preventScroll:true});
    }
  }

  function startTurn(preview: ChatPreview, destination: Destination, text: string): Progress {
    const pair = el("li","","chat-turn");
    pair.id = "chat-progress";
    const tools = el("div","","chat-tool-list");
    const reply = el("article","","chat-message chat-answer");
    pair.append(message(text,false),tools,reply);
    transcript.append(pair);
    return progress = {preview,destination,text,pair,tools,reply,calls:[]};
  }

  function reconcileTools(turn: Progress, calls: Observation[]) {
    const same = turn.calls.length <= calls.length && turn.calls.every((call,i) => {
      const other = calls[i];
      return call.callId === other.callId && call.tool === other.tool && call.input === other.input && call.result === other.result;
    });
    if (!same) {
      for (const row of Array.from(turn.tools.querySelectorAll(".chat-tool,.chat-find-model-status"))) row.remove();
      turn.calls.length = 0;
    }
    for (let i = turn.calls.length; i < calls.length; i++) {
      const call = calls[i];
      const search = call.tool === "find_path" && call.callId
        ? turn.tools.querySelector(`.chat-find[data-call-id="${CSS.escape(call.callId)}"]`) : undefined;
      if (search && !sharedFind(call)) search.append(el("p",`Model-facing status: ${readableText(call.result)}`,"chat-find-model-status"));
      else (search ?? turn.tools).append(toolRow(call));
    }
    if (turn.calls.length !== calls.length) turn.calls = calls;
  }

  function showFind(turn: Progress, find: BoundFind) {
    const {preview,destination} = turn;
    const search = createFindTurn(find.request,{
      viewport,
      context:turn.tools.lastElementChild ?? turn.tools.previousElementSibling ?? turn.pair,
      mayMoveFocus:() => active && document.hasFocus() && !selectingTranscript() && !document.querySelector("dialog[open]"),
      focusComposer:() => draft.focus({preventScroll:true}),
    },{
      account:destination.account,
      model:destination.model,
      access() {
        const account = catalog.accounts?.find(item => allowedDestination(item,destination));
        const modes = find.request.kind !== "folder" && account?.localFind ? account.fileSharing : undefined;
        const mode = modes && Object.hasOwn(modes,destination.model) ? modes[destination.model] : undefined;
        return {
          sharing:mode === "ask" || mode === "selected" ? mode : undefined,
          endpoint:account ? modelEndpoint(account.mode,account.url) : undefined,
          check:catalog.busy ? "checking" : account ? "available" : "needed",
          issue:catalog.error ? readableText(catalog.error) : catalog.accounts && !account
            ? "This model’s original access is not available in the current catalog." : undefined,
        };
      },
      refreshAccess:refreshCatalog,
      scan:(scope,code,signal) => scanFind(preview,find,scope,code,signal),
      preview:(token,code,signal) => previewFind(preview,find,token,code,signal),
      turn:find.turn,
      callId:find.callId,
      maxTurns:preview.scope!.maxTurns,
      async submit(decision,code,signal) {
        busy = "sending";
        execution = {id:preview.runId,state:decision.scope === "share" ? "Recording file sharing decision" : "Recording search decision"};
        renderExecution();
        updateComposer();
        try {
          const {text,result} = await decideFind(preview,destination,find,decision,code,signal);
          return {text,shared:result.calls.some(call => call.callId === find.callId && sharedFind(call)),advance(shouldFollow,shouldFocus) {
            turn.bound = undefined;
            settleTurn(turn,result,shouldFollow,shouldFocus);
          }};
        } catch (failure) {
          if (signal.aborted) throw failure;
          busy = undefined;
          execution = {id:preview.runId,state:"Local search awaiting review"};
          renderExecution();
          updateComposer();
          if (failure instanceof FindReviewExpired) void refreshRuns();
          throw failure;
        }
      },
      uncertain() {
        busy = undefined;
        unconfirmedFinds.set(preview.runId,find.seq);
        execution = {id:preview.runId,state:"Search decision not confirmed"};
        renderExecution();
        updateComposer();
        void refreshRuns();
      },
    });
    turn.tools.append(search.article);
    turn.bound = {find,search};
  }

  function settleTurn(turn: Progress, result: ChatResult, follow: boolean, focus: boolean,
      finish?: (answer: string) => void) {
    const {preview,pair,reply,text} = turn;
    busy = undefined;
    reconcileTools(turn,result.calls);
    if (result.state === "find") {
      reply.hidden = true;
      reply.replaceChildren();
      mustInspect = true;
      execution = {id:preview.runId,state:"Local search awaiting review"};
      showFind(turn,result.find);
    } else {
      pair.removeAttribute("id");
      progress = undefined;
      if (result.state === "completed") {
        reply.hidden = false;
        if (finish) finish(result.answer);
        else reply.replaceChildren(el("h3","Assistant"),chatText(result.answer,true));
        const index = messages.length;
        messages.push(text,result.answer);
        checkpoint = preview.runId;
        const number = messages.length / 2;
        turnRuns.set(number,preview.runId);
        if (result.calls.length) turnTools.set(number,result.calls);
        execution = {id:preview.runId,state:"Recorded reply"};
        resetDraft();
        pair.append(turnActions(index));
        markCurrentSession();
        void loadHistory();
      } else {
        reply.remove();
        if (turn.tools.childElementCount) pair.append(el("p","Stopped · No reply was added to the conversation.","chat-inspector-state"));
        else pair.remove();
        mustInspect = true;
        execution = {id:preview.runId,state:"Reply not confirmed"};
        error.textContent = `${readableText(result.warning)} No provisional reply was kept. Check the execution before sending again; it may already have incurred usage.`;
      }
    }
    renderHeading(result.state === "find" ? text : undefined);
    renderExecution();
    updateComposer();
    if (result.state === "find") {
      const search = turn.bound?.search;
      if (active && !selectingTranscript()) {
        if (follow) search?.reveal();
        if (focus) search?.focus();
      }
    } else {
      if (follow && active) scrollEnd();
      if (focus && active && !selectingTranscript()) {
        (mustInspect ? lastExecution.querySelector<HTMLElement>("button") : draft)?.focus({preventScroll:true});
      }
    }
    void refreshRuns();
  }

  async function authorizeOnce() {
    updateReview();
    const submission = pending;
    if (authorize.disabled || !review.open || !submission || busy) return;
    pending = undefined;
    busy = "sending";
    authorize.disabled = true;
    review.close();
    error.textContent = "";
    const {preview,destination,draft:text} = submission;
    execution = {id:preview.runId,state:"Request authorized"};
    renderHeading(text);
    renderExecution();
    updateComposer();
    const turn = startTurn(preview,destination,text);
    const {reply} = turn;
    const label = el("h3","Assistant");
    label.tabIndex = -1;
    const badge = el("span","Awaiting recorded reply","chat-live-badge");
    badge.setAttribute("role","status");
    label.append(badge);
    const draftAnswer = el("div","","chat-text");
    let writeDelta = streamText(draftAnswer);
    reply.append(label,draftAnswer);
    if (active) {
      label.focus({preventScroll:true});
      scrollEnd();
    }
    const shouldFollow = () => {
      if (!active || draftAnswer.contains(document.activeElement) || turn.tools.contains(document.activeElement)) return false;
      const gap = viewport.scrollHeight - viewport.scrollTop - viewport.clientHeight;
      return gap <= 2 && !selectingTranscript();
    };
    let frame = 0;
    let received = "";
    let buffered = "";
    const push = (delta: string) => {
      buffered += delta;
      if (frame) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        const follow = shouldFollow();
        if (!received) wording(badge,"Provisional");
        writeDelta(buffered);
        received += buffered;
        buffered = "";
        if (follow) scrollEnd();
      });
    };
    let result: ChatResult;
    try {
      result = await sendPreview(preview,destination,push,call => {
        const follow = shouldFollow();
        cancelAnimationFrame(frame);
        frame = 0;
        const replaceFocused = draftAnswer.contains(document.activeElement);
        received = buffered = "";
        draftAnswer.replaceChildren();
        writeDelta = streamText(draftAnswer);
        wording(badge,"Tool result recorded · Awaiting reply");
        if (replaceFocused && active) label.focus({preventScroll:true});
        turn.calls.push(call);
        turn.tools.append(toolRow(call));
        if (follow) scrollEnd();
      });
    } catch (failure) {
      result = {state:"stopped",warning:errorText(failure,"The model request could not be confirmed."),calls:turn.calls};
    }

    cancelAnimationFrame(frame);
    const follow = shouldFollow();
    const focused = document.activeElement;
    const focusWasInReply = reply.contains(focused);
    settleTurn(turn,result,follow,focused === label || result.state !== "completed" && focusWasInReply,answer => {
      if ((received || buffered) && answer.startsWith(received) && answer.startsWith(buffered,received.length)) {
        // Keep already-rendered blocks, selection and nested scroll positions.
        if (answer.length > received.length) writeDelta(answer.slice(received.length));
        writeDelta("");
      } else {
        draftAnswer.replaceWith(chatText(answer,true));
      }
      badge.remove();
      label.removeAttribute("tabindex");
    });
    if (active && result.state === "completed" && focusWasInReply && !focused?.isConnected && !selectingTranscript()) {
      draft.focus({preventScroll:true});
    }
  }

  fresh.onclick = () => {
    if (!changeConversation()) return;
    messages = [];
    checkpoint = target = execution = undefined;
    toolsOn = true;
    branch = false;
    turnRuns.clear();
    turnTools.clear();
    resetDraft();
    openHistory(false);
    rebuild();
    heading.focus();
  };
  history.onclick = () => openHistory(history.getAttribute("aria-expanded") !== "true");
  button("chat-history-refresh").onclick = () => { void loadHistory(); };
  more.onclick = () => { void loadHistory(true); };
  search.oninput = () => {
    listRequest?.abort();
    clearTimeout(listTimer);
    sessions.replaceChildren();
    more.hidden = true;
    wording(sessionStatus,"Searching…");
    listTimer = window.setTimeout(() => { void loadHistory(); },220);
  };
  draft.onfocus = () => openHistory(false);
  draft.oninput = () => { error.textContent = ""; updateComposer(); };
  draft.onkeydown = event => {
    if (event.key === "Enter" && !event.isComposing &&
      (event.ctrlKey || event.metaKey || !event.shiftKey && (workspaceCommand(draft.value) || findCommand(draft.value)))) {
      event.preventDefault();
      form.requestSubmit();
    }
  };
  form.onsubmit = event => {
    event.preventDefault();
    if (busy || document.querySelector("dialog[open]")) return;
    const localSearch = findCommand(draft.value);
    if (localSearch) {
      if (mustInspect) return;
      if (localSearch === "invalid") {
        error.textContent = 'Use /find [folder|file|any] NAME with one base name, not a path. Put names with spaces in double quotes.';
        return;
      }
      const row = el("li","","chat-turn");
      row.append(message(draft.value,false));
      const search = addFind(localSearch,row);
      transcript.append(row);
      resetDraft();
      renderHeading();
      updateComposer();
      search.focus();
      search.reveal();
      return;
    }
    const command = workspaceCommand(draft.value);
    if (!command) { void prepareReview(); return; }
    const query = command[1] ?? "";
    if (promptBytes(query)>256) {
      error.textContent = "Workspace search must be 256 bytes or fewer.";
      return;
    }
    draft.value = "";
    error.textContent = "";
    updateComposer();
    document.dispatchEvent(new CustomEvent("tuktuk:omt",{detail:query}));
  };
  clear.onclick = () => { resetDraft(); updateComposer(); draft.focus(); };
  unlock.onclick = () => { mustInspect = false; updateComposer(); draft.focus(); };
  toolsButton.onclick = () => {
    toolsOn = !toolsOn;
    pending = undefined;
    updateComposer();
  };
  modelButton.onclick = () => {
    clearFindCodes();
    filter.value = "";
    picker.showModal();
    renderPicker();
  };
  filter.oninput = renderPicker;
  picker.onkeydown = event => {
    if (event.isComposing || (event.key !== "ArrowDown" && event.key !== "ArrowUp" && event.key !== "Enter")) return;
    const focused = document.activeElement;
    if (focused !== filter && !modelRows.contains(focused)) return;
    const choices = Array.from(modelRows.querySelectorAll<HTMLButtonElement>("button"));
    if (!choices.length) return;
    if (event.key === "Enter") {
      if (focused !== filter) return;
      event.preventDefault();
      if (choices.length === 1 && filter.value.trim()) choices[0].click();
      else choices[0].focus();
      return;
    }
    event.preventDefault();
    const index = choices.findIndex(choice => choice === focused);
    const next = index < 0 ? (event.key === "ArrowDown" ? 0 : choices.length-1)
      : index + (event.key === "ArrowDown" ? 1 : -1);
    (choices[next] ?? filter).focus();
  };
  refreshModels.onclick = () => { if (!catalog.busy) void refreshCatalog(); };
  button("chat-model-close").onclick = () => picker.close();
  button("chat-model-accounts").onclick = () => {
    picker.close();
    modelButton.focus();
    showAccounts();
    get("model-accounts-dialog").addEventListener("close",() => {
      if (active && !busy) {
        picker.showModal();
        renderPicker();
      }
    },{once:true});
  };
  button("chat-review-back").onclick = () => review.close();
  review.onclose = () => {
    if (review.open) return;
    reviewEvidence.replaceChildren();
    if (pending && active && !busy) (reviewButton.disabled ? modelButton : reviewOrigin)?.focus({preventScroll:true});
    pending = undefined;
  };
  authorize.onclick = () => { void authorizeOnce(); };
  updateComposer();
  renderExecution();

  return {
    openFind(resumed: PendingChat) {
      const {preview,destination,result} = resumed;
      const existing = progress?.preview.runId === preview.runId ? progress : undefined;
      if (unconfirmedFinds.get(preview.runId) === result.find.seq) {
        throw Error("The earlier decision was not confirmed. Do not resubmit it; inspect or cancel this run.");
      }
      if (busy || review.open || (!existing && !changeConversation())) return false;
      if (existing?.bound?.find.seq === result.find.seq && existing.bound.search.article.querySelector("form")) {
        queueMicrotask(() => {
          if (active) { existing.bound?.search.reveal(); existing.bound?.search.focus(); }
        });
        return true;
      }
      let turn = existing;
      if (turn) {
        turn.bound?.search.dispose();
        turn.bound?.search.article.remove();
        turn.bound = undefined;
      } else {
        if (!target || !sameDestination(target,destination)) toolsOn = true;
        target = destination;
        const text = resumed.messages.at(-1)!;
        messages = resumed.messages.slice(0,-1);
        checkpoint = undefined;
        branch = false;
        turnRuns.clear();
        turnTools.clear();
        resetDraft();
        draft.value = text;
        rebuild();
        turn = startTurn(preview,destination,text);
      }
      openHistory(false);
      settleTurn(turn,result,false,false);
      const search = turn.bound?.search;
      queueMicrotask(() => {
        if (active) { search?.reveal(); search?.focus(); }
      });
      return true;
    },
    runChanged(run: Run) {
      const turn = progress;
      if (busy || !turn?.bound || turn.preview.runId !== run.id || run.lastSeq < turn.bound.find.seq) return;
      const task = run.tasks.find(task => task.id === turn.preview.taskId);
      if (!task || (task.phase === "find" && task.model?.seq === turn.bound.find.seq)) return;
      const {search} = turn.bound;
      search.dispose();
      const status = search.article.querySelector<HTMLElement>(".chat-find-status");
      if (task.state === "completed" && typeof task.output === "string" && !task.outputKind) {
        if (status) status.textContent = "Decision recorded elsewhere · No private results in this tab.";
        turn.bound = undefined;
        settleTurn(turn,{state:"completed",answer:task.output,calls:task.toolCalls ?? []},false,false);
      } else if (task.state === "cancelled" || task.state === "failed" || task.state === "rejected") {
        if (status) status.textContent = "Run ended · No private results in this tab.";
        turn.bound = undefined;
        settleTurn(turn,{state:"stopped",warning:`Run ${task.state}.`,calls:task.toolCalls ?? []},false,false);
      } else {
        if (status) status.textContent = "Review changed · Check the run for the current decision.";
        execution = {id:run.id,state:"Check the current review"};
        renderExecution();
      }
    },
    appendContext(text:string) {
      if (busy || mustInspect || review.open) return false;
      const next = draft.value + (draft.value ? "\n\n" : "") + "Context:\n" + text;
      if (promptBytes(next)>promptLimit) return false;
      draft.value = next;
      error.textContent = "";
      updateComposer();
      queueMicrotask(() => draft.focus());
      return true;
    },
    applyCheckpoint(source:BuiltinCheckpoint, context:string) {
      if (busy || mustInspect || review.open || draft.value ||
          !/^[a-zA-Z0-9_-]{1,64}$/.test(source.id) || !validBinding(source.binding) ||
          !source.account || !source.model) return false;
      const restored = source.messages ?? [];
      const next = context ? "Context:\n"+context : "";
      if (next ? restored.length || promptBytes(JSON.stringify([next])) > promptLimit
        : !restored.length || restored.length % 2 || !restored.every(text => typeof text === "string")) return false;
      resetDraft();
      if (!target || !sameDestination(target,source)) toolsOn = true;
      target = {account:source.account,model:source.model,binding:source.binding};
      messages = restored.slice();
      branch = Boolean(source.fork);
      checkpoint = next || branch ? undefined : source.id;
      execution = {id:source.id,state:next ? "Source checkpoint" : branch ? "Branch point" : "Recorded reply"};
      turnRuns.clear();
      turnTools.clear();
      if (checkpoint) turnRuns.set(messages.length / 2,checkpoint);
      if (next) {
        draftSource = target;
        draft.value = next;
      }
      openHistory(false);
      rebuild();
      queueMicrotask(() => draft.focus());
      return true;
    },
    setActive(value: boolean) {
      active = value;
      if (!active) {
        clearFindCodes();
        progress?.bound?.search.suspendReview();
      }
      panel.hidden = navigation.hidden = inspector.hidden = !value;
      if (active && !listStarted) void loadHistory();
    },
    catalogChanged() {
      updateComposer();
      renderPicker();
      updateReview();
      progress?.bound?.search.updateAccess();
      renderExecution();
    },
  };
}
