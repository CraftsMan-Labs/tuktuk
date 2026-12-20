import { el, evidenceField, modelPrompt, taskName } from "./presentation.js";
import { refresh, select, state, type Run, type Task } from "./state.js";

const identifier = /^[A-Za-z0-9_-]{1,64}$/;
const maxValueBytes = 64 * 1024;

function canReceive(task: Task) {
  return task.state==="pending" || task.state==="waiting" || task.state==="sleeping";
}

function valueError(source: string) {
  if (source.length>maxValueBytes || new TextEncoder().encode(source).length>maxValueBytes) {
    return "The JSON value must be at most 64 KiB (UTF-8).";
  }
  try {
    const value: unknown = JSON.parse(source);
    if (!value || typeof value!=="object" || Array.isArray(value)) return "Enter a JSON object.";
  } catch {
    return "Enter a valid JSON object.";
  }
  // The server rejects duplicate object members and invalid Unicode, which JSON.parse allows.
  const objects: Set<string>[] = [];
  for (const [token, quoted, member] of source.matchAll(/("[^"\\]*(?:\\.[^"\\]*)*")([ \t\r\n]*:)?|[{}]/g)) {
    if (token==="{") objects.push(new Set());
    else if (token==="}") objects.pop();
    else {
      const text: string = JSON.parse(quoted);
      if (/\p{Cs}/u.test(text)) return "JSON strings must use valid Unicode.";
      if (member) {
        const keys = objects[objects.length-1];
        if (keys.has(text)) return "JSON object keys must be unique within each object.";
        keys.add(text);
      }
    }
  }
  return "";
}

function button(label: string, action: () => void, cls = "") {
  const control = el("button",label,cls);
  control.type = "button";
  control.onclick = action;
  return control;
}

function postSignal(runId: string, body: string, code: HTMLInputElement) {
  try {
    return fetch(`/api/v1/runs/${encodeURIComponent(runId)}/signals?summary=1`, {
      method:"POST", body, mode:"same-origin", credentials:"omit", redirect:"error", cache:"no-store",
      headers:{"Content-Type":"application/json", Authorization:`Bearer ${code.value}`},
      signal:AbortSignal.timeout(30_000),
    });
  } finally {
    code.value = "";
  }
}

function refreshRun(runId: string) {
  if (state.runRead==="ready" && state.current?.id===runId) {
    void select(runId).catch(() => state.onConnection(false));
  }
  void refresh().catch(() => state.onConnection(false));
}

export function signalButton(run: Run, task: Task): HTMLButtonElement {
  const focusKey = `signal-${task.id}`;
  const control = button("Send signal",() => showSignal(run,task,focusKey));
  control.ariaLabel = `Send signal: ${taskName(run,task.id)}`;
  control.ariaHasPopup = "dialog";
  control.dataset.focusKey = focusKey;
  control.dataset.taskId = task.id;
  control.disabled = !canReceive(task);
  if (control.disabled) control.title = "This task cannot receive a new signal.";
  return control;
}

function showSignal(run: Run, task: Task, focusKey: string) {
  const {id:runId,planId} = run;
  const {id:taskId} = task;
  const dialog = el("dialog","","model-dialog signal-dialog");
  dialog.setAttribute("aria-labelledby","signal-dialog-title");
  dialog.setAttribute("aria-describedby","signal-dialog-target signal-dialog-warning");
  const heading = el("div","","model-dialog-heading");
  const title = el("h2","Send signal");
  title.id = "signal-dialog-title";
  title.tabIndex = -1;
  const target = el("p","","model-reference");
  target.id = "signal-dialog-target";
  const checkpoint = (current: Task) => {
    target.textContent = `${planId} · Run ${runId} · ${taskId===runId ? "Root task" : `Task ${taskId}`} · Step ${current.stepId}`;
  };
  checkpoint(task);
  heading.append(el("small","Operator signal"),title,target);
  const warning = el("p","The JSON value is saved in the local run journal. Do not include credentials or other sensitive data.","model-warning");
  warning.id = "signal-dialog-warning";

  const editor = el("div");
  const name = el("input");
  const key = el("input");
  const value = el("textarea");
  const label = (text: string, input: HTMLInputElement | HTMLTextAreaElement) => {
    const wrapper = el("label",text);
    wrapper.append(input);
    input.autocomplete = "off";
    return wrapper;
  };
  for (const input of [name,key,value]) input.spellcheck = false;
  value.rows = 5;
  value.value = "{}";
  if (task.state==="sleeping") {
    const waiting = run.recent.findLast(entry => entry.type==="task.transition" && entry.payload.taskId===taskId &&
      entry.payload.kind==="signal.sleeping" && entry.payload.to.stepId===task.stepId);
    if (waiting?.type==="task.transition" && waiting.payload.kind==="signal.sleeping") {
      name.value = waiting.payload.wait.name;
      key.value = waiting.payload.wait.key;
    }
  }
  const identifiers = el("p","Signal names and keys use 1–64 letters (A–Z), digits, underscores or hyphens.","model-guidance");
  identifiers.id = "signal-dialog-identifiers";
  name.setAttribute("aria-describedby",identifiers.id);
  key.setAttribute("aria-describedby",identifiers.id);
  editor.append(
    el("p","Use the signal name and key from the workflow. A reachable signal can arrive early; it does not approve a task.","model-guidance"),
    identifiers,label("Signal name",name),label("Key",key),label("JSON value (object, up to 64 KiB)",value),
  );

  const preview = el("div");
  preview.hidden = true;
  const code = el("input");
  code.type = "password";
  const codeLabel = label("Server login code",code);
  codeLabel.hidden = true;
  const error = el("p");
  error.role = "alert";
  const status = el("p","","model-guidance");
  status.role = "status";
  const actions = el("footer");
  const close = button("Close",() => {
    code.value = "";
    dialog.close();
  });
  const back = button("Edit signal",() => edit());
  const review = button("Review signal",showReview,"primary");
  const send = button("Send signal",() => void deliver(),"primary");
  back.hidden = send.hidden = true;
  actions.append(close,back,review,send);
  dialog.append(heading,warning,editor,preview,codeLabel,error,status,actions);

  let attempt: {body: string; task: Task} | undefined;
  let pending = false;
  let uncertain = false;

  function currentTask() {
    const current = state.current;
    if (state.runRead==="ready" && current?.id===runId) return current.tasks.find(t => t.id===taskId);
  }

  function edit(message = "") {
    attempt = undefined;
    code.value = "";
    preview.replaceChildren();
    title.textContent = "Send signal";
    status.textContent = "";
    error.textContent = message;
    editor.hidden = review.hidden = false;
    preview.hidden = codeLabel.hidden = back.hidden = send.hidden = true;
    name.focus();
  }

  function showReview() {
    const current = currentTask();
    if (!current || !canReceive(current)) {
      error.textContent = "This task is not current or cannot receive a new signal. Check the run before sending.";
      return;
    }
    const signal = name.value;
    const signalKey = key.value;
    for (const input of [name,key]) {
      if (!identifier.test(input.value)) {
        error.textContent = "Enter a valid signal name and key.";
        input.focus();
        return;
      }
    }
    const raw = value.value;
    const invalid = valueError(raw);
    if (invalid) {
      error.textContent = invalid;
      value.focus();
      return;
    }
    const commandId = crypto.randomUUID();
    // Use the original JSON tokens, never the floating-point values from JSON.parse.
    const body = `{"taskId":${JSON.stringify(taskId)},"signal":${JSON.stringify(signal)},"key":${JSON.stringify(signalKey)},"version":1,"value":${raw},"commandId":${JSON.stringify(commandId)}}`;
    attempt = {body,task:current};
    checkpoint(current);
    const evidence = el("dl","","model-evidence");
    evidenceField(evidence,"Signal",el("code",signal));
    evidenceField(evidence,"Key",el("code",signalKey));
    evidenceField(evidence,"Command ID",el("code",commandId),true);
    preview.replaceChildren(evidence,modelPrompt(raw,"Exact signal value"));
    title.textContent = "Review signal";
    error.textContent = "";
    editor.hidden = review.hidden = true;
    preview.hidden = codeLabel.hidden = back.hidden = send.hidden = false;
    send.disabled = false;
    title.focus();
  }

  async function deliver() {
    if (!attempt || pending || send.disabled) return;
    if (!uncertain) {
      const current = currentTask();
      const reviewed = attempt.task;
      if (!current || !canReceive(current)) {
        code.value = "";
        error.textContent = "This task is not current or cannot receive a new signal. Check the run before sending.";
        return;
      }
      if (current.stepId!==reviewed.stepId || current.phase!==reviewed.phase || current.state!==reviewed.state) {
        checkpoint(current);
        edit("The task moved to a different checkpoint. Review the signal for the current task before sending.");
        return;
      }
    }
    if (!code.value) {
      error.textContent = "Enter the current server login code.";
      code.focus();
      return;
    }

    pending = close.disabled = back.disabled = send.disabled = code.disabled = true;
    error.textContent = "";
    status.textContent = "Waiting for the server…";
    title.focus();
    try {
      const response = await postSignal(runId,attempt.body,code);
      if (response.ok) {
        const data: {result?: unknown} | null = await response.json();
        if (data?.result!=="delivered" && data?.result!=="duplicate") throw Error();
        title.textContent = "Signal recorded";
        status.textContent = data.result==="delivered" ? "Signal delivered." : "Duplicate: the server already recorded this exact signal.";
        attempt = undefined;
        uncertain = false;
        value.value = "";
        preview.replaceChildren();
        preview.hidden = codeLabel.hidden = back.hidden = send.hidden = true;
        refreshRun(runId);
        return;
      }
      let retryable = false;
      switch (response.status) {
        case 401: case 403:
          error.textContent = "The server denied delivery. Check the login code and your operator access.";
          retryable = true;
          break;
        case 400: case 413:
          error.textContent = "The server rejected the signal. Check the signal name, key and JSON value.";
          break;
        case 404: case 409:
          error.textContent = response.status===404 ? "The run was not found. Check the current run."
            : "The signal is no longer available for this task. The workflow may have advanced, the deadline may have passed, or the key may already be used.";
          refreshRun(runId);
          break;
        default:
          throw Error();
      }
      status.textContent = uncertain ? "Earlier delivery is still unconfirmed. Retry only this exact signal." : "";
      codeLabel.hidden = !(retryable || uncertain);
    } catch {
      uncertain = true;
      status.textContent = "";
      error.textContent = "Delivery was not confirmed. The signal may already be recorded. Retry the same signal with the same command ID, or close and discard this retry.";
      refreshRun(runId);
    } finally {
      pending = close.disabled = code.disabled = false;
      back.hidden = uncertain || !attempt;
      back.disabled = false;
      send.disabled = !attempt || Boolean(codeLabel.hidden);
      send.textContent = uncertain ? "Retry same signal" : "Send signal";
      close.textContent = uncertain ? "Close and discard retry" : "Close";
      if (attempt && !codeLabel.hidden) code.focus();
      else if (attempt) back.focus();
      else close.focus();
    }
  }

  dialog.oncancel = event => {
    if (pending || uncertain) {
      event.preventDefault();
      if (uncertain && !pending) close.focus();
    } else code.value = "";
  };
  dialog.onclose = () => {
    code.value = value.value = "";
    attempt = undefined;
    preview.replaceChildren();
    dialog.remove();
    if (state.current?.id===runId) {
      const control = document.querySelector<HTMLElement>(`run-detail [data-focus-key="${CSS.escape(focusKey)}"]:not(:disabled)`);
      (control ?? document.getElementById(`task-heading-${taskId}`))?.focus({preventScroll:true});
    }
  };
  document.body.append(dialog);
  dialog.showModal();
  name.focus();
}
