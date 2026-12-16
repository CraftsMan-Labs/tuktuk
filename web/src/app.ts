import { state, request, select, refresh, start, UnconfirmedStart, decide, cancelTask, resolveEffect, reviewEffect, pendingReview, safeSequence, sameReview, sameModel, subscribeUI, authorizeModel, modelIsCurrent, UnconfirmedModel, decideWorkspace, UnconfirmedWorkspace, reviewAgent, UnconfirmedAgentReview, type Approval, type Run, type Summary, type Entry, type Status, type Task, type Join, type Resolution, type Review, type ReviewDecision, type ModelProposal, type ModelAccount, type AgentPreview, type Observation, type Decision, type AgentReviewDecision, type AgentReviewPhase, type WorkspaceCheck, type WorkspaceGrant, type WorkspaceProposal } from "./state.js";

const get = <T extends HTMLElement = HTMLElement>(selector: string) => document.querySelector<T>(selector)!;
function el<K extends keyof HTMLElementTagNameMap>(tag: K, text = "", cls = "") {
  const node = document.createElement(tag);
  node.textContent = text;
  node.className = cls;
  return node;
}
const labels: Record<Status, string> = {
  running:"Running",pending:"Needs attention",completed:"Completed",failed:"Failed",rejected:"Rejected",cancelled:"Cancelled",
};
const joinLabels: Record<Join, string> = {allSettled:"All settled",failFast:"Fail fast",any:"Any outcome"};
const badge = (status: Status, label = labels[status]) => el("span", label, `status ${status}`);
const short = (run: Summary) => "#" + run.id.slice(0,8);
const notice = (err: unknown) => { get("#notice").textContent = err instanceof Error ? err.message : "Connection failed."; };
const terminal = (task: Task) => task.state==="completed" || task.state==="rejected" || task.state==="failed" || task.state==="cancelled";
const taskName = (run: Run, id: string) => id===run.id ? "Root task" : id;
const taskHeading = (id: string) => `task-heading-${id}`;
type EffectTask = Task & Required<Pick<Task,"effect"|"intentSeq">>;
const hasEffect = (task: Task): task is EffectTask => task.effect !== undefined && task.intentSeq !== undefined;
const effectHeading = (id: string) => `effect-heading-${id}`;
const reviewHeading = (id: string) => `action-review-${id}`;
const modelHeading = (id: string) => `model-heading-${id}`;
const workspaceHeading = (id: string) => `workspace-heading-${id}`;
const answerHeading = (id: string) => `answer-heading-${id}`;
const resolutionKey = (task: EffectTask, resolution: Resolution) => `resolve-${task.id}-${task.intentSeq}-${resolution}`;
const resolutionChoices: Record<Resolution, string> = {applied:"applied",notApplied:"not applied"};

function runBadge(run: Summary, current?: Run) {
  if (run.status==="pending" && current?.id===run.id) {
    if (current.tasks.some(task => task.phase==="reconcile")) return badge("pending","Awaiting effect resolution");
    if (current.tasks.some(pendingReview)) return badge("pending","Awaiting effect review");
    if (current.tasks.some(task => task.phase==="workspace")) return badge("pending","Awaiting workspace review");
    if (current.tasks.some(task => task.phase==="answer")) return badge("pending","Awaiting answer review");
    if (current.tasks.some(task => task.phase==="model" && task.model?.agent)) return badge("pending","Awaiting agent authorization");
    if (current.tasks.some(task => task.phase==="model")) return badge("pending","Awaiting model authorization");
    if (current.tasks.some(task => task.approval)) return badge("pending","Awaiting approval");
    if (current.tasks.some(task => task.phase==="apply")) return badge("running","Workspace operation in progress");
    if (current.tasks.some(task => task.phase==="agent" || (task.phase==="infer" && task.model?.agent))) return badge("running","Agent in progress");
    if (current.tasks.some(task => task.phase==="infer")) return badge("running","Model request in progress");
  }
  return badge(run.status);
}

function taskBadge(task: Task) {
  if (task.phase==="agent") return el("span","Agent in progress","status waiting");
  switch (task.state) {
    case "pending": return el("span","Runnable","status running");
    case "waiting":
      switch (task.phase) {
        case "join": return el("span","Waiting for join","status waiting");
        case "effect": return el("span","Awaiting effect confirmation","status waiting");
        case "reconcile": return badge("pending","Awaiting effect resolution");
        case "review": return badge("pending","Awaiting effect review");
        case "workspace": return badge("pending","Awaiting workspace review");
        case "answer": return badge("pending","Awaiting answer review");
        case "apply": return el("span","Workspace operation in progress","status waiting");
        case "model": return badge("pending",task.model?.agent
          ? (task.model.binding ? "Awaiting agent continuation" : "Awaiting agent authorization")
          : (task.model?.binding ? "Model outcome uncertain" : "Awaiting model authorization"));
        case "infer": return el("span",task.model?.agent ? "Agent turn in progress" : "Model request in progress","status waiting");
        default: return badge("pending","Awaiting approval");
      }
    case "sleeping": return el("span","Waiting for signal","status waiting");
    case "completing": return el("span","Completing","status waiting");
    default: return badge(task.state);
  }
}
const focusByKey = (root: ParentNode, key: string) => root.querySelector<HTMLElement>(`[data-focus-key="${CSS.escape(key)}"]`);
function restoreTaskFocus(root: ParentNode, key: string, taskId: string) {
  const heading = root.querySelector<HTMLElement>(`#${CSS.escape(taskHeading(taskId))}`);
  (focusByKey(root,key) ?? heading)?.focus({preventScroll:true});
}
function dateTime(iso: string) {
  const time = el("time",iso);
  time.dateTime = iso;
  return time;
}

const adapterNames = {salesforce:"Salesforce",github:"GitHub",generic:"API"};

class RunList extends HTMLElement {
  render() {
    const {runs, current} = state;
    const focused = document.activeElement;
    const key = focused instanceof HTMLElement && this.contains(focused) ? focused.dataset.focusKey : undefined;
    const compact = el("select");
    compact.dataset.focusKey = "select-run";
    compact.ariaLabel = "Select run";
    compact.onchange = () => select(compact.value).catch(notice);
    const list = el("div");
    const heading = el("h2", "Run history");
    heading.append(el("span", String(runs.length)));
    list.append(heading);
    if (!runs.length) list.append(el("p","No runs yet."));
    for (const run of runs) {
      const source = run.connector ? ` · ${run.connector.source}` : "";
      compact.add(new Option(`${short(run)} · ${run.planId}${source}`,run.id,false,run.id===current?.id));
      const button = el("button");
      button.dataset.focusKey = run.id;
      button.setAttribute("aria-current", String(run.id===current?.id));
      button.onclick = () => select(run.id).catch(notice);
      const title = el("b",run.planId);
      title.append(el("time",new Date(run.created).toLocaleTimeString([], {hour:"2-digit",minute:"2-digit"})));
      const sub = el("span");
      sub.append(el("code",short(run)),runBadge(run,current));
      button.append(title,sub);
      if (run.connector) button.append(el("span",`${adapterNames[run.connector.adapter]} / ${run.connector.source}`,"run-source"));
      list.append(button);
    }
    compact.disabled = !runs.length;
    this.replaceChildren(compact,list);
    if (key) focusByKey(this,key)?.focus({preventScroll:true});
  }
}

const submittingApprovals = new Set<string>();
class ApprovalCard extends HTMLElement {
  render(run: Run, task: Task, approval: Approval) {
    this.id = `approval-${run.id}-${approval.approvalSeq}`;
    this.setAttribute("role","group");
    this.setAttribute("aria-label",`Decision required for ${taskName(run,task.id)}`);
    const buttons = el("footer");
    for (const choice of ["reject","approve"] as const) {
      const button = el("button", choice==="approve"?"Approve":"Reject",choice==="approve"?"primary":"danger");
      if (task.id===run.id) button.id = choice;
      button.dataset.focusKey = `${this.id}-${choice}`;
      button.dataset.taskId = task.id;
      if (submittingApprovals.has(this.id)) button.setAttribute("aria-disabled","true");
      button.onclick = async () => {
        if (submittingApprovals.has(this.id)) return;
        submittingApprovals.add(this.id);
        this.querySelectorAll("button").forEach(node => node.setAttribute("aria-disabled","true"));
        try { await decide(run,approval,choice); }
        catch (error) { notice(error); }
        finally {
          submittingApprovals.delete(this.id);
          document.getElementById(this.id)?.querySelectorAll("button").forEach(node => node.removeAttribute("aria-disabled"));
        }
      };
      buttons.append(button);
    }
    this.append(el("strong","Decision required"),el("p",approval.prompt),buttons);
  }
}

function evidenceField(list: HTMLDListElement, label: string, value: HTMLElement, wide = false) {
  const row = el("div","",wide ? "effect-evidence-wide" : "");
  const term = el("dd");
  term.append(value);
  row.append(el("dt",label),term);
  list.append(row);
}

function reviewEvidence(review: Review) {
  const evidence = el("dl","","effect-evidence");
  evidenceField(evidence,"Action",el("code",review.action));
  evidenceField(evidence,"Policy version",el("code",review.policyVersion));
  evidenceField(evidence,"Delivery strategy",el("code",review.target.strategy));
  if (review.target.strategy==="idempotent") {
    evidenceField(evidence,"Deduplication window",el("code",`${review.target.ttlSeconds}s`));
  }
  evidenceField(evidence,"Destination",el("code",review.target.url),true);
  evidenceField(evidence,"Request SHA-256",el("code",review.digest),true);
  evidenceField(evidence,"Policy SHA-256",el("code",review.policyDigest),true);
  return evidence;
}

