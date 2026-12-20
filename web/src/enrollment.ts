import { validBinding } from "./chat-api.js";
import type { ModelAccount } from "./state.js";

const linkLimit = 8 * 1024;
const resultLimit = 2 * 1024 * 1024;
const accountID = /^[A-Za-z0-9_-]{1,64}$/;
const modelID = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/;

interface SignInOptions { accounts: string[]; setup: boolean }
class EnrollmentError extends Error {}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function operatorRequest(path: "accounts" | "connect", code: string, signal: AbortSignal, body?: object) {
  const headers: Record<string,string> = {Authorization:`Bearer ${code}`};
  if (body) headers["Content-Type"] = "application/json";
  return fetch(`/api/v1/models/${path}`, {
    method:body ? "POST" : "GET", mode:"same-origin", credentials:"omit", redirect:"error",
    cache:"no-store", headers, body:body && JSON.stringify(body), signal,
  });
}

function checkResponse(response: Response, format: string, connecting = false) {
  switch (response.status) {
    case 401: throw new EnrollmentError("The server did not accept that login code. Re-enter the code shown by tuktuk web.");
    case 403: throw new EnrollmentError(connecting
      ? "This account or first-use setup is no longer allowed by server policy."
      : "The server did not allow access to ChatGPT sign-in options.");
    case 409: throw new EnrollmentError("The server’s model configuration changed. Check sign-in options again.");
  }
  if (response.status !== 200) throw new EnrollmentError(connecting
    ? "The server could not start ChatGPT sign-in. Check model access before retrying."
    : "The server could not load ChatGPT sign-in options.");
  if (response.headers.get("content-type")?.split(";",1)[0].trim().toLowerCase() !== format) {
    throw new EnrollmentError("The server returned an unexpected response format.");
  }
}

