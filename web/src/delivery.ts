// The server never hands out connector secrets. Sign the exact file bytes,
// including trailing whitespace, with the source key supplied for this attempt.
async function sign(source: string, timestamp: string, body: ArrayBuffer, secret: Uint8Array<ArrayBuffer>) {
  const key = await crypto.subtle.importKey("raw",secret,{name:"HMAC",hash:"SHA-256"},false,["sign"]);
  const prefix = new TextEncoder().encode(`v1\n${source}\n${timestamp}\n`);
  const signed = new Uint8Array(prefix.length + body.byteLength);
  signed.set(prefix);
  signed.set(new Uint8Array(body),prefix.length);
  const mac = new Uint8Array(await crypto.subtle.sign("HMAC",key,signed));
  return "sha256=" + Array.from(mac,b => b.toString(16).padStart(2,"0")).join("");
}

const unconfirmed = "Delivery not confirmed. Check run history. To retry, use the same file and delivery ID.";
function deliveryError(status: number) {
  switch (status) {
    case 400: return "Invalid event file. Check the event name, delivery ID, version and payload.";
    case 401: return "Check the source ID, signing key, computer clock and workspace login.";
    case 403: return "Delivery is not permitted by the profile or source grant.";
    case 404: return "The workflow or parent delivery could not be found.";
    case 409: return "This delivery conflicts with an earlier event. Check its ID and content.";
    case 413: return "Event too large. The payload must fit in 64 KiB.";
    default: return unconfirmed;
  }
}

export function setupDelivery(open: HTMLButtonElement, onDelivered: (id: string) => void) {
  const dialog = document.querySelector<HTMLDialogElement>("#delivery-dialog")!;
  const form = dialog.querySelector("form")!;
  const input = (id: string) => form.querySelector<HTMLInputElement>(`#delivery-${id}`)!;
  const source = input("source"), file = input("file"), key = input("key");
  const error = form.querySelector<HTMLElement>("[role=alert]")!;
  const back = form.querySelector<HTMLButtonElement>("#delivery-back")!;
  const submit = form.querySelector<HTMLButtonElement>("button.primary")!;
  const status = document.createElement("p");
  status.role = "status";
  error.before(status);
  const result = dialog.querySelector<HTMLElement>("#delivery-result")!;
  const view = result.querySelector("button")!;
  open.onclick = () => {
    status.textContent = error.textContent = "";
    result.hidden = true;
    form.hidden = false;
    dialog.showModal();
  };
  back.onclick = () => dialog.close();
  dialog.oncancel = event => { if (submit.disabled) event.preventDefault(); };
  dialog.onclose = () => form.reset();
  window.addEventListener("pagehide",() => { key.value = ""; });
  form.onsubmit = async event => {
    event.preventDefault();
    const selected = file.files?.[0];
    if (!selected || submit.disabled) return;
    if (selected.size > 66*1024) {
      error.textContent = "Choose an event file up to 66 KiB.";
      return;
    }
    const id = source.value;
    const secret = Uint8Array.from(key.value.match(/../g)!,pair => parseInt(pair,16));
    key.value = "";
    error.textContent = "";
    submit.disabled = back.disabled = source.disabled = file.disabled = key.disabled = true;
    status.textContent = "Signing file…";
    let sent = false;
    try {
      const body = await selected.arrayBuffer();
      const timestamp = String(Math.floor(Date.now()/1000));
      const signature = await sign(id,timestamp,body,secret);
      secret.fill(0);
      status.textContent = "Delivering event…";
      sent = true;
      const response = await fetch(`/api/ui/deliver/${id}`, {
        method:"POST",mode:"same-origin",credentials:"same-origin",redirect:"error",body,
        headers:{"Content-Type":"application/json","X-TukTuk-Timestamp":timestamp,"X-TukTuk-Signature":signature},
      });
      if (!response.ok) {
        error.textContent = deliveryError(response.status);
        return;
      }
      const ack = await response.json();
      if (typeof ack.runId !== "string" || !/^[a-zA-Z0-9_-]{1,64}$/.test(ack.runId) || !["started","delivered","duplicate"].includes(ack.result)) {
        error.textContent = unconfirmed;
        return;
      }
      const message = ack.result==="duplicate" ? "Already recorded. No new delivery."
        : ack.result==="delivered" ? "Callback delivered." : "Workflow started.";
      result.querySelector("p")!.textContent = `${message} Run #${ack.runId}`;
      form.hidden = true;
      result.hidden = false;
      view.onclick = () => {
        dialog.close();
        onDelivered(ack.runId);
      };
      view.focus();
    } catch {
      error.textContent = sent ? unconfirmed : "Could not read or sign this file. Nothing was sent.";
    } finally {
      secret.fill(0);
      status.textContent = "";
      submit.disabled = back.disabled = source.disabled = file.disabled = key.disabled = false;
    }
  };
}
