import type { Join, Observation, Resolution, Review, Run, Status, WorkspaceCheck, WorkspaceProposal } from "./state.js";

export { el, labels, joinLabels, taskName, resolutionChoices, adapterNames, evidenceField, reviewEvidence, literalCode,
  modelText, modelPrompt, checkEvidence, workspaceEvidence, agentObservation, agentPromptTitle, recordedText, sectionHeading };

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

const taskName = (run: Run, id: string) => id===run.id ? "Root task" : id;
const resolutionChoices: Record<Resolution, string> = {applied:"applied",notApplied:"not applied"};
const adapterNames = {salesforce:"Salesforce",github:"GitHub",generic:"API"};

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

function checkEvidence(list: HTMLDListElement, check: WorkspaceCheck) {
  evidenceField(list,"Checker executable",literalCode(check.path),true);
  const args = `[${(check.args ?? []).map(quotedText).join(", ")}]`;
  evidenceField(list,"Fixed arguments (JSON array)",modelText(args,"Exact checker arguments as a JSON array"),true);
  evidenceField(list,"Executable SHA-256",el("code",check.sha256),true);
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
      [proposal.wholeFile ? "Entire current file" : "Exact old text",proposal.old ?? "","old"],
      [proposal.wholeFile ? "Entire replacement file" : "Exact replacement text",proposal.new ?? "","new"],
    ] as const) {
      const part = el("div","",`workspace-${kind}`);
      part.append(el("h5",label));
      if (proposal.wholeFile && !value) {
        part.append(el("p",kind==="new" ? "This will empty the file." : "The file is empty.","model-guidance"));
      } else if (kind==="new" && !value) {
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

function agentObservation({tool,input,result,feedback,callId}: Observation) {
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
  evidenceField(evidence,"Tool",literalCode(tool),true);
  if (callId) evidenceField(evidence,"Call ID",literalCode(callId),true);
  evidenceField(evidence,"Input",modelPrompt(input,"Exact tool input",false),true);
  evidenceField(evidence,"Result",modelPrompt(result,"Recorded tool result",false),true);
  return evidence;
}

const agentPromptTitle = (turn: number) => `Exact prompt for turn ${turn}`;

function recordedText(label: string, render: () => HTMLElement) {
  const details = el("details","","model-output-history");
  details.append(el("summary",label));
  details.ontoggle = () => {
    if (details.open && details.childElementCount===1) details.append(render());
  };
  return details;
}

function sectionHeading(title: string, note: string, id: string) {
  const heading = el("div","","section-heading");
  const label = el("h2",title);
  label.id = id;
  heading.append(label,el("span",note));
  return heading;
}