const submittingReviews = new Set<string>();
interface ReviewCard {
  panel: HTMLElement;
  review: Review;
  update(): void;
  form?: HTMLFormElement;
}
function actionReviewCard(runId: string, taskId: string, review: Review, revisionNotice: string): ReviewCard {
  const seq = safeSequence(review.approvalSeq) ? review.approvalSeq : undefined;
  const key = `${runId}/${taskId}/${seq}`;
  const panel = el("section","","action-review");
  const heading = el("h4","Review effect before dispatch");
  heading.id = reviewHeading(taskId);
  const focus = <T extends HTMLElement>(node: T, part: string) => {
    node.dataset.focusKey = `${heading.id}-${seq}-${part}`;
    node.dataset.taskId = taskId;
    return node;
  };
  focus(heading,"heading").tabIndex = -1;
  panel.setAttribute("aria-labelledby",heading.id);
  const step = el("p",seq===undefined ? "Review sequence unavailable" : `Review #${seq}`,"review-reference");
  const bodyTitle = el("h5","Exact request body");
  bodyTitle.id = `${heading.id}-body`;
  const body = focus(el("pre",review.body,"review-body"),"body");
  body.tabIndex = 0;
  body.setAttribute("aria-labelledby",bodyTitle.id);
  panel.append(heading,step,reviewEvidence(review),bodyTitle,body,el("p",
    "Approve to authorize this exact request for the destination above. Reject to stop the task.","review-guidance"));
  if (revisionNotice) panel.append(el("p",revisionNotice,"review-draft-replaced"));

  const actions = el("footer");
  const approve = focus(el("button","Approve exact request","primary"),"approve");
  const reject = focus(el("button","Reject request","danger"),"reject");
  approve.type = reject.type = "button";
  actions.append(reject,approve);
  panel.append(actions);

  const status = el("p","","review-status");
  status.setAttribute("role","status");
  const error = el("p");
  error.setAttribute("role","alert");
  const reload = focus(el("button","Reload review"),"reload");
  reload.type = "button";

  const form = review.allowEdit ? el("form","","review-editor") : undefined;
  const draft = form ? focus(el("textarea"),"draft") : undefined;
  const edit = form ? focus(el("button","Edit request body"),"edit") : undefined;
  const save = form ? focus(el("button","Submit edit for review","primary"),"submit-edit") : undefined;
  const discard = form ? focus(el("button","Discard draft"),"discard") : undefined;
  const submissions = [approve,reject];
  if (form && draft && edit && save && discard) {
    form.hidden = true;
    const label = el("label","Replacement JSON");
    const hint = el("p","The action policy runs again on this object. Submitting an edit does not approve it.","review-guidance");
    hint.id = `${heading.id}-edit-hint`;
    draft.rows = 7;
    draft.spellcheck = false;
    draft.autocapitalize = "off";
    draft.setAttribute("aria-describedby",hint.id);
    label.append(draft);
    edit.type = discard.type = "button";
    save.type = "submit";
    const footer = el("footer");
    footer.append(discard,save);
    form.append(label,hint,footer);
    actions.prepend(edit);
    panel.append(form);
    submissions.push(save);
    edit.onclick = () => {
      if (submittingReviews.has(key)) return;
      error.textContent = "";
      draft.value = review.body;
      actions.hidden = true;
      form.hidden = false;
      draft.focus();
    };
    discard.onclick = () => {
      if (submittingReviews.has(key)) return;
      error.textContent = "";
      draft.value = "";
      form.hidden = true;
      actions.hidden = false;
      edit.focus();
    };
    form.onsubmit = event => {
      event.preventDefault();
      if (!form.hidden) void submit("edit");
    };
  }
  panel.append(status,error,reload);

  function update() {
    const busy = submittingReviews.has(key);
    const blocked = busy || seq===undefined || state.runRead!=="ready";
    for (const button of submissions) button.setAttribute("aria-disabled",String(blocked));
    edit?.setAttribute("aria-disabled",String(busy));
    discard?.setAttribute("aria-disabled",String(busy));
    if (draft) draft.readOnly = busy;
    reload.hidden = state.runRead!=="unavailable";
    reload.disabled = busy;
    const message = seq===undefined ? "This sequence cannot be represented exactly. Submissions are disabled."
      : busy ? "Submitting review…"
      : state.runRead==="loading" ? "Checking the current review…"
      : state.runRead==="unavailable" ? "The current review could not be loaded. Reload before submitting." : "";
    if (status.textContent!==message) status.textContent = message;
  }
  async function submit(decision: ReviewDecision) {
    if (seq===undefined || state.runRead!=="ready" || submittingReviews.has(key)) return;
    submittingReviews.add(key);
    error.textContent = "";
    update();
    try {
      await reviewEffect(runId,taskId,review,decision,draft?.value ?? "");
    } catch (err) {
      error.textContent = err instanceof Error ? err.message : "Could not submit the review.";
    } finally {
      submittingReviews.delete(key);
      get<RunDetail>("run-detail").updateReviewControls();
    }
  }
  approve.onclick = () => submit("approve");
  reject.onclick = () => submit("reject");
  reload.onclick = () => {
    heading.focus();
    return select(runId).catch(notice);
  };
  return {panel,review,update,form};
}

function historicalReview(review: Review) {
  const details = el("details","","review-history");
  details.append(el("summary","Inspect exact proposal"));
  details.ontoggle = () => {
    if (!details.open || details.childElementCount > 1) return;
    const body = el("pre",review.body,"review-body");
    body.tabIndex = 0;
    body.ariaLabel = "Exact request body";
    details.append(reviewEvidence(review),body);
  };
  return details;
}

function effectCard(run: Run, task: EffectTask) {
  const {effect,intentSeq} = task;
  const needsResolution = task.phase==="reconcile";
  const panel = el("section","",needsResolution ? "task-effect effect-reconciliation" : "task-effect");
  const heading = el("h4",needsResolution ? "Effect outcome uncertain" : "Effect intent recorded");
  heading.id = effectHeading(task.id);
  heading.tabIndex = -1;
  heading.dataset.focusKey = heading.id;
  heading.dataset.taskId = task.id;
  panel.setAttribute("aria-labelledby",heading.id);
  panel.append(heading,el("p", needsResolution
    ? "TukTuk could not confirm the receiver’s outcome. Check the receiver using the evidence below before recording a resolution."
    : "TukTuk has recorded the intent and is waiting for confirmation from the receiver."));
  const evidence = el("dl","","effect-evidence");
  evidenceField(evidence,"Action",el("code",effect.action));
  evidenceField(evidence,"Strategy",el("code",effect.target.strategy));
  evidenceField(evidence,"Journal intent",el("code",`#${intentSeq}`));
  if (effect.target.strategy==="idempotent") evidenceField(evidence,"Deduplication window",el("code",`${effect.target.ttlSeconds}s`));
  evidenceField(evidence,"Intent recorded",dateTime(effect.createdAt),true);
  evidenceField(evidence,"Receiver",el("code",effect.target.url),true);
  evidenceField(evidence,"Effect key",el("code",effect.key),true);
  evidenceField(evidence,"Body SHA-256",el("code",effect.digest),true);
  panel.append(evidence);
  if (needsResolution) {
    const footer = el("footer");
    for (const resolution of ["notApplied","applied"] as const) {
      const button = el("button",`Mark ${resolutionChoices[resolution]}`);
      button.type = "button";
      button.dataset.focusKey = resolutionKey(task,resolution);
      button.dataset.taskId = task.id;
      button.onclick = () => confirmResolution(run,task,resolution);
      footer.append(button);
    }
    panel.append(footer);
  }
  return panel;
}

const modelModes = {
  local: {provider:"Local inference", billing:"Local endpoint, no OpenAI billing"},
  api: {provider:"OpenAI API key", billing:"Separately billed OpenAI API usage"},
  chatgpt: {provider:"Sign in with ChatGPT", billing:"ChatGPT plan usage"},
} satisfies Record<ModelAccount["mode"],{provider: string; billing: string}>;
const modelStatuses: Record<ModelAccount["status"],string> = {
  ready:"Ready", unavailable:"Unavailable", disabled:"Disabled by profile", "no-models":"No allowed models available",
  "sign-in-required":"ChatGPT sign-in required", "consent-required":"ChatGPT plan consent required",
};
const catalog = {
  accounts: undefined as ModelAccount[] | undefined,
  busy: false,
  message: "Catalog not loaded. Refresh to contact configured providers.",
  error: "",
};
interface ModelAttempt {
  seq: number;
  binding: string;
  workspace?: string;
  commandId: string;
  busy: boolean;
}
interface ModelCard {
  panel: HTMLElement;
  review?: { model: ModelProposal; phase: AgentReviewPhase };
  update?(): void;
}
const modelAttempts = new Map<string,ModelAttempt>();
const modelKey = (runId: string, taskId: string) => `${runId}:${taskId}`;
const workspaceTools: Record<string,true> = {read_file:true,search:true,go_diagnostics:true,edit_file:true,run_check:true};

function workspaceGrant(account: ModelAccount | undefined, name: string) {
  const grants = account?.mode==="local" ? account.workspaces : undefined;
  return grants && Object.hasOwn(grants,name) ? grants[name] : undefined;
}

function literalCode(value: string) {
  return el("code",hiddenPromptChar.test(value) ? quotedText(value) : value);
}

function modelText(text: string, label: string) {
  const pre = el("pre",text,"model-text");
  pre.tabIndex = 0;
  pre.ariaLabel = label;
  return pre;
}

const hiddenPromptChar = /(?![ \n\t])[\p{Cc}\p{Cf}\p{Cs}\p{Z}\p{Default_Ignorable_Code_Point}]/u;
const jsonPromptChar = new RegExp(`${/["\\\n\t]/.source}|${hiddenPromptChar.source}`,"gu");

function quotedText(text: string) {
  return `"${text.replace(jsonPromptChar,char => {
    switch (char) {
      case '"': return '\\"';
      case "\\": return "\\\\";
      case "\n": return "\\n";
      case "\t": return "\\t";
    }
    let escaped = "";
    for (let i = 0; i < char.length; i++) escaped += `\\u${char.charCodeAt(i).toString(16).padStart(4,"0")}`;
    return escaped;
  })}"`;
}

function modelPrompt(text: string, label = "Exact model prompt", sent = true) {
  if (!hiddenPromptChar.test(text)) return modelText(text,label);
  const view = el("div");
  view.append(
    el("p",sent
      ? "Shown as a JSON string so hidden characters are visible as Unicode escapes. TukTuk sends the original text, not this representation."
      : "Shown as a JSON string so hidden characters are visible as Unicode escapes.","model-prompt-note"),
    modelText(quotedText(text),`${label} as a JSON string`),
  );
  return view;
}

function appendModelName(container: HTMLElement, account: ModelAccount, name: string) {
  const label = account.labels && Object.hasOwn(account.labels,name) ? account.labels[name] : undefined;
  if (label && label!==name) container.append(el("span",label));
  container.append(el("code",name));
}

function modelEvidence(account: ModelAccount, name?: string) {
  const {provider,billing} = modelModes[account.mode];
  const list = el("dl","","model-evidence");
  if (name!==undefined) {
    evidenceField(list,"Account",el("code",account.account));
    const model = el("span","","model-name");
    appendModelName(model,account,name);
    evidenceField(list,"Model",model);
  }
  evidenceField(list,"Provider",el("strong",provider));
  evidenceField(list,"Billing",el("span",billing));
  evidenceField(list,"Identity",el("code",account.identity || "Not verified"));
  evidenceField(list,"Destination",el("code",`${account.url.replace(/\/+$/,"")}/responses`),true);
  return list;
}

function agentScope({turn,maxTurns,tools,reviewFinal}: AgentPreview) {
  const scope = el("dl","","model-evidence");
  evidenceField(scope,"Current turn",el("strong",`${turn} of ${maxTurns}`));
  evidenceField(scope,"Total turn budget",el("strong",String(maxTurns)));
  if (reviewFinal) evidenceField(scope,"Final answer review",el("strong","Required"));
  evidenceField(scope,tools.some(tool => Object.hasOwn(workspaceTools,tool)) ? "Tools requested by the plan" : "Allowed local tools",codeList(tools,"agent-tools"),true);
  return scope;
}

function codeList(values: readonly string[], className: string) {
  const list = el("ul","",className);
  list.setAttribute("role","list");
  for (const value of values) {
    const item = el("li");
    item.append(literalCode(value));
    list.append(item);
  }
  return list;
}

function checkEvidence(list: HTMLDListElement, check: WorkspaceCheck) {
  evidenceField(list,"Checker executable",literalCode(check.path),true);
  const args = `[${(check.args ?? []).map(quotedText).join(", ")}]`;
  evidenceField(list,"Fixed arguments (JSON array)",modelText(args,"Exact checker arguments as a JSON array"),true);
  evidenceField(list,"Executable SHA-256",el("code",check.sha256),true);
}

function workspaceScope(grant: WorkspaceGrant) {
  const section = el("section","","workspace-grant");
  const scope = el("dl","","model-evidence");
  evidenceField(scope,"Workspace ID",el("code",grant.id),true);
  evidenceField(scope,"Allowed workspace files",codeList(grant.files,"workspace-files"),true);
  evidenceField(scope,"Allowed workspace tools",codeList(grant.tools,"agent-tools"),true);
  if (grant.check) checkEvidence(scope,grant.check);
  section.append(el("h5","Current workspace grant · local model only"),scope);
  return section;
}