async function* readText(response: Response, limit: number) {
  if (!response.body) throw new EnrollmentError("The server returned an empty response.");
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8",{fatal:true});
  let bytes = 0;
  let ended = false;
  try {
    while (true) {
      const {done,value} = await reader.read();
      if (done) {
        ended = true;
        const end = decoder.decode();
        if (end) yield end;
        return;
      }
      bytes += value.byteLength;
      if (bytes > limit) throw new EnrollmentError("The server response exceeded the sign-in size limit.");
      yield decoder.decode(value,{stream:true});
    }
  } finally {
    if (!ended) void reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

async function readOptions(response: Response): Promise<SignInOptions> {
  checkResponse(response,"application/json");
  let text = "";
  for await (const chunk of readText(response,64 * 1024)) text += chunk;
  const options: unknown = JSON.parse(text);
  if (!record(options) || typeof options.setup !== "boolean" || !Array.isArray(options.accounts) ||
      !options.accounts.every(id => typeof id === "string" && accountID.test(id)) ||
      new Set(options.accounts).size !== options.accounts.length) {
    throw new EnrollmentError("The server returned invalid ChatGPT sign-in options.");
  }
  return {accounts:options.accounts,setup:options.setup};
}

function privateLink(value: unknown): string {
  const prefix = "https://auth.openai.com/api/accounts/authorize?";
  if (record(value) && Object.keys(value).length === 1 && typeof value.url === "string" &&
      value.url.startsWith(prefix) && !/[^!-~]|[#\\;]|%(?![\da-f]{2})/i.test(value.url)) {
    const query = new URLSearchParams(value.url.slice(prefix.length));
    const callback = /^http:\/\/127\.0\.0\.1:([1-9][0-9]{0,4})\/auth\/callback$/.exec(query.get("redirect_uri") ?? "");
    if (callback && Number(callback[1]) <= 65535 && query.getAll("redirect_uri").length === 1 &&
        query.get("code_challenge_method") === "S256" && query.getAll("code_challenge_method").length === 1 &&
        query.get("state") && query.getAll("state").length === 1) return value.url;
  }
  throw new EnrollmentError("The server returned an invalid OpenAI sign-in link. No tab was opened.");
}

async function readConnection(response: Response, onLink: (url: string) => void): Promise<unknown> {
  checkResponse(response,"application/x-ndjson",true);
  let line = "";
  let started = false;
  let complete = false;
  let result: unknown;
  for await (const chunk of readText(response,linkLimit + resultLimit)) {
    let start = 0;
    while (start < chunk.length) {
      if (complete) throw new EnrollmentError("Unexpected data followed the ChatGPT sign-in result.");
      const end = chunk.indexOf("\n",start);
      const stop = end === -1 ? chunk.length : end;
      if (line.length + stop - start >= (started ? resultLimit : linkLimit)) {
        throw new EnrollmentError("A ChatGPT sign-in record exceeded the size limit.");
      }
      line += chunk.slice(start,stop);
      if (end === -1) break;
      const value: unknown = JSON.parse(line);
      if (started) {
        result = value;
        complete = true;
      } else {
        onLink(privateLink(value));
        started = true;
      }
      line = "";
      start = end + 1;
    }
  }
  if (!complete) throw new EnrollmentError("ChatGPT sign-in ended before the server verified the account.");
  return result;
}

function readyAccount(value: unknown, account: string): ModelAccount {
  if (!record(value)) throw new EnrollmentError("The server returned an invalid ChatGPT account.");
  switch (value.status) {
    case "consent-required": throw new EnrollmentError("ChatGPT plan use was not granted. Start again and approve it at OpenAI.");
    case "no-models": throw new EnrollmentError("No eligible ChatGPT models were found. Check your ChatGPT access and server grants.");
    case "config-changed": case "disabled": throw new EnrollmentError("The account or server policy changed during sign-in. Check sign-in options again.");
    case "audit-failed": throw new EnrollmentError("The server could not audit the result. Check the model catalog before retrying.");
    case "failed": throw new EnrollmentError("ChatGPT sign-in was not completed. Check OpenAI and try again.");
  }
  const {status,mode,identity,url,binding,models,labels,workspaces} = value;
  if (status !== "ready" || value.account !== account || mode !== "chatgpt" || typeof identity !== "string" ||
      url !== "https://api.openai.com/v1" || typeof binding !== "string" || !validBinding(binding) ||
      !Array.isArray(models) || !models.length || !models.every(id => typeof id === "string" && modelID.test(id)) ||
      workspaces !== undefined) throw new EnrollmentError("The server returned an invalid ChatGPT account.");
  const modelIDs = new Set(models);
  if (modelIDs.size !== models.length || labels !== undefined &&
      (!record(labels) || !Object.entries(labels).every(([id,label]) => modelIDs.has(id) && typeof label === "string"))) {
    throw new EnrollmentError("The server returned invalid ChatGPT model grants.");
  }
  return {account,status,mode,identity,url,binding,models,labels:labels as ModelAccount["labels"]};
}

export function openEnrollment(onReady: (account: ModelAccount) => void): void {
  if (document.getElementById("model-enrollment")) return;
  const dialog = document.createElement("dialog");
  dialog.id = "model-enrollment";
  dialog.className = "model-dialog";
  dialog.setAttribute("aria-labelledby","model-enrollment-title");
  dialog.setAttribute("aria-describedby","model-enrollment-description");
  dialog.innerHTML = `
    <div class="model-dialog-heading">
      <small>Models / Access</small>
      <h2 id="model-enrollment-title">Sign in with ChatGPT</h2>
      <p id="model-enrollment-description">Re-enter the server login code to check which ChatGPT accounts this TukTuk home allows.</p>
    </div>
    <form id="model-enrollment-code-form" method="dialog" autocomplete="off">
      <label>Server login code <input id="model-enrollment-code" type="password" autocomplete="off" required autofocus></label>
    </form>
    <div id="model-enrollment-choices" hidden>
      <label>ChatGPT account <select id="model-enrollment-account"></select></label>
      <p id="model-enrollment-consent"></p>
      <p>Eligible requests use your ChatGPT plan or credits. No chat messages are sent during sign-in.</p>
    </div>
    <div id="model-enrollment-next" hidden>
      <p>Finish sign-in at OpenAI, then return here. TukTuk will verify the account before making models available.</p>
      <a id="model-enrollment-link" target="_blank" rel="noopener noreferrer">Continue at OpenAI (opens a new tab)</a>
    </div>
    <p id="model-enrollment-status" role="status"></p>
    <p id="model-enrollment-error" role="alert"></p>
    <footer>
      <button id="model-enrollment-cancel" type="button">Cancel</button>
      <button id="model-enrollment-check" type="submit" form="model-enrollment-code-form" class="primary">Check sign-in options</button>
      <button id="model-enrollment-confirm" type="button" class="primary" hidden>Start ChatGPT sign-in</button>
    </footer>`;
  function field<T extends HTMLElement>(id: string) {
    return dialog.querySelector<T>(`#model-enrollment-${id}`)!;
  }
  const form = field<HTMLFormElement>("code-form");
  const input = field<HTMLInputElement>("code");
  const choices = field("choices");
  const account = field<HTMLSelectElement>("account");
  const next = field("next");
  const link = field<HTMLAnchorElement>("link");
  const status = field("status");
  const error = field("error");
  const cancel = field<HTMLButtonElement>("cancel");
  const check = field<HTMLButtonElement>("check");
  const confirm = field<HTMLButtonElement>("confirm");
  let code = "";
  let options: SignInOptions | undefined;
  let pending: AbortController | undefined;

  function clearLink() {
    link.removeAttribute("href");
    next.hidden = true;
  }
  function close() {
    pending?.abort();
    pending = undefined;
    code = input.value = "";
    clearLink();
    if (dialog.open) dialog.close();
    dialog.remove();
  }
  const live = (attempt: AbortController) => dialog.open && pending === attempt;
  function begin(message: string) {
    const attempt = new AbortController();
    pending = attempt;
    error.textContent = "";
    status.textContent = message;
    cancel.focus();
    return attempt;
  }
  function fail(problem: unknown, fallback: string) {
    code = "";
    options = undefined;
    clearLink();
    choices.hidden = confirm.hidden = true;
    account.replaceChildren();
    input.disabled = check.disabled = form.hidden = check.hidden = false;
    status.textContent = "";
    error.textContent = problem instanceof EnrollmentError ? problem.message : fallback;
    input.focus();
  }
  cancel.onclick = close;
  dialog.oncancel = event => { event.preventDefault(); close(); };
  dialog.addEventListener("close",close,{once:true});

  form.onsubmit = async event => {
    event.preventDefault();
    if (pending || options || !dialog.open || !input.value) return;
    code = input.value;
    input.value = "";
    input.disabled = check.disabled = true;
    const attempt = begin("Checking ChatGPT sign-in options…");
    try {
      const response = await operatorRequest("accounts",code,attempt.signal);
      const result = await readOptions(response);
      if (!live(attempt)) return;
      if (!result.accounts.length) throw new EnrollmentError("No ChatGPT accounts are allowed by this server’s profile and model grants.");
      options = result;
      if (options.accounts.length > 1) {
        const placeholder = new Option("Choose an account","",true,true);
        placeholder.disabled = true;
        account.add(placeholder);
      }
      for (const id of options.accounts) account.add(new Option(id,id));
      field("consent").textContent = options.setup
        ? "On successful sign-in, TukTuk enables connected access for this home and saves the ChatGPT models visible now as grants in private models.json. New models are not granted automatically. Existing grants are never replaced."
        : "Sign in to the selected ChatGPT account. This does not create or replace model grants.";
      confirm.textContent = options.setup ? "Enable access and sign in" : "Start ChatGPT sign-in";
      confirm.disabled = !account.value;
      form.hidden = check.hidden = true;
      choices.hidden = confirm.hidden = false;
      status.textContent = "";
      account.focus();
    } catch (problem) {
      if (live(attempt)) fail(problem,"Could not check ChatGPT sign-in options. Try again.");
    } finally {
      attempt.abort();
      if (pending === attempt) pending = undefined;
    }
  };

  account.onchange = () => { confirm.disabled = !options?.accounts.includes(account.value); };
  confirm.onclick = async () => {
    const selected = account.value;
    if (!options?.accounts.includes(selected) || !code || pending || !dialog.open) return;
    const {setup} = options;
    choices.hidden = confirm.hidden = true;
    const attempt = begin("Preparing ChatGPT sign-in…");
    let verified: ModelAccount;
    try {
      const request = operatorRequest("connect",code,attempt.signal,{account:selected,setup});
      code = "";
      const response = await request;
      const result = await readConnection(response,url => {
        if (!live(attempt)) return;
        link.href = url;
        next.hidden = false;
        status.textContent = "Waiting for OpenAI sign-in…";
        link.focus();
      });
      if (!live(attempt)) return;
      verified = readyAccount(result,selected);
    } catch (problem) {
      if (live(attempt)) fail(problem,"ChatGPT sign-in was interrupted. Check the model catalog before retrying.");
      return;
    } finally {
      attempt.abort();
      if (pending === attempt) pending = undefined;
    }
    close();
    onReady(verified);
  };

  document.body.append(dialog);
  dialog.showModal();
}
