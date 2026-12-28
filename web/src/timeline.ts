import { readRunEvents, safeSequence, timelineLimit, type Entry, type Review, type Run } from "./state.js";
import { adapterNames, agentObservation, agentPromptTitle, el, joinLabels, labels, modelPrompt, modelText,
  recordedText, resolutionChoices, reviewEvidence, sectionHeading, taskName, workspaceEvidence } from "./presentation.js";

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
export interface EventLink { taskId: string; heading: string; label: string }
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
          if (p.expiredAt) return ["Execution deadline reached",`Stop recorded at ${p.expiredAt}`];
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
          return [`Workspace ${p.proposal.check ? "check" : p.proposal.wholeFile ? "write" : "edit"} proposed`, `Turn ${p.turn} · Workspace: ${p.workspace}`];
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
          const title = tool==="edit_file" || tool==="edit" ? "Workspace edit applied"
            : tool==="write" ? "Workspace file replaced"
            : tool==="run_check" ? `Workspace ${p.observation.result==="check passed" ? "check passed" : "check failed"}`
            : "Agent tool observation recorded";
          const source = p.intentSeq ? ` · Intent #${p.intentSeq}` : "";
          return [title,`Turn ${p.turn}${source}`];
        }
        case "agent.find":
          return ["Private local search requested",`Turn ${p.turn} · No search has run`];
        case "agent.find_decided":
          return [p.decision==="reject" ? "Local search declined" : "Local search approved",`Review #${p.approvalSeq} · Decision by ${p.actor}`];
        case "agent.find_finished":
          return [p.resolution==="private" ? "Private local search finished" : "Private local search incomplete","Paths are not recorded."];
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
      if (p.kind==="agent.find_decided") return p.decision==="reject" ? "rejected" : "waiting";
      if (p.kind==="agent.find_finished") return p.resolution==="private" ? "completed" : "pending";
      if (p.kind==="agent.accepted") return "completed";
      if (p.kind==="agent.proposed" || p.kind==="agent.drafted" || p.kind==="agent.revised" || p.kind==="agent.find") return "pending";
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

function eventLink(entry: Entry, links: ReadonlyMap<number,EventLink>) {
  if (entry.type==="approval.requested") return links.get(entry.seq);
  if (entry.type!=="task.transition") return;
  switch (entry.payload.kind) {
    case "effect.uncertain": return links.get(entry.payload.intentSeq);
    case "approval.requested": case "review.requested": case "review.edited": case "review.invalidated":
    case "model.requested": case "model.paused": case "model.uncertain":
    case "agent.requested": case "agent.paused": case "agent.uncertain":
    case "agent.proposed": case "agent.drafted": case "agent.revised": case "agent.find": return links.get(entry.seq);
  }
}

function eventRow(run: Run, entry: Entry, active: EventLink | undefined) {
  const [title,detail,prompt] = describe(run,entry);
  const transition = entry.type==="task.transition" ? entry.payload : undefined;
  const taskId = transition?.taskId ?? run.id;
  const row = el("li","",`event ${eventTone(entry)}`);
  const seq = el("code",String(entry.seq).padStart(2,"0"),"event-seq");
  seq.ariaLabel = `Event ${entry.seq}`;
  const summary = el("div","","event-head");
  summary.append(el("b",title),el("span",taskName(run,taskId),"event-task"));
  row.append(seq,summary);
  for (const line of typeof detail==="string" ? [detail] : detail) row.append(el("p",line));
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
  } else {
    switch (transition?.kind) {
      case "review.requested": case "review.edited": case "review.invalidated":
        row.append(historicalReview(transition.review));
        break;
      case "agent.proposed":
        row.append(recordedText("View exact workspace proposal",() => workspaceEvidence(transition.workspace,transition.proposal)));
        break;
      case "agent.drafted":
        row.append(recordedText("View exact draft",() => modelPrompt(transition.output,"Exact answer draft",false)));
        break;
      case "model.completed":
        row.append(recordedText("View recorded output",() => modelText(transition.output,"Recorded model output")));
        break;
      case "agent.completed":
        row.append(recordedText("View final answer",() => modelPrompt(transition.output,"Agent final answer",false)));
        break;
      case "agent.intent": {
        const title = agentPromptTitle(transition.turn);
        row.append(recordedText(title,() => modelPrompt(transition.prompt,title)));
        break;
      }
      case "agent.observed":
        row.append(agentObservation(transition.observation));
        break;
      default:
        if (prompt!==undefined) row.append(transition?.kind==="model.requested" || transition?.kind==="agent.requested"
          ? modelPrompt(prompt) : el("p",prompt));
    }
  }
  if (transition?.kind==="agent.revised") row.append(agentObservation(transition.observation));
  return row;
}