function workspaceEvidence(workspace: string, proposal: WorkspaceProposal) {
  const section = el("div","","workspace-evidence");
  const evidence = el("dl","","model-evidence");
  evidenceField(evidence,"Workspace ID",el("code",workspace));
  evidenceField(evidence,"Relative file path",literalCode(proposal.path));
  evidenceField(evidence,"File SHA-256",el("code",proposal.sha256),true);
  if (proposal.check) checkEvidence(evidence,proposal.check);
  section.append(evidence);
  if (!proposal.check) {
    const change = el("div","","workspace-replacement");
    for (const [label,value,kind] of [
      ["Exact old text",proposal.old ?? "","old"],
      ["Exact replacement text",proposal.new ?? "","new"],
    ] as const) {
      const part = el("div","",`workspace-${kind}`);
      part.append(el("h5",label));
      if (kind==="new" && !value) {
        part.append(el("p","Empty replacement — deletes the matched text.","model-guidance"));
      } else {
        part.append(modelPrompt(value,label,false));
      }
      change.append(part);
    }
    section.append(change,recordedText("Inspect replacement as escaped strings",() =>
      modelText(`Old: ${quotedText(proposal.old ?? "")}\nNew: ${quotedText(proposal.new ?? "")}`,"Exact old and replacement strings")));
  }
  return section;
}

interface AgentReviewAttempt {
  phase: AgentReviewPhase;
  seq: number;
  commandId: string;
  decision: AgentReviewDecision | "approve";
  feedback?: string;
  status: "busy" | "uncertain" | "recorded" | "refused";
  error?: string;
}
const agentReviewAttempts = new Map<string,AgentReviewAttempt>();
const feedbackLimit = 2048;
const feedbackEncoder = new TextEncoder();

function feedbackProblem(text: string) {
  if (text.length > feedbackLimit || feedbackEncoder.encode(text).length > feedbackLimit) {
    return "Feedback must be at most 2048 UTF-8 bytes.";
  }
  if (/\0|\p{Cs}/u.test(text)) return "Feedback must be valid UTF-8 without NUL characters.";
  if (/^\p{White_Space}*$/u.test(text)) return "Enter nonblank feedback before returning this review.";
  return "";
}

function agentReviewCard(run: Run, task: Task, model: ModelProposal, checkpoint: AgentReviewPhase | "apply"): ModelCard {
  const answer = checkpoint==="answer";
  const awaiting = checkpoint!=="apply";
  const panel = el("section","",`task-model agent-review ${answer ? "answer-review" : "workspace-review"}`);
  const agent = model.agent;
  const draft = agent?.draft;
  const proposal = agent?.proposal;
  const title = proposal?.check ? "check" : "edit";
  const heading = el("h4",answer ? "Review final answer" : awaiting ? `Review workspace ${title}` : "Workspace operation in progress");
  heading.id = answer ? answerHeading(task.id) : workspaceHeading(task.id);
  const focus = <T extends HTMLElement>(node: T, part: string) => {
    node.dataset.focusKey = `${heading.id}-${model.seq}-${part}`;
    node.dataset.taskId = task.id;
    return node;
  };
  focus(heading,"heading").tabIndex = -1;
  panel.setAttribute("aria-labelledby",heading.id);
  if (!awaiting) panel.classList.add("agent-progress");
  const account = el("p","","model-reference");
  account.append(literalCode(model.account)," / ",literalCode(model.model));
  panel.append(heading,account);
  if (awaiting && safeSequence(model.seq)) {
    panel.append(el("p",`${answer ? "Draft" : "Proposal"} #${model.seq}`,"review-reference"));
  }
  if (!answer && agent?.workspace && proposal) panel.append(workspaceEvidence(agent.workspace,proposal));
  if (agent) {
    const budget = el("dl","","model-evidence");
    if (answer) evidenceField(budget,"Destination",el("span","Task output for the workflow"));
    evidenceField(budget,answer ? "Drafted on model turn" : "Proposed on model turn",el("strong",`${agent.turn} of ${agent.maxTurns}`));
    evidenceField(budget,"Remaining model turns",el("strong",String(agent.maxTurns-agent.turn)));
    panel.append(budget);
  }
  if (answer && draft!==undefined) {
    panel.append(el("h5","Exact answer draft"),modelPrompt(draft,"Exact answer draft",false));
  }
  const history = agent && agentHistory(agent);
  if (history) panel.append(history);
  if (checkpoint==="apply") {
    panel.append(el("p","Approval was recorded. Wait for the workspace result in the timeline.","model-guidance"));
    return {panel};
  }
  const phase = checkpoint;
  if (!agent || (answer ? draft===undefined : !agent.workspace || !proposal)) {
    panel.append(el("p",`Exact ${answer ? "draft" : "proposal"} unavailable. No decision can be submitted.`,"model-guidance"));
    return {panel};
  }
  const description = answer
    ? "Accept to publish this exact draft as task output and continue the workflow. Reject to stop the agent without publishing it."
    : proposal?.check
      ? "Approve to run the pinned checker once with this reviewed file on stdin, only if both SHA-256 digests still match. The agent can then use its remaining authorized turns. Reject to stop the agent without running the check."
      : "Approve to apply this exact replacement once, only if the file still matches the reviewed SHA-256. The agent can then use its remaining authorized turns. Reject to stop the agent without changing the file.";
  const hasTurns = agent.turn < agent.maxTurns;
  const status = el("p","","review-status");
  status.setAttribute("role","status");
  const error = el("p","",answer ? "agent-review-error" : "agent-review-error workspace-error");
  error.setAttribute("role","alert");
  const actions = el("footer");
  const primary = answer ? "accept" : "approve";
  const approveLabel = answer ? "Accept draft" : proposal?.check ? "Approve and run check" : "Approve exact replacement";
  const rejectLabel = answer ? "Reject draft and stop agent" : proposal?.check ? "Reject check and stop agent" : "Reject edit and stop agent";
  const approve = focus(el("button",approveLabel,"primary"),primary);
  const reject = focus(el("button",rejectLabel,"danger"),"reject");
  const revise = focus(el("button","Revise with feedback"),"revise");
  const reload = focus(el("button","Refresh task"),"reload");
  const editor = el("div","","agent-feedback review-editor");
  editor.id = `${heading.id}-editor`;
  editor.hidden = true;
  revise.setAttribute("aria-controls",editor.id);
  const feedback = focus(el("textarea"),"feedback");
  feedback.rows = 5;
  feedback.spellcheck = false;
  feedback.autocapitalize = "off";
  const label = el("label","Revision feedback");
  label.append(feedback);
  const guidance = el("p",`Up to 2048 UTF-8 bytes. Feedback is recorded in the private run history. ${
    answer ? "The draft will not be published." : "The operation will not run."
  } A new model request requires separate authorization.`,"model-guidance");
  guidance.id = `${heading.id}-feedback-help`;
  const validation = el("p","","agent-review-error");
  validation.id = `${heading.id}-feedback-error`;
  validation.setAttribute("aria-live","polite");
  feedback.setAttribute("aria-describedby",`${guidance.id} ${validation.id}`);
  const editorActions = el("footer");
  const back = focus(el("button","Back to review"),"back");
  const send = focus(el("button","Return with feedback","primary"),"return");
  for (const button of [approve,reject,revise,reload,back,send]) button.type = "button";
  actions.append(reload,revise,reject,approve);
  editorActions.append(back,send);
  editor.append(label,guidance,validation,editorActions);
  panel.append(el("p",description,"model-guidance"));
  if (!hasTurns) panel.append(el("p","No model turns remain. Revision is unavailable.","model-guidance"));
  panel.append(status,error,editor,actions);
  const key = modelKey(run.id,task.id);
  let invalidFeedback = feedbackProblem("");
  const attemptForReview = () => {
    const attempt = agentReviewAttempts.get(key);
    return attempt?.phase===phase && attempt.seq===model.seq ? attempt : undefined;
  };

  function update() {
    const attempt = attemptForReview();
    const busy = agentReviewAttempts.get(key)?.status==="busy";
    const uncertain = attempt?.status==="uncertain" ? attempt : undefined;
    const recorded = attempt?.status==="recorded";
    const blocked = !safeSequence(model.seq) || !modelIsCurrent(run.id,task.id,model,phase) || busy || recorded;
    const locked = busy || !!uncertain || recorded;
    if (locked && attempt?.feedback!==undefined) {
      editor.hidden = false;
      if (feedback.value!==attempt.feedback) {
        feedback.value = attempt.feedback;
        invalidFeedback = feedbackProblem(attempt.feedback);
      }
    }
    feedback.readOnly = locked;
    revise.setAttribute("aria-expanded",String(!editor.hidden));
    approve.hidden = reject.hidden = revise.hidden = !editor.hidden;
    approve.setAttribute("aria-disabled",String(blocked || (!!uncertain && uncertain.decision!==primary)));
    reject.setAttribute("aria-disabled",String(blocked || (!!uncertain && uncertain.decision!=="reject")));
    revise.setAttribute("aria-disabled",String(blocked || !!uncertain || !hasTurns));
    back.setAttribute("aria-disabled",String(locked));
    send.setAttribute("aria-disabled",String(blocked || !hasTurns || !!invalidFeedback || (!!uncertain && uncertain.decision!=="revise")));
    approve.textContent = uncertain?.decision===primary ? `Resend same ${answer ? "acceptance" : "approval"}` : approveLabel;
    reject.textContent = uncertain?.decision==="reject" ? "Resend same rejection" : rejectLabel;
    send.textContent = uncertain?.decision==="revise" ? "Resend same feedback" : "Return with feedback";
    reload.hidden = state.runRead!=="unavailable" && !uncertain && !recorded;
    reload.disabled = busy;
    actions.hidden = editor.hidden===false && reload.hidden;
    const message = busy ? `Submitting ${answer ? "answer review" : "workspace decision"}…`
      : state.runRead==="loading" ? `Checking the current ${answer ? "review" : "proposal"}…`
      : recorded ? "Decision accepted. Refresh to see the recorded outcome."
      : state.runRead==="unavailable" ? `Current ${answer ? "review" : "proposal"} unavailable. Refresh before deciding.`
      : uncertain ? `The previous submission was not confirmed. You can resend only the same decision with the original command ID${uncertain.decision==="revise" ? " and feedback" : ""}.`
      : !safeSequence(model.seq) ? `The ${answer ? "draft" : "proposal"} sequence cannot be represented exactly. Decisions are disabled.` : "";
    if (status.textContent!==message) status.textContent = message;
    const problem = attempt?.error ?? "";
    if (error.textContent!==problem) error.textContent = problem;
  }

  async function submit(decision: AgentReviewAttempt["decision"]) {
    const prior = attemptForReview();
    if (!safeSequence(model.seq) || !modelIsCurrent(run.id,task.id,model,phase) ||
        agentReviewAttempts.get(key)?.status==="busy" || prior?.status==="recorded") return;
    const retry = prior?.status==="uncertain" ? prior : undefined;
    if (retry && retry.decision!==decision) return;
    if (decision==="revise" ? editor.hidden : !editor.hidden) return;
    const text = decision==="revise" ? retry?.feedback ?? feedback.value : undefined;
    if (text!==undefined && (!hasTurns || feedbackProblem(text))) return;
    const attempt: AgentReviewAttempt = {
      phase,seq:model.seq,decision,feedback:text,commandId:retry?.commandId ?? crypto.randomUUID(),status:"busy",
    };
    agentReviewAttempts.set(key,attempt);
    update();
    try {
      const reloaded = decision==="approve" || (decision==="reject" && phase==="workspace")
        ? await decideWorkspace(run.id,task.id,model,decision,attempt.commandId)
        : await reviewAgent(run.id,task.id,model,phase,decision,attempt.commandId,attempt.feedback);
      attempt.status = "recorded";
      if (!reloaded) attempt.error = "The console could not reload the run.";
    } catch (err) {
      attempt.status = retry || err instanceof UnconfirmedWorkspace || err instanceof UnconfirmedAgentReview ? "uncertain" : "refused";
      attempt.error = err instanceof Error ? err.message : "Could not submit the decision.";
    } finally {
      if (state.current?.id===run.id && state.runRead==="ready" &&
          !state.current.tasks.some(view => view.id===task.id && view.phase===phase && view.model?.seq===model.seq)) {
        agentReviewAttempts.delete(key);
        if (attempt.status==="refused") notice(Error(attempt.error));
      }
      get<RunDetail>("run-detail").updateModelControls();
    }
  }

  approve.onclick = () => submit(primary);
  reject.onclick = () => submit("reject");
  revise.onclick = () => {
    if (revise.getAttribute("aria-disabled")==="true") return;
    editor.hidden = false;
    update();
    feedback.focus();
  };
  back.onclick = () => {
    if (back.getAttribute("aria-disabled")==="true") return;
    editor.hidden = true;
    update();
    revise.focus();
  };
  feedback.oninput = () => {
    invalidFeedback = feedbackProblem(feedback.value);
    feedback.setAttribute("aria-invalid",String(!!invalidFeedback));
    if (validation.textContent!==invalidFeedback) validation.textContent = invalidFeedback;
    const attempt = attemptForReview();
    if (attempt?.status==="refused" && attempt.decision==="revise") attempt.error = undefined;
    update();
  };
  send.onclick = () => submit("revise");
  reload.onclick = () => { void select(run.id).catch(notice); };
  return {panel,update,review:{model,phase}};
}

