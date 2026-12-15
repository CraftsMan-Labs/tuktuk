import { state, request, select, refresh, start, UnconfirmedStart, decide, cancelTask, resolveEffect, subscribeUI, type Approval, type Run, type Summary, type Entry, type Status, type Task, type Join, type Resolution } from "./state.js";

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
const resolutionKey = (task: EffectTask, resolution: Resolution) => `resolve-${task.id}-${task.intentSeq}-${resolution}`;
const resolutionChoices: Record<Resolution, string> = {applied:"applied",notApplied:"not applied"};

function runBadge(run: Summary, current?: Run) {
  if (run.status==="pending" && current?.id===run.id) {
    if (current.tasks.some(task => task.phase==="reconcile")) return badge("pending","Awaiting effect resolution");
    if (current.tasks.some(task => task.approval)) return badge("pending","Awaiting approval");
  }
  return badge(run.status);
}

function taskBadge(task: Task) {
  switch (task.state) {
    case "pending": return el("span","Runnable","status running");
    case "waiting":
      switch (task.phase) {
        case "join": return el("span","Waiting for join","status waiting");
        case "effect": return el("span","Awaiting effect confirmation","status waiting");
        case "reconcile": return badge("pending","Awaiting effect resolution");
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
      compact.add(new Option(`${short(run)} · ${run.planId}`,run.id,false,run.id===current?.id));
      const button = el("button");
      button.dataset.focusKey = run.id;
      button.setAttribute("aria-current", String(run.id===current?.id));
      button.onclick = () => select(run.id).catch(notice);
      const title = el("b",run.planId);
      title.append(el("time",new Date(run.created).toLocaleTimeString([], {hour:"2-digit",minute:"2-digit"})));
      const sub = el("span");
      sub.append(el("code",short(run)),runBadge(run,current));
      button.append(title,sub);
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

function effectCard(run: Run, task: EffectTask) {
  const {effect,intentSeq} = task;
  const needsReview = task.phase==="reconcile";
  const panel = el("section","",needsReview ? "task-effect effect-review" : "task-effect");
  const heading = el("h4",needsReview ? "Effect outcome uncertain" : "Effect intent recorded");
  heading.id = effectHeading(task.id);
  heading.tabIndex = -1;
  heading.dataset.focusKey = heading.id;
  heading.dataset.taskId = task.id;
  panel.setAttribute("aria-labelledby",heading.id);
  panel.append(heading,el("p", needsReview
    ? "TukTuk could not confirm the receiver’s outcome. Check the receiver using the evidence below before recording a resolution."
    : "TukTuk has recorded the intent and is waiting for confirmation from the receiver."));
  const evidence = el("dl","","effect-evidence");
  function field(label: string, value: HTMLElement, wide = false) {
    const row = el("div","",wide ? "effect-evidence-wide" : "");
    const term = el("dd");
    term.append(value);
    row.append(el("dt",label),term);
    evidence.append(row);
  }
  field("Action",el("code",effect.action));
  field("Strategy",el("code",effect.target.strategy));
  field("Journal intent",el("code",`#${intentSeq}`));
  if (effect.target.strategy==="idempotent") field("Deduplication window",el("code",`${effect.target.ttlSeconds}s`));
  field("Intent recorded",dateTime(effect.createdAt),true);
  field("Receiver",el("code",effect.target.url),true);
  field("Effect key",el("code",effect.key),true);
  field("Body SHA-256",el("code",effect.digest),true);
  panel.append(evidence);
  if (needsReview) {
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

function describe(run: Run, entry: Entry): [title: string, detail: string | string[], prompt?: string] {
  const {type,payload:p} = entry;
  switch (type) {
    case "run.created": return ["Run started", `Submitted by ${p.actor}`];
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
          const {name,key,version,digest,actor,commandId,receivedAt} = p.signal;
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
        case "effect.intent":
          return ["Effect intent recorded",[
            `${p.effect.action} · ${p.effect.target.strategy} · Intent #${entry.seq}`,
            `Receiver: ${p.effect.target.url} · Recorded at ${p.effect.createdAt}`,
          ]];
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
      if (p.kind==="failed") return "failed";
      if (p.kind==="effect.resolved") return p.resolution==="applied" ? "completed" : "failed";
      if (p.kind==="effect.accepted") return "completed";
      if (p.to.state==="waiting") return p.to.phase==="approval" || p.to.phase==="reconcile" ? "pending" : "waiting";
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

function taskTree(run: Run, reviews: Map<number,Task>) {
  const tasks = new Map(run.tasks.map(task => [task.id,task]));
  const owned = new Map<string,Task[]>();
  for (const task of run.tasks) {
    if (task.parentId) {
      const children = owned.get(task.parentId);
      if (children) children.push(task);
      else owned.set(task.parentId,[task]);
    }
    if (task.approval) reviews.set(task.approval.approvalSeq,task);
    if (hasEffect(task) && task.phase==="reconcile") reviews.set(task.intentSeq,task);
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
    if (hasEffect(task)) card.append(effectCard(run,task));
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

  render(run?: Run) {
    if (!run) {
      this.#runId = undefined;
      this.replaceChildren(el("small","WORKFLOWS"),el("h1","No runs yet"),el("p","Choose New run to submit a workflow and inspect its decisions here."));
      return;
    }
    const focused = document.activeElement;
    const focus = this.#runId===run.id && focused instanceof HTMLElement && this.contains(focused) ? focused.dataset : undefined;
    this.#runId = run.id;
    const head = el("div","","heading");
    head.append(el("h1",run.planId),runBadge(run,run));

    const reviews = new Map<number,Task>();
    const execution = el("section","","execution");
    execution.setAttribute("aria-labelledby","task-hierarchy");
    const settled = run.tasks.reduce((count,task) => count+Number(terminal(task)),0);
    execution.append(sectionHeading("Task hierarchy",`${settled} / ${run.tasks.length} settled`,"task-hierarchy"),taskTree(run,reviews));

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
      const intentSeq = entry.type==="task.transition" && entry.payload.kind==="effect.uncertain" ? entry.payload.intentSeq : undefined;
      const uncertain = intentSeq !== undefined;
      const approval = entry.type==="approval.requested" ||
        (entry.type==="task.transition" && entry.payload.kind==="approval.requested");
      const active = uncertain ? reviews.get(intentSeq) : approval ? reviews.get(entry.seq) : undefined;
      if (active) {
        const link = el("a",uncertain ? "Review effect outcome" : "Open task approval","event-link");
        const heading = uncertain ? effectHeading(active.id) : taskHeading(active.id);
        link.href = `#${heading}`;
        link.dataset.focusKey = `review-link-${entry.seq}`;
        link.dataset.taskId = active.id;
        link.onclick = event => {
          event.preventDefault();
          document.getElementById(heading)?.focus();
        };
        row.append(link);
      } else if (prompt !== undefined) {
        row.append(el("p",prompt));
      }
      timeline.append(row);
    }
    const journal = el("section","","journal");
    journal.setAttribute("aria-labelledby","event-timeline");
    journal.append(sectionHeading("Event timeline",`${run.events.length} committed`,"event-timeline"),timeline);
    this.replaceChildren(el("small",`RUN  /  ${short(run)}`),head,execution,journal);
    if (focus?.focusKey && focus.taskId) restoreTaskFocus(this,focus.focusKey,focus.taskId);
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
    for (const [name,value] of [["Run ID",run.id],["Started",new Date(run.created).toLocaleString()],["Operator",data.actor]]) {
      meta.append(el("dt",name),el("dd",value));
    }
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
state.onRun = () => {
  get("#notice").textContent = "";
  get<RunDetail>("run-detail").render(state.current);
  get<RunInspector>("run-inspector").render(state.current);
};
state.onConnection = online => { get("#connection").textContent = online ? "Local server" : "Reconnecting"; };

const dialog = get<HTMLDialogElement>("dialog");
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
    setInterval(() => refresh().catch(() => state.onConnection(false)),4000);
  } catch {
    login.hidden = false;
    get("#code").focus();
  }
}
void init();