export class Timeline {
  readonly element = el("section","","journal");
  #heading = sectionHeading("Event timeline","","event-timeline");
  #pages = el("nav","","history-pages");
  #range = el("p");
  #error = el("p");
  #older = el("button","Older events");
  #newer = el("button","Newer events");
  #latest = el("button","Latest events");
  #list = el("ol","","timeline");
  #rows = new Map<number,{row: HTMLLIElement; link?: EventLink}>();
  #run: Run;
  #links: ReadonlyMap<number,EventLink>;
  #page?: Entry[];
  #read?: AbortController;

  constructor(run: Run, links: ReadonlyMap<number,EventLink>) {
    this.#run = run;
    this.#links = links;
    this.element.setAttribute("aria-labelledby","event-timeline");
    this.#list.setAttribute("role","list");
    this.#pages.setAttribute("aria-label","Event history pages");
    this.#range.setAttribute("role","status");
    this.#error.setAttribute("role","alert");
    for (const button of [this.#older,this.#newer,this.#latest]) button.type = "button";
    this.#pages.append(this.#range,this.#older,this.#newer,this.#latest,this.#error);
    this.element.append(this.#heading,this.#pages,this.#list);
    this.#older.onclick = () => {
      if (this.#read) return;
      const end = (this.#page ?? this.#run.recent)[0].seq-1;
      if (end>0) void this.#load(Math.max(0,end-timelineLimit),Math.min(end,timelineLimit));
    };
    this.#newer.onclick = () => {
      if (this.#read || !this.#page) return;
      const after = this.#page[this.#page.length-1].seq;
      const limit = Math.min(timelineLimit,this.#run.recent[0].seq-1-after);
      if (limit>0) void this.#load(after,limit);
      else this.#showLatest();
    };
    this.#latest.onclick = () => { if (!this.#read) this.#showLatest(); };
    this.#draw();
  }

  dispose() { this.#read?.abort(); }

  update(run: Run, links: ReadonlyMap<number,EventLink>) {
    this.#run = run;
    this.#links = links;
    this.#draw();
  }

  async #load(after: number, limit: number) {
    const read = new AbortController();
    this.#read = read;
    this.#error.textContent = "";
    this.#draw();
    try {
      this.#page = await readRunEvents(this.#run.id,after,limit,read.signal);
    } catch (error) {
      if (!read.signal.aborted) this.#error.textContent = error instanceof Error ? error.message : "Event history could not be loaded.";
    } finally {
      this.#read = undefined;
      if (!read.signal.aborted) this.#draw();
    }
  }

  #showLatest() {
    const focus = this.#pages.contains(document.activeElement);
    this.#page = undefined;
    this.#error.textContent = "";
    this.#draw();
    if (focus) this.#older.focus({preventScroll:true});
  }

  #draw() {
    const entries = this.#page ?? this.#run.recent;
    const start = entries[0].seq;
    const end = entries[entries.length-1].seq;
    const note = `${this.#run.lastSeq} committed`;
    if (this.#heading.lastElementChild!.textContent!==note) this.#heading.lastElementChild!.textContent = note;
    this.#pages.hidden = this.#run.lastSeq<=timelineLimit;
    const range = `Showing events ${start}–${end}`;
    if (this.#range.textContent!==range) this.#range.textContent = range;
    this.#older.setAttribute("aria-disabled",String(Boolean(this.#read) || start===1));
    for (const button of [this.#newer,this.#latest]) {
      button.hidden = !this.#page;
      button.setAttribute("aria-disabled",String(Boolean(this.#read)));
    }
    for (const [seq,{row}] of this.#rows) {
      if (seq>=start && seq<=end) continue;
      row.remove();
      this.#rows.delete(seq);
    }
    let previous: HTMLLIElement | undefined;
    for (const entry of entries) {
      const link = eventLink(entry,this.#links);
      let row = this.#rows.get(entry.seq);
      if (!row || row.link?.heading!==link?.heading || row.link?.label!==link?.label || row.link?.taskId!==link?.taskId) {
        const next = eventRow(this.#run,entry,link);
        row?.row.replaceWith(next);
        row = {row:next,link};
        this.#rows.set(entry.seq,row);
      }
      const before = previous ? previous.nextElementSibling : this.#list.firstElementChild;
      if (row.row!==before) this.#list.insertBefore(row.row,before);
      previous = row.row;
    }
  }
}