function agentObservation({tool,input,result,feedback}: Observation) {
  if (feedback!==undefined) {
    const evidence = el("dl","","agent-observation agent-revision");
    if (tool==="answer") {
      evidenceField(evidence,"Answer draft (not accepted)",modelPrompt(input,"Exact returned answer draft",false),true);
    } else {
      evidenceField(evidence,"Workspace tool (not applied)",literalCode(tool),true);
      evidenceField(evidence,"Proposed tool input",modelPrompt(input,"Exact proposed tool input",false),true);
    }
    evidenceField(evidence,"Submitted feedback",modelPrompt(feedback,"Exact submitted feedback",false),true);
    return evidence;
  }
  const evidence = el("dl","","agent-observation");
  evidenceField(evidence,"Tool",el("code",tool),true);
  evidenceField(evidence,"Input",modelPrompt(input,"Exact tool input",false),true);
  evidenceField(evidence,"Result",modelPrompt(result,"Recorded tool result",false),true);
  return evidence;
}

function agentHistory({history}: AgentPreview) {
  if (!history.length) return;
  const section = el("div","","agent-history");
  const list = el("ul");
  for (const observation of history) {
    const item = el("li");
    item.append(agentObservation(observation));
    list.append(item);
  }
  const title = history.some(observation => observation.feedback!==undefined) ? "Recorded agent history" : "Recorded tool observations";
  section.append(el("h5",title),list);
  return section;
}

const agentPromptTitle = (turn: number) => `Exact prompt for turn ${turn}`;

function modelCard(run: Run, task: Task, model: ModelProposal): ModelCard {
  const panel = el("section","","task-model");
  const agent = model.agent;
  const awaiting = task.phase==="model";
  const requestedWorkspaceTools = agent?.tools.filter(tool => Object.hasOwn(workspaceTools,tool)) ?? [];
  if (!awaiting) panel.classList.add("agent-progress");
  const heading = el("h4",agent
    ? (awaiting ? (model.binding ? "Agent continuation" : "Bounded agent request") : "Agent in progress")
    : (model.binding ? "Model outcome uncertain" : "Model request"));
  heading.id = modelHeading(task.id);
  heading.tabIndex = -1;
  heading.dataset.focusKey = heading.id;
  heading.dataset.taskId = task.id;
  panel.setAttribute("aria-labelledby",heading.id);
  const pinned = el("p","","model-reference");
  pinned.append(el("code",model.account)," / ",el("code",model.model));
  const warning = el("p",model.warning || (!agent && model.binding ? "The previous request may have run. Retrying may bill you twice." : ""),"model-warning");
  warning.hidden = !warning.textContent;
  panel.append(heading,pinned,warning);
  if (agent) panel.append(agentScope(agent));
  const promptTitle = agent ? agentPromptTitle(agent.turn) : "Exact prompt";
  panel.append(el("h5",promptTitle),modelPrompt(model.prompt,agent ? promptTitle : undefined));
  const history = agent && agentHistory(agent);
  if (history) panel.append(history);
  if (!awaiting) return {panel};
  const preview = el("div","","model-preview");
  const status = el("p","","model-guidance");
  status.setAttribute("role","status");
  const actions = el("footer");
  const reload = el("button","Refresh task");
  const load = el("button","Load model catalog","model-catalog-load");
  const review = el("button","Review request","primary model-review");
  for (const button of [reload,load,review]) {
    button.type = "button";
    button.dataset.taskId = task.id;
  }
  reload.dataset.focusKey = `${heading.id}-reload`;
  reload.onclick = () => { void select(run.id).catch(notice); };
  load.dataset.focusKey = `${heading.id}-catalog`;
  load.onclick = () => { void refreshModelCatalog(); };
  review.dataset.focusKey = `${heading.id}-review`;
  review.setAttribute("aria-haspopup","dialog");
  review.setAttribute("aria-controls","model-confirm");
  const key = modelKey(run.id,task.id);
  let visibleAccount: ModelAccount | undefined;
  let approvedAccount: ModelAccount | undefined;
  review.onclick = () => {
    if (approvedAccount && !review.disabled) confirmModel(run,task,model,approvedAccount);
  };
  actions.append(reload,load,review);
  panel.append(preview,status,actions);

  return {panel,update() {
    const attempt = modelAttempts.get(key);
    const unconfirmed = attempt?.seq===model.seq && !attempt.busy ? attempt : undefined;
    const binding = model.binding ?? unconfirmed?.binding;
    const account = catalog.accounts?.find(account => account.account===model.account);
    const grant = requestedWorkspaceTools.length ? workspaceGrant(account,model.model) : undefined;
    const missing = grant ? requestedWorkspaceTools.filter(tool => !grant.tools.includes(tool) || (tool==="run_check" && !grant.check)) : [];
    if (account!==visibleAccount) {
      visibleAccount = account;
      preview.replaceChildren();
      if (account) preview.append(modelEvidence(account,model.model));
      if (grant) preview.append(workspaceScope(grant));
    }
    approvedAccount = undefined;
    let guidance: string;
    if (attempt?.busy) guidance = "Authorization submitted. Waiting for the server.";
    else if (!safeSequence(model.seq)) guidance = "This proposal sequence cannot be represented exactly.";
    else if (!modelIsCurrent(run.id,task.id,model)) guidance = "Check the current task before authorizing this request.";
    else if (catalog.busy) guidance = "Waiting for the model catalog.";
    else if (!catalog.accounts) guidance = catalog.error || "Load the catalog to verify the account, model, destination and billing.";
    else if (!account) guidance = "The configured account was not found. No other account will be used.";
    else if (requestedWorkspaceTools.length && account.mode!=="local") guidance = "Workspace tools are allowed only on local model accounts. No workspace data can be sent to this account.";
    else if (account.status==="sign-in-required" || account.status==="consent-required") {
      guidance = `${modelStatuses[account.status]}. Open Model accounts to sign in with ChatGPT, then refresh the catalog.`;
    }
    else if (account.status!=="ready") guidance = `${modelStatuses[account.status]}. Check Model accounts, then refresh the catalog.`;
    else if (!account.models.includes(model.model)) guidance = "This model is not in the account’s allowed catalog.";
    else if (requestedWorkspaceTools.length && !grant) guidance = "This exact model has no workspace grant. Authorization is disabled.";
    else if (missing.length) {
      guidance = `Not granted for this model and profile: ${missing.join(", ")}. Authorization is disabled.`;
    }
    else if (agent?.workspace && agent.workspace!==grant?.id) guidance = "The original workspace grant changed. Restore it before continuing.";
    else if (unconfirmed && unconfirmed.workspace!==grant?.id) guidance = "The workspace grant changed. Restore the original access before retrying.";
    else if (binding && binding!==account.binding) guidance = "The original account access changed. Restore it before retrying; a different identity cannot be used.";
    else {
      approvedAccount = account;
      guidance = unconfirmed
        ? "The prior submission was not confirmed. Check the task first. If the model already ran, another attempt may bill you twice."
        : grant ? "Review the current workspace grant, model destination, exact prompt and turn budget before authorizing."
        : agent ? "Review the account, tools, exact prompt and turn budget before authorizing."
        : "Review the exact request before authorizing one model call.";
    }
    reload.hidden = state.runRead!=="unavailable";
    load.textContent = catalog.accounts || catalog.error ? "Refresh model catalog" : "Load model catalog";
    load.setAttribute("aria-disabled",String(catalog.busy));
    review.textContent = agent ? (model.binding || unconfirmed ? "Review continuation" : "Review agent request")
      : (model.binding || unconfirmed ? "Review retry" : "Review request");
    review.disabled = !approvedAccount;
    status.textContent = guidance;
  }};
}

function recordedText(label: string, render: () => HTMLElement) {
  const details = el("details","","model-output-history");
  details.append(el("summary",label));
  details.ontoggle = () => {
    if (details.open && details.childElementCount===1) details.append(render());
  };
  return details;
}

