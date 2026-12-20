export function modelEndpoint(mode: string, url: string) {
  const base = url.replace(/\/+$/,"");
  if (mode === "anthropic") return `${base.replace(/\/v1$/,"")}/v1/messages`;
  return `${base}/${mode === "custom" ? "chat/completions" : "responses"}`;
}

function baseError(value: string) {
  if (!URL.canParse(value) || /[?#@\\%\s]/.test(value)) return "Enter a base URL without credentials, query or fragment.";
  const {protocol,hostname} = new URL(value);
  if (protocol !== "https:" && !(protocol === "http:" && (/^127\./.test(hostname) || hostname === "[::1]"))) {
    return "Use HTTPS, or HTTP with a loopback IP such as 127.0.0.1.";
  }
  return "";
}

const unknownOutcome = "Save not confirmed. Refresh the catalog before trying again.";
function saveError(status: number) {
  switch (status) {
    case 400: return "Check the account name, base URL, model IDs and API key.";
    case 401: return "Incorrect TukTuk login code. Use the code for this server.";
    case 403: return "This profile does not allow new providers. Check the deployment and models.json profile.";
    case 409: return "That account already exists or models.json cannot be updated. Check the catalog and use a unique name.";
    case 413: return "The account or resulting configuration exceeds 64 KiB. Reduce the model list.";
    default: return unknownOutcome;
  }
}

export function setupProvider(open: HTMLButtonElement, onSaved: (account: string) => void) {
  const dialog = document.querySelector<HTMLDialogElement>("#provider-dialog")!;
  const form = dialog.querySelector("form")!;
  const input = (id: string) => form.querySelector<HTMLInputElement>(`#provider-${id}`)!;
  const account = input("account"), base = input("url"), key = input("key"), code = input("code");
  const mode = form.querySelector("select")!;
  const ids = form.querySelector("textarea")!;
  const endpoint = form.querySelector<HTMLElement>("#provider-endpoint")!;
  const error = form.querySelector<HTMLElement>("[role=alert]")!;
  const cancel = dialog.querySelector<HTMLButtonElement>("#provider-cancel")!;
  const save = dialog.querySelector<HTMLButtonElement>("#provider-save")!;
  function preview() {
    base.placeholder = mode.value === "anthropic" ? "https://api.anthropic.com" : "https://provider.example/v1";
    ids.placeholder = mode.value === "anthropic" ? "claude-sonnet-4-6" : "org/model-name";
    const url = base.value;
    endpoint.textContent = url ? baseError(url) || `POST ${modelEndpoint(mode.value,url)}`
      : `TukTuk appends ${modelEndpoint(mode.value,"")}.`;
  }
  function clearSecrets() { key.value = code.value = ""; }
  open.onclick = () => {
    form.reset();
    error.textContent = "";
    preview();
    dialog.showModal();
  };
  base.oninput = mode.onchange = preview;
  cancel.onclick = () => dialog.close();
  dialog.oncancel = event => { if (save.disabled) event.preventDefault(); };
  dialog.onclose = clearSecrets;
  window.addEventListener("pagehide",clearSecrets);
  form.onsubmit = async event => {
    event.preventDefault();
    if (save.disabled) return;
    const models = ids.value.split(/[,\n]/).map(id => id.trim()).filter(Boolean);
    const url = base.value;
    const invalid = baseError(url);
    if (invalid) {
      error.textContent = invalid;
      base.focus();
      return;
    }
    if (!models.length || models.some(name => !/^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/.test(name)) || new Set(models).size !== models.length) {
      error.textContent = "Use unique model IDs up to 128 characters, starting with a letter or number. Allowed punctuation: . _ : / -";
      ids.focus();
      return;
    }
    if (key.value === code.value.trim() || !/^[!-~]{1,16384}$/.test(key.value)) {
      error.textContent = "Enter a provider key without spaces, separate from your TukTuk login code.";
      clearSecrets();
      key.focus();
      return;
    }
    const name = account.value;
    error.textContent = "";
    save.disabled = cancel.disabled = true;
    form.inert = true;
    save.textContent = "Saving…";
    try {
      const request = fetch("/api/v1/models/custom", {
        method:"POST", mode:"same-origin", credentials:"omit", redirect:"error",
        signal:AbortSignal.timeout(30_000),
        headers:{"Content-Type":"application/json", Authorization:`Bearer ${code.value.trim()}`},
        body:JSON.stringify({account:name,mode:mode.value,url,models,key:key.value}),
      });
      clearSecrets();
      const response = await request;
      if (response.status !== 204) {
        error.textContent = saveError(response.status);
        return;
      }
    } catch {
      error.textContent = unknownOutcome;
      return;
    } finally {
      clearSecrets();
      save.disabled = cancel.disabled = false;
      form.inert = false;
      save.textContent = "Save and refresh";
    }
    dialog.close();
    onSaved(name);
  };
}
