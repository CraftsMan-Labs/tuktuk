import { el, evidenceField, modelPrompt } from "./presentation.js";
import type { ModelAccount } from "./state.js";
import { allowedDestination, pinPreview, promptBytes, promptLimit, readSession, readSessions, sameDestination,
  sendPreview, validBinding, type ChatPreview, type Destination, type SessionItem } from "./chat-api.js";
import { chatText, readableText, streamText } from "./chat-text.js";
import type { BuiltinCheckpoint } from "./builtins.js";
import { createFindReview, findCommand, findDraft } from "./chat-find.js";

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

interface Pending {
  account: ModelAccount;
  destination: Destination;
  draft: string;
  preview: ChatPreview;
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
  const reviewEvidence = get("chat-review-evidence");
  const reviewError = get("chat-review-error");
  const authorize = button("chat-authorize");
  const find = createFindReview();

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
  let busy: "opening" | "pinning" | "sending" | undefined;
  let mustInspect = false;
  let reviewOrigin: HTMLElement | undefined;
  let execution: {id: string; state: string} | undefined;
  const turnRuns = new Map<number,string>();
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
    const localSearch = findDraft(draft.value);
    reviewButton.disabled = Boolean(busy || (!workspace && (mustInspect || (!localSearch && (!account || !draft.value.trim())))));
    wording(reviewButton,workspace ? "Open workspace" : localSearch ? "Review local search" : "Review request");
    reviewButton.setAttribute("aria-controls",workspace ? "workspace-dialog" : localSearch ? "chat-find" : "chat-review");
    draft.readOnly = Boolean(busy || mustInspect);
    modelButton.disabled = Boolean(busy);
    fresh.disabled = Boolean(busy);
    clear.hidden = !draft.value || Boolean(busy || mustInspect);
    unlock.hidden = !mustInspect;
    const hint = busy === "pinning" ? "Checking the exact preview. No request has been sent to the model."
      : busy === "sending" ? "Waiting for the recorded reply. Provisional text cannot be reused."
      : busy === "opening" ? "Opening the completed conversation…"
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
    wording(heading,first === undefined ? "Talk to a model." : titleFrom(first) || "Conversation");
    wording(description,branch ? "Branch from a completed turn. The original conversation is unchanged."
      : first === undefined ? "Choose where each request goes. Review exactly what it contains." : "Follow-up requests use the original model access.");
    empty.hidden = first !== undefined;
    viewport.setAttribute("aria-label",first === undefined ? "Conversation" : "Conversation transcript");
  }

  function changeConversation() {
    return !busy && !review.open && !find.active && (!draft.value || window.confirm("Discard the unsent draft and switch conversations?"));
  }

  function messagePair(index: number) {
    const pair = el("li","","chat-turn");
    pair.append(message(messages[index],false),message(messages[index+1],true));
    pair.append(turnActions(index));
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
    if (assistant) appendSearchProposal(article,text);
    return article;
  }

  function appendSearchProposal(article: HTMLElement, text: string) {
    const proposal = findCommand(text);
    if (proposal && proposal !== "invalid") {
      const control = el("button","Review local search","chat-find-proposal");
      control.type = "button";
      control.setAttribute("aria-haspopup","dialog");
      control.setAttribute("aria-controls","chat-find");
      control.onclick = () => { if (!busy) find.show(proposal,control); };
      article.append(control);
    }
  }

  function rebuild() {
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
    busy = "opening";
    error.textContent = "";
    updateComposer();
    try {
      const session = await readSession(id);
      target = {account:session.account,model:session.model,binding:session.binding};
      messages = session.messages;
      checkpoint = id;
      branch = false;
      execution = {id,state:"Recorded reply"};
      turnRuns.clear();
      turnRuns.set(messages.length / 2,id);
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
    const switching = messages.length && (!target || !sameDestination(target,model));
    if (switching) {
      if (mustInspect || !window.confirm("Start a new chat with this model? Your draft stays, but previous messages will not be sent.")) return;
      messages = [];
      checkpoint = execution = undefined;
      branch = false;
      turnRuns.clear();
    }
    const index = recents.findIndex(recent => sameDestination(recent,model));
    if (index !== -1) recents.splice(index,1);
    recents.unshift(model);
    if (recents.length > 5) recents.pop();
    if (!target || !sameDestination(target,model)) pending = undefined;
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
        el("span",`${provider[account.mode]}${selected ? " · Selected" : messages.length ? " · New chat" : ""}`));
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
      : found ? messages.length ? "Switching models starts a new chat and keeps your draft." : "Catalog choices do not authorize requests."
      : catalog.accounts ? query.length ? "No matching models." : "No ready models. Check the configured model accounts."
      : catalog.message);
    wording(modelError,catalog.error);
  }

  function updateReview() {
    if (!review.open || !pending) return;
    const ready = pending.account === currentAccount() && target && sameDestination(pending.destination,target);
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
      if (pending?.account !== account || pending.draft !== text || pending.preview.prompt !== prompt || !sameDestination(pending.destination,destination)) {
        const preview = await pinPreview(destination,prompt);
        pending = {account,destination,draft:text,preview};
      }
      if (currentAccount() !== account) throw Error("Model access changed while preparing the review. Nothing was sent.");
      if (active) {
        reviewEvidence.replaceChildren(modelEvidence(account,destination.model),el("h3","Exact prompt"),modelPrompt(pending.preview.prompt));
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
    const pair = el("li","","chat-turn");
    pair.id = "chat-progress";
    const label = el("h3","Assistant");
    label.tabIndex = -1;
    const badge = el("span","Awaiting recorded reply","chat-live-badge");
    badge.setAttribute("role","status");
    label.append(badge);
    const draftAnswer = el("div","","chat-text");
    const writeDelta = streamText(draftAnswer);
    const reply = el("article","","chat-message chat-answer");
    reply.append(label,draftAnswer);
    pair.append(message(text,false),reply);
    transcript.append(pair);
    if (active) {
      label.focus({preventScroll:true});
      scrollEnd();
    }
    const shouldFollow = () => {
      if (!active || draftAnswer.contains(document.activeElement)) return false;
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
    let answer: string | undefined;
    let failureMessage = "";
    try {
      answer = await sendPreview(preview,destination.binding,push);
    } catch (failure) {
      failureMessage = errorText(failure,"The model request could not be confirmed.");
    }

    cancelAnimationFrame(frame);
    const follow = shouldFollow();
    const focused = document.activeElement;
    const focusWasInTurn = pair.contains(focused);
    if (answer !== undefined) {
      if ((received || buffered) && answer.startsWith(received) && answer.startsWith(buffered,received.length)) {
        // Keep already-rendered blocks, selection and nested scroll positions.
        if (answer.length > received.length) writeDelta(answer.slice(received.length));
        writeDelta("");
      } else {
        draftAnswer.replaceWith(chatText(answer,true));
      }
      badge.remove();
      label.removeAttribute("tabindex");
      pair.removeAttribute("id");
      appendSearchProposal(reply,answer);
      const index = messages.length;
      messages.push(text,answer);
      checkpoint = preview.runId;
      turnRuns.set(messages.length / 2,preview.runId);
      execution = {id:preview.runId,state:"Recorded reply"};
      resetDraft();
      pair.append(turnActions(index));
      markCurrentSession();
      void loadHistory();
    } else {
      pair.remove();
      mustInspect = true;
      execution = {id:preview.runId,state:"Reply not confirmed"};
      error.textContent = `${failureMessage} No provisional reply was kept. Check the execution before sending again; it may already have incurred usage.`;
    }
    busy = undefined;
    renderHeading();
    renderExecution();
    updateComposer();
    if (follow) scrollEnd();
    if (active && (focused === label || (focusWasInTurn && !focused?.isConnected)) && !selectingTranscript()) {
      (mustInspect ? lastExecution.querySelector<HTMLElement>("button") : draft)?.focus({preventScroll:true});
    }
    void refreshRuns();
  }

  fresh.onclick = () => {
    if (!changeConversation()) return;
    messages = [];
    checkpoint = target = execution = undefined;
    branch = false;
    turnRuns.clear();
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
      (event.ctrlKey || event.metaKey || !event.shiftKey && (workspaceCommand(draft.value) || findDraft(draft.value)))) {
      event.preventDefault();
      form.requestSubmit();
    }
  };
  form.onsubmit = event => {
    event.preventDefault();
    if (busy || document.querySelector("dialog[open]")) return;
    const localSearch = findDraft(draft.value);
    if (localSearch) {
      if (mustInspect) return;
      if (localSearch === "invalid") {
        error.textContent = 'Use /find [folder|file|any] NAME with one base name, not a path. Put names with spaces in double quotes.';
        return;
      }
      error.textContent = "";
      find.show(localSearch,document.activeElement === draft ? draft : reviewButton,() => {
        resetDraft();
        updateComposer();
        return draft;
      });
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
  modelButton.onclick = () => {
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
    if (!review.open) {
      reviewEvidence.replaceChildren();
      if (pending && active && !busy) (reviewButton.disabled ? modelButton : reviewOrigin)?.focus({preventScroll:true});
    }
  };
  authorize.onclick = () => { void authorizeOnce(); };
  updateComposer();
  renderExecution();

  return {
    appendContext(text:string) {
      if (busy || mustInspect || review.open || find.active) return false;
      const next = draft.value + (draft.value ? "\n\n" : "") + "Context:\n" + text;
      if (promptBytes(next)>promptLimit) return false;
      draft.value = next;
      error.textContent = "";
      updateComposer();
      queueMicrotask(() => draft.focus());
      return true;
    },
    applyCheckpoint(source:BuiltinCheckpoint, context:string) {
      if (busy || mustInspect || review.open || find.active || draft.value ||
          !/^[a-zA-Z0-9_-]{1,64}$/.test(source.id) || !validBinding(source.binding) ||
          !source.account || !source.model) return false;
      const restored = source.messages ?? [];
      const next = context ? "Context:\n"+context : "";
      if (next ? restored.length || promptBytes(JSON.stringify([next])) > promptLimit
        : !restored.length || restored.length % 2 || !restored.every(text => typeof text === "string")) return false;
      resetDraft();
      target = {account:source.account,model:source.model,binding:source.binding};
      messages = restored.slice();
      branch = Boolean(source.fork);
      checkpoint = next || branch ? undefined : source.id;
      execution = {id:source.id,state:next ? "Source checkpoint" : branch ? "Branch point" : "Recorded reply"};
      turnRuns.clear();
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
      if (!active && find.active) find.close(false);
      panel.hidden = navigation.hidden = inspector.hidden = !value;
      if (active && !listStarted) void loadHistory();
    },
    catalogChanged() {
      updateComposer();
      renderPicker();
      updateReview();
      renderExecution();
    },
  };
}