function describe(run: Run, entry: Entry): [title: string, detail: string | string[], prompt?: string] {
  const {type,payload:p} = entry;
  switch (type) {
    case "run.created":
      return p.connector
        ? ["Webhook accepted", [`${adapterNames[p.connector.adapter]} / ${p.connector.source} · ${p.connector.event}`, `Delivery: ${p.commandId}`]]
        : ["Run started", `Submitted by ${p.actor}`];
    case "step.completed": return ["Branch evaluated", `${p.stepId} → ${p.next}`];
    case "approval.requested": return ["Approval requested", p.stepId, p.prompt];
    case "approval.decided": return [p.decision==="approve"?"Approved":"Rejected",`Decision by ${p.actor}`];
    case "run.completed": return ["Run completed", `Reached ${p.stepId}`];
    case "run.rejected": return ["Run rejected","Stopped at the review step."];
    case "run.failed": return ["Run failed",p.error];
    case "task.transition":
      const subject = p.taskId===run.id ? "Run" : "Task";
      const cleanup = p.to.state==="completing" && "Waiting for owned children before settling.";
      switch (p.kind) {
        case "branch": return ["Branch evaluated", `${p.from.stepId} → ${p.to.stepId}`];
        case "approval.requested": return ["Approval requested",p.from.stepId,p.prompt];
        case "approval.decided": {
          const detail = [`Decision by ${p.actor}`];
          if (cleanup) detail.push(cleanup);
          return [p.decision==="approve"?"Approved":"Rejected",detail];
        }
        case "completed": return [`${subject} completed`, `Reached ${p.to.stepId}`];
        case "rejected": return [`${subject} rejected`, `Stopped at ${p.to.stepId}`];
        case "failed": {
          const detail = [p.error ?? `Stopped at ${p.to.stepId}`];
          if (cleanup) detail.push(cleanup);
          return [`${subject} failed`,detail];
        }
        case "task.completing": {
          const detail = ["Waiting for owned children to settle."];
          if (p.outcome) detail.push(`Planned outcome: ${labels[p.outcome]}`);
          if (p.actor) detail.push(`Requested by ${p.actor}`);
          if (p.join && p.children) detail.push(`${joinLabels[p.join]} · ${p.children.join(", ")}`);
          if (p.winnerId) detail.push(`Winner: ${p.winnerId}`);
          return [p.outcome==="cancelled" && p.actor ? "Cancellation requested" : `${subject} completing`,detail];
        }
        case "task.cancelled":
          return [`${subject} cancelled`, p.actor ? `Cancelled by ${p.actor} at ${p.to.stepId}` : `Stopped at ${p.to.stepId}`];
        case "parallel.spawn":
          return ["Parallel tasks spawned", [`${p.from.stepId} · Join: ${joinLabels[p.join]}`, `Tasks: ${p.children.join(", ")}`]];
        case "parallel.join": {
          const detail = [`${joinLabels[p.join]} · ${p.children.join(", ")}`];
          if (p.winnerId) detail.push(`Winner: ${p.winnerId}`);
          if (p.outcome) detail.push(`Outcome: ${labels[p.outcome]}`);
          if (p.from.stepId!==p.to.stepId) detail.push(`${p.from.stepId} → ${p.to.stepId}`);
          if (cleanup) detail.push(cleanup);
          return ["Parallel join resolved",detail];
        }
        case "signal.received": {
          const {name,key,version,digest,actor,commandId,receivedAt,event,parentId} = p.signal;
          if (event) return ["Callback received", [
            `${event} · ${actor}`, `Delivery: ${commandId} · Parent: ${parentId}`,
            `Signal: ${name} · Key: ${key} · v${version}`, `Received at ${receivedAt}`, `Value digest: ${digest}`,
          ]];
          return ["Signal received", [
            `Signal: ${name}`, `Key: ${key}`, `Received at ${receivedAt} from ${actor}`,
            `Value digest: ${digest}`, `Command: ${commandId} · v${version}`,
          ]];
        }
        case "signal.sleeping": {
          const {name,key,until} = p.wait;
          const detail = [`Signal: ${name}`, `Key: ${key}`];
          if (until !== undefined) detail.push(`Deadline: ${until}`);
          return ["Signal wait started", detail];
        }
        case "signal.consumed":
          return ["Signal consumed", `Receipt #${p.receiptSeq} · ${p.from.stepId} → ${p.to.stepId}`];
        case "signal.timeout":
          return ["Signal timed out", [`Expired at ${p.expiredAt}`, `${p.from.stepId} → ${p.to.stepId}`]];
        case "review.requested":
          return ["Effect review requested", `${p.review.action} · Policy ${p.review.policyVersion}`];
        case "review.invalidated":
          return ["Effect review refreshed", `${p.review.action} · The previous review is no longer valid.`];
        case "review.edited":
          return ["Effect proposal edited", `${p.review.action} · Edited by ${p.actor} · Fresh approval required`];
        case "review.decided": {
          const seq = p.review.approvalSeq;
          const decision = p.decision==="approve" ? "approved" : "rejected";
          const detail = [`${p.review.action} · ${decision} by ${p.actor}`];
          if (safeSequence(seq)) detail.push(`Proposal #${seq}`);
          if (cleanup) detail.push(cleanup);
          return [`Effect ${decision}`,detail];
        }
        case "effect.intent": {
          const detail = [
            `${p.effect.action} · ${p.effect.target.strategy} · Intent #${entry.seq}`,
            `Receiver: ${p.effect.target.url} · Recorded at ${p.effect.createdAt}`,
          ];
          if (p.approvalSeq!==undefined && safeSequence(p.approvalSeq)) detail.push(`Authorized by effect review #${p.approvalSeq}`);
          return ["Effect intent recorded",detail];
        }
        case "effect.accepted": {
          const detail = [`${p.effect.action} · Intent #${p.intentSeq}`];
          if (p.from.stepId!==p.to.stepId) detail.push(`${p.from.stepId} → ${p.to.stepId}`);
          if (cleanup) detail.push(cleanup);
          return ["Effect acceptance confirmed",detail];
        }
        case "effect.uncertain":
          return ["Effect outcome uncertain",[
            `${p.effect.action} · Intent #${p.intentSeq}`,
            "Receiver acceptance could not be confirmed. Operator resolution required.",
          ]];
        case "effect.resolved": {
          const detail = [
            `${p.effect.action} · Intent #${p.intentSeq}`,
            `Recorded by ${p.actor} · Command: ${p.commandId}`,
          ];
          if (p.from.stepId!==p.to.stepId) detail.push(`${p.from.stepId} → ${p.to.stepId}`);
          if (cleanup) detail.push(cleanup);
          return [`Effect marked ${resolutionChoices[p.resolution]}`,detail];
        }
        case "model.requested":
          return ["Model authorization requested",p.from.stepId,p.prompt];
        case "model.intent":
          return ["Model intent recorded",`Authorized by ${p.actor} · Proposal #${p.model.seq}`];
        case "model.completed":
          return ["Model output recorded",`Intent #${p.intentSeq} · ${p.from.stepId} → ${p.to.stepId}`];
        case "model.paused":
          return ["Model request paused",p.error];
        case "model.uncertain":
          return ["Model outcome uncertain",[`Intent #${p.intentSeq}`,p.error]];
        case "agent.requested":
          return ["Agent authorization requested",p.from.stepId,p.prompt];
        case "agent.intent": {
          const detail = [`Turn ${p.turn} of ${p.model.maxTurns}`];
          if (p.actor) detail.push(`Authorized by ${p.actor} · Proposal #${p.model.seq}`);
          return ["Agent turn intent recorded",detail];
        }
        case "agent.proposed":
          return [`Workspace ${p.proposal.check ? "check" : "edit"} proposed`, `Turn ${p.turn} · Workspace: ${p.workspace}`];
        case "agent.approved":
        case "agent.rejected": {
          const approved = p.kind==="agent.approved";
          const detail = [`${approved ? "Approved" : "Rejected"} by ${p.actor}`];
          if (safeSequence(p.approvalSeq)) detail.push(`Proposal #${p.approvalSeq}`);
          if (cleanup) detail.push(cleanup);
          return [approved ? "Workspace operation approved" : "Workspace operation rejected",detail];
        }
        case "agent.observed": {
          const {tool} = p.observation;
          const title = tool==="edit_file" ? "Workspace edit applied"
            : tool==="run_check" ? `Workspace ${p.observation.result==="check passed" ? "check passed" : "check failed"}`
            : "Agent tool observation recorded";
          const source = p.intentSeq ? ` · Intent #${p.intentSeq}` : "";
          return [title,`Turn ${p.turn}${source}`];
        }
        case "agent.completed":
          return ["Agent final answer recorded",`Turn ${p.turn} · Intent #${p.intentSeq} · ${p.from.stepId} → ${p.to.stepId}`];
        case "agent.drafted":
          return ["Agent answer draft ready for review",`Turn ${p.turn} · Intent #${p.intentSeq} · Not published`];
        case "agent.accepted":
        case "agent.declined":
        case "agent.revised": {
          const detail = [`Turn ${p.turn} · Decision by ${p.actor}`];
          if (safeSequence(p.approvalSeq)) detail.push(`Review #${p.approvalSeq}`);
          if (cleanup) detail.push(cleanup);
          if (p.kind==="agent.accepted") {
            detail.push(`${p.from.stepId} → ${p.to.stepId}`);
            return ["Agent final answer accepted",detail];
          }
          if (p.kind==="agent.declined") return ["Agent answer draft rejected",detail];
          detail.push("Another model request requires separate authorization.");
          return [p.from.phase==="answer" ? "Answer draft returned without publishing" : "Workspace proposal returned without applying",detail];
        }
        case "agent.failed": {
          const title = p.modelFailure==="workspace_unconfirmed" ? "Workspace outcome uncertain"
            : p.modelFailure==="workspace_denied" ? "Workspace access stopped" : "Agent stopped";
          return [title,[`Turn ${p.turn}`,p.error]];
        }
        case "agent.paused":
          return ["Agent paused",[`Turn ${p.turn}`,p.error]];
        case "agent.uncertain":
          return ["Agent turn outcome uncertain",[`Turn ${p.turn}`,p.error]];
      }
  }
}

function eventTone(entry: Entry) {
  switch (entry.type) {
    case "approval.requested": return "pending";
    case "approval.decided": return entry.payload.decision==="reject" ? "rejected" : "";
    case "run.rejected": return "rejected";
    case "run.failed": return "failed";
    case "run.completed": return "completed";
    case "task.transition": {
      const p = entry.payload;
      if (p.kind==="signal.timeout") return "pending";
      if (p.kind==="signal.received") return "waiting";
      if (p.kind==="approval.decided" && p.decision==="reject") return "rejected";
      if (p.kind==="review.decided" && p.decision==="reject") return "rejected";
      if (p.kind==="agent.rejected" || p.kind==="agent.declined") return "rejected";
      if (p.kind==="agent.approved") return "waiting";
      if (p.kind==="agent.accepted") return "completed";
      if (p.kind==="agent.proposed" || p.kind==="agent.drafted" || p.kind==="agent.revised") return "pending";
      if (p.kind==="failed") return "failed";
      if (p.kind==="effect.resolved") return p.resolution==="applied" ? "completed" : "failed";
      if (p.kind==="effect.accepted") return "completed";
      if (p.kind==="agent.observed" && p.observation.tool==="run_check" && p.observation.result==="check failed") return "failed";
      if (p.kind==="model.completed" || p.kind==="agent.completed" || p.kind==="agent.observed") return "completed";
      if (p.kind==="agent.failed") return "failed";
      if (p.kind==="model.requested" || p.kind==="model.paused" || p.kind==="model.uncertain"
        || p.kind==="agent.requested" || p.kind==="agent.paused" || p.kind==="agent.uncertain") return "pending";
      if (p.to.state==="waiting") return p.to.phase==="approval" || p.to.phase==="review" || p.to.phase==="reconcile" ? "pending" : "waiting";
      return p.to.state==="pending" ? "" : p.to.state;
    }
    default: return "";
  }
}

function sectionHeading(title: string, note: string, id: string) {
  const heading = el("div","","section-heading");
  const label = el("h2",title);
  label.id = id;
  heading.append(label,el("span",note));
  return heading;
}

function taskTree(run: Run, cards: ReadonlyMap<string,ReviewCard>, models: ReadonlyMap<string,ModelCard>, agentOutputs: ReadonlySet<string>) {
  const tasks = new Map(run.tasks.map(task => [task.id,task]));
  const owned = new Map<string,Task[]>();
  for (const task of run.tasks) {
    if (task.parentId) {
      const children = owned.get(task.parentId);
      if (children) children.push(task);
      else owned.set(task.parentId,[task]);
    }
  }
  function renderTask(task: Task, depth: number): HTMLLIElement {
    const item = el("li","","task-node");
    const card = el("div","",`task-card task-${task.state}`);
    const head = el("div","","task-head");
    const identity = el("div");
    const title = el("h3",taskName(run,task.id));
    title.id = taskHeading(task.id);
    title.tabIndex = -1;
    title.dataset.focusKey = title.id;
    title.dataset.taskId = task.id;
    const checkpoint = el("p","Step ","task-checkpoint");
    checkpoint.append(el("code",task.stepId));
    if (task.parentId && depth>3) checkpoint.append(` · Owned by ${taskName(run,task.parentId)}`);
    identity.append(title,checkpoint);
    head.append(identity,taskBadge(task));
    card.append(head);
    if (task.until) {
      const deadline = el("p","Signal deadline ","task-deadline");
      deadline.append(dateTime(task.until));
      card.append(deadline);
    }
    if (task.join && task.children) {
      const join = el("div","","join-panel");
      const policy = el("p");
      policy.append(el("small","Join policy"),el("strong",joinLabels[task.join]));
      const outcomes = el("ul","","join-outcomes");
      outcomes.setAttribute("role","list");
      let settled = 0;
      for (const id of task.children) {
        const row = el("li");
        const name = el("span",id,"join-member");
        if (id===task.winnerId) name.append(el("span","Winner","join-winner"));
        const child = tasks.get(id)!;
        if (terminal(child)) settled++;
        row.append(name,taskBadge(child));
        outcomes.append(row);
      }
      policy.append(el("span",`${settled} / ${task.children.length} settled`,"join-count"));
      join.append(policy,outcomes);
      card.append(join);
    }
    if (task.approval) {
      const approval = new ApprovalCard();
      approval.render(run,task,task.approval);
      card.append(approval);
    }
    const review = cards.get(task.id);
    if (review) card.append(review.panel);
    if (hasEffect(task)) card.append(effectCard(run,task));
    const model = models.get(task.id);
    if (model) card.append(model.panel);
    if (task.output!==undefined) {
      const output = el("section","","model-output");
      const agentOutput = agentOutputs.has(task.id);
      const label = el("h4",agentOutput ? "Agent final answer" : "Model output");
      label.id = `model-output-${task.id}`;
      output.setAttribute("aria-labelledby",label.id);
      output.append(label,agentOutput ? modelPrompt(task.output,"Agent final answer",false)
        : task.output==="" ? el("p","The model returned no text.") : modelText(task.output,"Recorded model output"));
      card.append(output);
    }
    if (!terminal(task)) {
      const actions = el("div","","task-actions");
      const cancel = el("button","Cancel task","task-cancel danger");
      cancel.ariaLabel = `Cancel task: ${taskName(run,task.id)}`;
      cancel.dataset.focusKey = `cancel-${task.id}`;
      cancel.dataset.taskId = task.id;
      cancel.onclick = () => confirmCancellation(run,task);
      actions.append(cancel);
      card.append(actions);
    }
    item.append(card);
    const children = owned.get(task.id);
    if (children) {
      const nested = el("ul","",depth<3 ? "task-children" : "task-children task-children-flat");
      nested.setAttribute("role","list");
      for (const child of children) nested.append(renderTask(child,depth+1));
      item.append(nested);
    }
    return item;
  }
  const tree = el("ul","","task-tree");
  tree.setAttribute("role","list");
  tree.append(renderTask(run.tasks[0],0));
  return tree;
}

class RunDetail extends HTMLElement {
  #runId?: string;
  #cards = new Map<string,ReviewCard>();
  #models = new Map<string,ModelCard>();

  updateReviewControls() {
    for (const card of this.#cards.values()) card.update();
  }

  updateModelControls() {
    for (const card of this.#models.values()) card.update?.();
  }

  render(run?: Run) {
    if (!run) {
      this.#runId = undefined;
      this.#cards.clear();
      this.#models.clear();
      this.replaceChildren(el("small","WORKFLOWS"),el("h1","No runs yet"),el("p","Choose New run to submit a workflow and inspect its decisions here."));
      return;
    }
    const focused = document.activeElement;
    const focus = this.#runId===run.id && focused instanceof HTMLElement && this.contains(focused) ? focused.dataset : undefined;
    const editorSelection = focus && focused instanceof HTMLTextAreaElement
      ? {start:focused.selectionStart,end:focused.selectionEnd,direction:focused.selectionDirection,scroll:focused.scrollTop} : undefined;
    if (this.#runId!==run.id) {
      this.#cards.clear();
      this.#models.clear();
    }
    this.#runId = run.id;
    const head = el("div","","heading");
    head.append(el("h1",run.planId),runBadge(run,run));
    if (run.connector) {
      const {adapter,source,event} = run.connector;
      const line = el("div","","trigger");
      line.append(el("strong",adapterNames[adapter]),el("code",source),el("code",event));
      head.append(line);
    }

    const cards = new Map<string,ReviewCard>();
    const models = new Map<string,ModelCard>();
    const open = new Map<number,{taskId: string; heading: string; label: string}>();
    for (const task of run.tasks) {
      const taskId = task.id;
      const key = modelKey(run.id,taskId);
      const attempt = modelAttempts.get(key);
      if (attempt && !attempt.busy && attempt.seq!==task.model?.seq) modelAttempts.delete(key);
      const reviewAttempt = agentReviewAttempts.get(key);
      if (reviewAttempt && reviewAttempt.status!=="busy" &&
          (task.phase!==reviewAttempt.phase || reviewAttempt.seq!==task.model?.seq)) agentReviewAttempts.delete(key);
      const awaitingModel = task.state==="waiting" && task.phase==="model";
      if (task.model && (awaitingModel || (task.model.agent && (task.phase==="infer" || task.phase==="agent")))) {
        const card = modelCard(run,task,task.model);
        card.update?.();
        models.set(taskId,card);
        if (awaitingModel && safeSequence(task.model.seq)) {
          open.set(task.model.seq,{taskId,heading:modelHeading(taskId),label:task.model.agent ? "Open agent request" : "Open model request"});
        }
      }
      if (task.model && (task.phase==="workspace" || task.phase==="apply" || task.phase==="answer")) {
        const previous = this.#models.get(taskId);
        const card = previous?.review?.phase===task.phase && sameModel(previous.review.model,task.model)
          ? previous : agentReviewCard(run,task,task.model,task.phase);
        card.update?.();
        models.set(taskId,card);
        if (task.phase!=="apply" && safeSequence(task.model.seq)) {
          open.set(task.model.seq,task.phase==="answer"
            ? {taskId,heading:answerHeading(taskId),label:"Open answer review"}
            : {taskId,heading:workspaceHeading(taskId),label:"Open workspace review"});
        }
      }
      const review = pendingReview(task);
      if (review) {
        const previous = this.#cards.get(taskId);
        const revisionNotice = previous?.form?.hidden===false
          ? "The proposal changed. Your previous editor was closed; inspect this request before submitting again."
          : previous ? "The proposal changed. Inspect this request again before deciding." : "";
        const card = previous && sameReview(previous.review,review)
          ? previous : actionReviewCard(run.id,taskId,review,revisionNotice);
        card.update();
        cards.set(taskId,card);
        if (safeSequence(review.approvalSeq)) {
          open.set(review.approvalSeq,{taskId,heading:reviewHeading(taskId),label:"Open effect review"});
        }
      }
      if (task.approval) {
        open.set(task.approval.approvalSeq,{taskId,heading:taskHeading(taskId),label:"Open task approval"});
      }
      if (hasEffect(task) && task.phase==="reconcile") {
        open.set(task.intentSeq,{taskId,heading:effectHeading(taskId),label:"Review effect outcome"});
      }
    }
    this.#cards = cards;
    this.#models = models;
    const execution = el("section","","execution");
    execution.setAttribute("aria-labelledby","task-hierarchy");
    const settled = run.tasks.reduce((count,task) => count+Number(terminal(task)),0);
    const agentOutputs = new Set<string>();
    execution.append(sectionHeading("Task hierarchy",`${settled} / ${run.tasks.length} settled`,"task-hierarchy"));

    const timeline = el("ol","","timeline");
    timeline.setAttribute("role","list");
    for (const entry of run.events) {
      const [title,detail,prompt] = describe(run,entry);
      const taskId = entry.type==="task.transition" ? entry.payload.taskId : run.id;
      const row = el("li","",`event ${eventTone(entry)}`);
      const seq = el("code",String(entry.seq).padStart(2,"0"),"event-seq");
      seq.ariaLabel = `Event ${entry.seq}`;
      const summary = el("div","","event-head");
      summary.append(el("b",title),el("span",taskName(run,taskId),"event-task"));
      row.append(seq,summary);
      for (const line of typeof detail==="string" ? [detail] : detail) row.append(el("p",line));
      const transition = entry.type==="task.transition" ? entry.payload : undefined;
      const proposal = transition?.kind==="review.requested" || transition?.kind==="review.edited" || transition?.kind==="review.invalidated"
        ? transition.review : undefined;
      const modelEvent = transition?.kind==="model.requested" || transition?.kind==="model.paused" || transition?.kind==="model.uncertain"
        || transition?.kind==="agent.requested" || transition?.kind==="agent.paused" || transition?.kind==="agent.uncertain";
      const workspaceEvent = transition?.kind==="agent.proposed" ? transition : undefined;
      const draftEvent = transition?.kind==="agent.drafted" ? transition : undefined;
      const linkSeq = transition?.kind==="effect.uncertain" ? transition.intentSeq
        : modelEvent || workspaceEvent || draftEvent || transition?.kind==="agent.revised" || proposal
          || entry.type==="approval.requested" || transition?.kind==="approval.requested" ? entry.seq : undefined;
      const active = linkSeq===undefined ? undefined : open.get(linkSeq);
      if (active) {
        const link = el("a",transition?.kind==="agent.revised" ? "Open agent continuation" : active.label,"event-link");
        link.href = `#${active.heading}`;
        link.dataset.focusKey = `review-link-${entry.seq}`;
        link.dataset.taskId = active.taskId;
        link.onclick = event => {
          event.preventDefault();
          document.getElementById(active.heading)?.focus();
        };
        row.append(link);
      } else if (proposal) {
        row.append(historicalReview(proposal));
      } else if (workspaceEvent) {
        row.append(recordedText("View exact workspace proposal",() => workspaceEvidence(workspaceEvent.workspace,workspaceEvent.proposal)));
      } else if (draftEvent) {
        row.append(recordedText("View exact draft",() => modelPrompt(draftEvent.output,"Exact answer draft",false)));
      } else if (transition?.kind==="agent.accepted") {
        agentOutputs.add(taskId);
      } else if (transition?.kind==="model.completed") {
        agentOutputs.delete(taskId);
        row.append(recordedText("View recorded output",() => modelText(transition.output,"Recorded model output")));
      } else if (transition?.kind==="agent.completed") {
        agentOutputs.add(taskId);
        row.append(recordedText("View final answer",() => modelPrompt(transition.output,"Agent final answer",false)));
      } else if (transition?.kind==="agent.intent") {
        const title = agentPromptTitle(transition.turn);
        row.append(recordedText(title,() => modelPrompt(transition.prompt,title)));
      } else if (transition?.kind==="agent.observed") {
        row.append(agentObservation(transition.observation));
      } else if (prompt !== undefined) {
        row.append(transition?.kind==="model.requested" || transition?.kind==="agent.requested" ? modelPrompt(prompt) : el("p",prompt));
      }
      if (transition?.kind==="agent.revised") row.append(agentObservation(transition.observation));
      timeline.append(row);
    }
    execution.append(taskTree(run,cards,models,agentOutputs));
    const journal = el("section","","journal");
    journal.setAttribute("aria-labelledby","event-timeline");
    journal.append(sectionHeading("Event timeline",`${run.events.length} committed`,"event-timeline"),timeline);
    this.replaceChildren(el("small",`RUN  /  ${short(run)}`),head,execution,journal);
    if (focus?.focusKey && focus.taskId) {
      const next = focusByKey(this,focus.focusKey);
      if (next && !next.matches(":disabled")) {
        next.focus({preventScroll:true});
        if (next===focused && next instanceof HTMLTextAreaElement && editorSelection) {
          const {start,end,direction,scroll} = editorSelection;
          next.setSelectionRange(start,end,direction);
          next.scrollTop = scroll;
        }
      } else {
        const id = focus.taskId;
        const heading = focus.focusKey.startsWith(`${reviewHeading(id)}-`) && cards.has(id) ? reviewHeading(id)
          : focus.focusKey.startsWith(`${workspaceHeading(id)}-`) && run.tasks.some(task => task.id===id && (task.phase==="workspace" || task.phase==="apply")) ? workspaceHeading(id)
          : focus.focusKey.startsWith(`${answerHeading(id)}-`) && models.get(id)?.review?.phase==="answer" ? answerHeading(id)
          : focus.focusKey.startsWith(`${modelHeading(id)}-`) && models.has(id) ? modelHeading(id) : taskHeading(id);
        document.getElementById(heading)?.focus({preventScroll:true});
      }
    }
  }
}

class RunInspector extends HTMLElement {
  #runId?: string;

  render(run?: Run) {
    if (this.#runId===run?.id) return;
    this.#runId = run?.id;
    this.replaceChildren();
    if (!run) return;
    const data = run.events[0].payload;
    const meta = el("dl");
    const field = (name: string, value: string) => meta.append(el("dt",name),el("dd",value));
    field("Run ID",run.id);
    field("Started",new Date(run.created).toLocaleString());
    if (data.connector) {
      field("Source",data.connector.source);
      field("Event",data.connector.event);
      field("Delivery ID",data.commandId);
      if (data.connector.callback) field("Callback event",data.connector.callback.event);
    } else field("Operator",data.actor);
    const plan = el("details");
    plan.append(el("summary","Pinned workflow"),el("pre",JSON.stringify(data.plan,null,2)));
    this.append(meta,el("h3","Input"),el("pre",JSON.stringify(data.input,null,2)),plan);
  }
}
customElements.define("run-list",RunList);
customElements.define("approval-card",ApprovalCard);
customElements.define("run-detail",RunDetail);
customElements.define("run-inspector",RunInspector);

state.onList = () => get<RunList>("run-list").render();
state.onRunRead = () => {
  const detail = get<RunDetail>("run-detail");
  detail.updateReviewControls();
  detail.updateModelControls();
  updateModelConfirmation();
};
state.onRun = () => {
  get("#notice").textContent = "";
  get<RunDetail>("run-detail").render(state.current);
  get<RunInspector>("run-inspector").render(state.current);
  updateModelConfirmation();
};
state.onConnection = online => { get("#connection").textContent = online ? "Local server" : "Reconnecting"; };

const accountDialog = get<HTMLDialogElement>("#model-accounts-dialog");
const catalogRefresh = get<HTMLButtonElement>("#model-catalog-refresh");
const modelLoginLink = get<HTMLAnchorElement>("#model-login-link");
get("#model-accounts").onclick = () => accountDialog.showModal();
get("#model-accounts-close").onclick = () => accountDialog.close();
catalogRefresh.onclick = () => { void refreshModelCatalog(); };
accountDialog.onclose = () => {
  if (modelLoginLink.hasAttribute("href")) clearModelLogin();
};
modelLoginLink.onclick = () => {
  // Let the browser follow the link before forgetting the one-time URL.
  setTimeout(() => {
    clearModelLogin();
    if (accountDialog.open) catalogRefresh.focus({preventScroll:true});
  },0);
};

function clearModelLogin() {
  modelLoginLink.removeAttribute("href");
  get("#model-login-next").hidden = true;
}

function renderModelCatalog() {
  catalogRefresh.setAttribute("aria-disabled",String(catalog.busy));
  get("#model-catalog-status").textContent = catalog.message;
  get("#model-catalog-error").textContent = catalog.error;
  const list = get("#model-account-list");
  list.replaceChildren();
  for (const account of catalog.accounts ?? []) {
    const row = el("li","","model-account");
    row.dataset.account = account.account;
    const line = el("div","","model-account-title");
    const title = el("h3",account.account);
    const status = el("span",modelStatuses[account.status],`model-account-status model-${account.status}`);
    line.append(title,status);
    row.append(line,modelEvidence(account));
    if (account.models.length) {
      const models = el("ul","","model-slugs");
      models.setAttribute("aria-label",`Allowed models: ${account.account}`);
      models.setAttribute("role","list");
      for (const name of account.models) {
        const item = el("li");
        appendModelName(item,account,name);
        models.append(item);
        const grant = workspaceGrant(account,name);
        if (grant) item.append(recordedText("Workspace grant",() => workspaceScope(grant)));
      }
      row.append(models);
    }
    if (account.mode==="chatgpt" && account.status!=="disabled") {
      const actions = el("div","","model-account-actions");
      for (const [action,label] of [["login","Sign in with ChatGPT"],["logout","Sign out of ChatGPT"]] as const) {
        const button = el("button",label);
        button.type = "button";
        button.dataset.modelAction = action;
        button.ariaLabel = `${label}: ${account.account}`;
        button.onclick = () => { void changeModelAccount(account,action); };
        actions.append(button);
      }
      row.append(actions);
    }
    list.append(row);
  }
  get<RunDetail>("run-detail").updateModelControls();
  updateModelConfirmation();
}

async function refreshModelCatalog() {
  if (catalog.busy) return;
  clearModelLogin();
  catalog.accounts = undefined;
  catalog.busy = true;
  catalog.message = "Refreshing configured accounts…";
  catalog.error = "";
  renderModelCatalog();
  try {
    const accounts = await request<ModelAccount[]>("models");
    catalog.accounts = accounts;
    catalog.message = accounts.length
      ? `${accounts.length} configured ${accounts.length===1 ? "account" : "accounts"}`
      : "No model accounts are configured on this server.";
  } catch (error) {
    catalog.message = "Catalog not available.";
    catalog.error = error instanceof Error ? error.message : "Could not load model accounts.";
  } finally {
    catalog.busy = false;
    renderModelCatalog();
  }
}

async function changeModelAccount(account: ModelAccount, action: "login" | "logout") {
  if (catalog.busy || !catalog.accounts?.includes(account)) return;
  const login = action==="login";
  const body = JSON.stringify({account:account.account});
  clearModelLogin();
  catalog.accounts = undefined;
  catalog.busy = true;
  catalog.message = login ? "Preparing ChatGPT sign-in…" : "Signing out of ChatGPT…";
  catalog.error = "";
  renderModelCatalog();
  catalogRefresh.focus();
  try {
    if (login) {
      const result = await request<{url: string}>("models/login",body);
      const url = new URL(result.url);
      if (url.origin!=="https://auth.openai.com" || url.pathname!=="/api/accounts/authorize" || url.username || url.password) {
        throw Error("The server returned an unexpected ChatGPT sign-in address.");
      }
      catalog.message = "Refresh the catalog after completing ChatGPT sign-in.";
      if (accountDialog.open) {
        modelLoginLink.href = url.href;
        get("#model-login-next").hidden = false;
        modelLoginLink.focus();
      }
    } else {
      await request("models/logout",body);
      catalog.message = "Signed out. Refresh the catalog to check account access.";
    }
  } catch (error) {
    catalog.message = "Account access has not been verified. Refresh the catalog.";
    catalog.error = error instanceof Error ? error.message : "Could not change the ChatGPT account.";
  } finally {
    catalog.busy = false;
    renderModelCatalog();
  }
}

const modelConfirm = get<HTMLDialogElement>("#model-confirm");
const modelConfirmBack = get<HTMLButtonElement>("#model-confirm-back");
const modelConfirmSubmit = get<HTMLButtonElement>("#model-confirm-submit");
const modelConfirmError = get("#model-confirm-error");
let modelConfirmation: {runId: string; taskId: string; model: ModelProposal; account: ModelAccount} | undefined;
let modelSubmitting = false;
let modelConfirmationFailed = false;

function updateModelConfirmation() {
  if (!modelConfirm.open || !modelConfirmation) return;
  const {runId,taskId,model,account} = modelConfirmation;
  const current = Boolean(catalog.accounts?.includes(account)) && modelIsCurrent(runId,taskId,model);
  modelConfirmSubmit.disabled = modelSubmitting || modelConfirmationFailed || !current;
  if (!current && !modelSubmitting && !modelConfirmationFailed && state.runRead==="ready") {
    modelConfirmError.textContent = "The proposal or account changed. Return to the task to review the current request.";
    modelConfirmationFailed = true;
  }
}

function confirmModel(run: Run, task: Task, model: ModelProposal, account: ModelAccount) {
  const previous = modelAttempts.get(modelKey(run.id,task.id));
  const fromReview = run.events.some(entry => entry.seq===model.seq && entry.type==="task.transition" && entry.payload.kind==="agent.revised");
  const retry = previous?.seq===model.seq || (!!model.binding && !fromReview);
  modelConfirmation = {runId:run.id,taskId:task.id,model,account};
  modelConfirmationFailed = false;
  const agent = model.agent;
  const title = get("#model-confirm-title");
  const description = get("#model-confirm-description");
  const evidence = get("#model-confirm-evidence");
  const warning = get("#model-confirm-warning");
  if (agent) {
    const remaining = agent.maxTurns - agent.turn + 1;
    const calls = `${remaining} model ${remaining===1 ? "call" : "calls"}`;
    title.textContent = retry || fromReview ? "Authorize agent continuation?" : "Authorize bounded agent?";
    const grant = agent.tools.some(tool => Object.hasOwn(workspaceTools,tool)) ? workspaceGrant(account,model.model) : undefined;
    const hasFeedback = agent.history.some(observation => observation.feedback!==undefined);
    const disclosure = hasFeedback
      ? " This authorization sends the returned drafts or workspace requests and their recorded operator feedback as part of the shown prompt."
      : "";
    const finish = agent.reviewFinal
      ? " A final answer is held for review; the workflow continues only if you accept it."
      : " The agent stops when it gives a final answer, reaches its turn limit, is cancelled, or cannot continue.";
    description.textContent = `Authorize up to ${calls} using only the account and model below. TukTuk starts with the exact prompt shown. The model can use only the listed tools; later prompts include recorded tool input and results.${disclosure}${grant ? " Workspace access is limited to the grant shown. An edit or check pauses the agent for a separate decision." : ""}${finish}`;
    const promptTitle = agentPromptTitle(agent.turn);
    evidence.replaceChildren(modelEvidence(account,model.model),agentScope(agent),...(grant ? [workspaceScope(grant)] : []),el("h3",promptTitle),modelPrompt(model.prompt,promptTitle));
    const history = hasFeedback && agentHistory(agent);
    if (history) evidence.append(history);
    warning.textContent = model.warning || (retry
      ? "The previous authorization may have taken effect. Check the task before authorizing continuation. Model calls that already ran may have incurred usage or charges."
      : "");
    modelConfirmSubmit.textContent = `Authorize up to ${calls}`;
  } else {
    title.textContent = retry ? "Authorize another attempt?" : "Authorize model request?";
    description.textContent = "Authorize one request to the destination below. Only the exact prompt shown is sent; no tools or workflow input are shared.";
    evidence.replaceChildren(modelEvidence(account,model.model),el("h3","Exact prompt"),modelPrompt(model.prompt));
    warning.textContent = retry
      ? "The previous request may have run. Another attempt may bill you twice. TukTuk will only use the original account access."
      : "";
    modelConfirmSubmit.textContent = retry ? "Authorize retry" : "Authorize one request";
  }
  warning.hidden = !warning.textContent;
  modelConfirmError.textContent = "";
  modelConfirmSubmit.className = retry ? "danger-solid" : "primary";
  modelConfirm.showModal();
  updateModelConfirmation();
}

modelConfirmBack.onclick = () => modelConfirm.close();
modelConfirm.oncancel = event => {
  if (modelSubmitting) event.preventDefault();
};
modelConfirm.onclose = () => {
  const previous = modelConfirmation;
  modelConfirmation = undefined;
  get("#model-confirm-evidence").replaceChildren();
  if (state.current?.id!==previous?.runId || !previous) return;
  const detail = get("run-detail");
  const proposal = document.getElementById(workspaceHeading(previous.taskId)) ?? document.getElementById(answerHeading(previous.taskId));
  if (proposal) {
    proposal.focus({preventScroll:true});
    proposal.scrollIntoView({block:"start"});
    return;
  }
  const heading = modelHeading(previous.taskId);
  const button = focusByKey(detail,`${heading}-review`);
  if (button && !button.matches(":disabled")) button.focus({preventScroll:true});
  else restoreTaskFocus(detail,heading,previous.taskId);
};
modelConfirmSubmit.onclick = async () => {
  updateModelConfirmation();
  if (!modelConfirmation || modelConfirmSubmit.disabled) return;
  const {runId,taskId,model,account} = modelConfirmation;
  const key = modelKey(runId,taskId);
  const previous = modelAttempts.get(key);
  if (previous?.busy) return;
  // A lost browser response for the same proposal reuses its command, not a new dispatch.
  const workspace = model.agent?.tools.some(tool => Object.hasOwn(workspaceTools,tool)) ? workspaceGrant(account,model.model)?.id : undefined;
  const attempt = previous?.seq===model.seq ? previous : {seq:model.seq,binding:account.binding,workspace,commandId:crypto.randomUUID(),busy:false};
  if (attempt.binding!==account.binding || attempt.workspace!==workspace || (model.binding && model.binding!==account.binding)) {
    modelConfirmationFailed = true;
    modelConfirmError.textContent = "The original account access is no longer current.";
    updateModelConfirmation();
    return;
  }
  attempt.busy = modelSubmitting = modelConfirmBack.disabled = true;
  modelAttempts.set(key,attempt);
  modelConfirmSubmit.textContent = "Waiting for server…";
  updateModelConfirmation();
  const detail = get<RunDetail>("run-detail");
  detail.updateModelControls();
  let refreshRequired = false;
  try {
    refreshRequired = Boolean(await authorizeModel(runId,taskId,model,attempt.binding,attempt.commandId,attempt.workspace));
    modelAttempts.delete(key);
    modelConfirm.close();
  } catch (error) {
    if (!(error instanceof UnconfirmedModel)) modelAttempts.delete(key);
    refreshRequired = true;
    modelConfirmationFailed = true;
    modelConfirmError.textContent = error instanceof Error ? error.message : "Could not confirm the model request.";
  } finally {
    attempt.busy = modelSubmitting = modelConfirmBack.disabled = false;
    if (refreshRequired && catalog.accounts?.includes(account)) {
      catalog.accounts = undefined;
      catalog.message = "Previous catalog cleared. Refresh to verify current account access.";
      renderModelCatalog();
    } else {
      detail.updateModelControls();
      updateModelConfirmation();
    }
    if (modelConfirm.open) modelConfirmBack.focus();
  }
};

const dialog = get<HTMLDialogElement>("#start-dialog");
const cancelDialog = el("dialog","","cancel-dialog");
cancelDialog.setAttribute("aria-labelledby","cancel-task-title");
cancelDialog.setAttribute("aria-describedby","cancel-task-description");
const cancelForm = el("form");
const cancelTitle = el("h2","Cancel task?");
cancelTitle.id = "cancel-task-title";
const cancelDescription = el("p");
cancelDescription.id = "cancel-task-description";
const cancelError = el("p");
cancelError.setAttribute("role","alert");
const cancelActions = el("footer");
const keepTask = el("button","Keep task");
keepTask.type = "button";
keepTask.autofocus = true;
const confirmCancel = el("button","Cancel task","danger-solid");
confirmCancel.type = "submit";
cancelActions.append(keepTask,confirmCancel);
cancelForm.append(cancelTitle,cancelDescription,cancelError,cancelActions);
cancelDialog.append(cancelForm);
document.body.append(cancelDialog);
keepTask.onclick = () => cancelDialog.close();
cancelDialog.oncancel = event => {
  if (confirmCancel.disabled) event.preventDefault();
};

function confirmCancellation(run: Run, task: Task) {
  cancelDescription.textContent = task.parentId
    ? `This requests a stop for ${task.id} and any work it owns. The parent’s join may advance or cancel other tasks.`
    : "This requests a stop for this run and all of its remaining tasks.";
  cancelDescription.textContent += " Cleanup waits for unresolved effects. This cannot be undone.";
  cancelError.textContent = "";
  cancelDialog.onclose = () => {
    if (state.current?.id===run.id) restoreTaskFocus(get("run-detail"),`cancel-${task.id}`,task.id);
  };
  cancelForm.onsubmit = async event => {
    event.preventDefault();
    if (confirmCancel.disabled) return;
    keepTask.disabled = confirmCancel.disabled = true;
    try {
      await cancelTask(run,task.id);
      cancelDialog.close();
    } catch(error) {
      cancelError.textContent = error instanceof Error ? error.message : "Could not cancel task.";
    } finally {
      keepTask.disabled = confirmCancel.disabled = false;
      if (cancelDialog.open) keepTask.focus();
    }
  };
  cancelDialog.showModal();
}

const resolutionDialog = el("dialog","","resolution-dialog");
resolutionDialog.setAttribute("aria-labelledby","resolve-title");
resolutionDialog.setAttribute("aria-describedby","resolve-intent resolve-description");
const resolutionTitle = el("h2");
resolutionTitle.id = "resolve-title";
const resolutionIntent = el("p","","resolution-intent");
resolutionIntent.id = "resolve-intent";
const resolutionDescription = el("p");
resolutionDescription.id = "resolve-description";
const resolutionError = el("p");
resolutionError.setAttribute("role","alert");
const resolutionActions = el("footer");
const backToEvidence = el("button","Back to evidence");
backToEvidence.type = "button";
backToEvidence.autofocus = true;
const confirmOutcome = el("button");
confirmOutcome.type = "button";
resolutionActions.append(backToEvidence,confirmOutcome);
resolutionDialog.append(resolutionTitle,resolutionIntent,resolutionDescription,resolutionError,resolutionActions);
document.body.append(resolutionDialog);
backToEvidence.onclick = () => resolutionDialog.close();
resolutionDialog.oncancel = event => {
  if (backToEvidence.disabled) event.preventDefault();
};

function confirmResolution(run: Run, task: EffectTask, resolution: Resolution) {
  const applied = resolution==="applied";
  const choice = resolutionChoices[resolution];
  resolutionTitle.textContent = `Mark effect ${choice}?`;
  resolutionIntent.textContent = `${task.effect.action} · ${taskName(run,task.id)} · Intent #${task.intentSeq}`;
  resolutionDescription.textContent = applied
    ? "Confirm only if you verified that the receiver applied this effect. The workflow can continue unless it is stopping. TukTuk will not resend the effect."
    : "Confirm only if you verified that the receiver did not apply this effect. This fails the task without resending the effect.";
  resolutionError.textContent = "";
  confirmOutcome.className = applied ? "primary" : "danger-solid";
  confirmOutcome.textContent = `Confirm ${choice}`;
  confirmOutcome.disabled = false;
  resolutionDialog.onclose = () => {
    if (state.current?.id===run.id) restoreTaskFocus(get("run-detail"),resolutionKey(task,resolution),task.id);
  };
  confirmOutcome.onclick = async () => {
    confirmOutcome.disabled = true;
    const current = state.current;
    if (current?.id !== run.id || !current.tasks.some(t => t.id===task.id && t.phase==="reconcile" && t.intentSeq===task.intentSeq)) {
      resolutionError.textContent = "This intent is no longer awaiting resolution. Check the current task.";
      backToEvidence.focus();
      return;
    }
    backToEvidence.disabled = true;
    try {
      await resolveEffect(current,task.id,task.intentSeq,resolution);
      resolutionDialog.close();
    } catch (error) {
      const message = error instanceof Error ? error.message : "Could not confirm the resolution was recorded.";
      resolutionError.textContent = `${message} Check the current task before trying again.`;
      if (state.current?.id===run.id) void select(run.id).catch(() => state.onConnection(false));
    } finally {
      backToEvidence.disabled = false;
      if (resolutionDialog.open) backToEvidence.focus();
    }
  };
  resolutionDialog.showModal();
}

const plans = get<HTMLSelectElement>("#plan");
const formError = get("#start [role=alert]");
const submit = get<HTMLButtonElement>("#submit");
const startInput = get<HTMLTextAreaElement>("#input");
const cancelStart = get<HTMLButtonElement>("#cancel");
let startAttempt: {planId: string; input: string; commandId: string} | undefined;
let startUnconfirmed = false;
get("#new-run").onclick = async () => {
  try {
    const ids = await request<string[]>("plans");
    plans.replaceChildren(...ids.map(id => new Option(id,id)));
    submit.disabled = !ids.length;
    formError.textContent = ids.length ? "" : "Add a valid JSON plan to your workflows directory first.";
    dialog.showModal();
  } catch(error) { notice(error); }
};
cancelStart.onclick = () => dialog.close();
dialog.oncancel = event => {
  if (cancelStart.disabled) event.preventDefault();
};
dialog.onclose = () => {
  startAttempt = undefined;
  startUnconfirmed = plans.disabled = startInput.readOnly = false;
  submit.textContent = "Start run";
};
get<HTMLFormElement>("#start").onsubmit = async event => {
  event.preventDefault();
  if (submit.disabled) return;
  const planId = plans.value;
  const input = startInput.value;
  if (startAttempt?.planId !== planId || startAttempt.input !== input) {
    startAttempt = {planId,input,commandId:crypto.randomUUID()};
  }
  submit.disabled = cancelStart.disabled = plans.disabled = startInput.readOnly = true;
  formError.textContent = "";
  let runId: string;
  try {
    runId = await start(planId,input,startAttempt.commandId);
  } catch (error) {
    startUnconfirmed ||= error instanceof UnconfirmedStart;
    const message = error instanceof Error ? error.message : "Could not start the run.";
    formError.textContent = startUnconfirmed
      ? `${message} The run may already have started. Retry this start, or close the form and check Run history. Closing does not cancel the run.`
      : message;
    return;
  } finally {
    submit.disabled = cancelStart.disabled = false;
    plans.disabled = startInput.readOnly = startUnconfirmed;
    submit.textContent = startUnconfirmed ? "Retry start" : "Start run";
  }
  dialog.close();
  const updates = await Promise.allSettled([select(runId),refresh()]);
  if (updates.some(update => update.status==="rejected")) {
    state.onConnection(false);
    notice(Error(`Run #${runId.slice(0,8)} started, but the console could not refresh. Check Run history when the connection returns.`));
  }
};
async function setupUI() {
  const layout = await subscribeUI(widgets => {
    get("#widgets").replaceChildren(...widgets.map(widget => {
      const section = el("section");
      section.append(el("h3",widget.title),el("p",widget.text));
      return section;
    }));
  });
  const narrow = matchMedia("(max-width:980px)");
  let mobileOpen = false;
  const theme = get<HTMLButtonElement>("#theme");
  const inspect = get<HTMLButtonElement>("#inspect");
  function apply() {
    document.documentElement.classList.toggle("dark",layout.theme==="dark");
    get("#workspace").classList.toggle("toggle",narrow.matches ? mobileOpen : !layout.inspectorOpen);
    inspect.setAttribute("aria-expanded",String(narrow.matches ? mobileOpen : layout.inspectorOpen));
  }
  async function save() {
    theme.disabled = inspect.disabled = true;
    try { await request("ui/layout",JSON.stringify(layout),"PUT"); }
    catch (error) { notice(error); }
    finally { theme.disabled = inspect.disabled = false; }
  }
  theme.onclick = () => {
    layout.theme = layout.theme==="light" ? "dark" : "light";
    apply();
    void save();
  };
  inspect.onclick = () => {
    if (narrow.matches) mobileOpen = !mobileOpen;
    else layout.inspectorOpen = !layout.inspectorOpen;
    apply();
    if (!narrow.matches) void save();
  };
  narrow.onchange = () => { mobileOpen = false; apply(); };
  apply();
}

const login = document.querySelector<HTMLFormElement>("#login")!;
login.onsubmit = async event => {
  event.preventDefault();
  const input = document.querySelector<HTMLInputElement>("#code")!;
  const body = JSON.stringify({code: input.value});
  input.value = "";
  try {
    await request("login",body);
    location.reload();
  } catch { login.querySelector("[role=alert]")!.textContent = "Login failed. Check the code and try again."; }
};

async function init() {
  try {
    await refresh();
    await setupUI();
    get("#workspace").hidden = false;
    if (state.runs.length) await select(state.runs[0].id);
    else state.onRun();
    setInterval(() => refresh().then(() => {
      if (!state.current && state.runs.length) return select(state.runs[0].id);
    }).catch(() => state.onConnection(false)),4000);
  } catch {
    login.hidden = false;
    get("#code").focus();
  }
}
void init();
