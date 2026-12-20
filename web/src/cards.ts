import { el } from "./presentation.js";

const maxArchive = 1 << 20;
type Card = {id:string; version:number; state:"enabled"|"disabled"|"inactive"|"archive"; revision:string};
type Preview = Card & {title:string; text:string; permissions:string[]};
type Action = "import"|"enable"|"disable"|"update"|"remove"|"export";

const labels = {
  import:"Import inactive",enable:"Enable card",disable:"Disable card",
  update:"Replace package",remove:"Remove permanently",export:"Download .tuk",
};
const messages = {
  import:"Imported inactive",enable:"Enabled",disable:"Disabled",
  update:"Updated without enabling",remove:"Removed",export:"Download started",
};

class CardError extends Error {}
function rejected(status:number) {
  switch (status) {
    case 401: return "Enter the current TukTuk server login code.";
    case 403: return "Plugin management is disabled or access was denied.";
    case 400: return "Check the package format, ID, version and permissions. Imports need an unused ID.";
    case 409: return "The package changed. Refresh the list and review it again.";
    case 413: return "Choose a .tuk package up to 1 MiB.";
    default: return "The server did not confirm the action. Check the package list before retrying.";
  }
}

function download(archive: Blob, id: string) {
  const url = URL.createObjectURL(archive);
  const link = el("a");
  link.href = url;
  link.download = `${id}.tuk`;
  document.body.append(link);
  try { link.click(); }
  finally {
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(url),1000);
  }
}

export function pluginSession(title:string, intro:string, submitLabel:string, list:()=>void, back:()=>boolean, onReset:()=>void) {
  const panel = el("section","","workspace-cards");
  panel.ariaLabel = title;
  const heading = el("h3",title);
  const body = el("div");
  const status = el("p","","card-feedback");
  status.role = "status";
  const error = el("p","","card-feedback");
  error.role = "alert";
  const lock = el("button","Lock");
  lock.type = "button";
  const top = el("div","","card-heading");
  top.append(heading,lock);
  const code = el("input");
  code.type = "password";
  code.autocomplete = "off";
  code.required = true;
  panel.append(top,status,error,body);
  let token = "";
  let current: AbortController | undefined;

  function button(text:string, action:()=>void, cls="") {
    const control = el("button",text,cls);
    control.type = "button";
    control.onclick = action;
    return control;
  }
  function reset() {
    current?.abort();
    current = undefined;
    token = code.value = status.textContent = error.textContent = "";
    onReset();
    body.inert = false;
    lock.hidden = true;
    const form = el("form","","card-authorization");
    form.method = "dialog";
    const field = el("label","Server login code");
    field.append(code);
    const submit = el("button",submitLabel,"primary");
    form.append(el("p",intro+" Lock or leave this tab to clear the code."),field,submit);
    form.onsubmit = event => {
      event.preventDefault();
      token = code.value;
      code.value = "";
      lock.hidden = false;
      list();
    };
    body.replaceChildren(form,el("p","Restricted and air-gapped deployments block plugins.","card-policy"));
  }
  lock.onclick = () => { reset(); code.focus(); };
  window.addEventListener("pagehide",reset);

  // Only the current interaction can render a result or trigger a download.
  async function run(work:(signal:AbortSignal)=>Promise<void>) {
    if (current) return;
    const {signal} = current = new AbortController();
    body.inert = true;
    error.textContent = "";
    status.textContent = "Contacting server…";
    try {
      await work(signal);
    } catch (err) {
      if (!signal.aborted) {
        const message = err instanceof CardError ? err.message : rejected(0);
        reset();
        error.textContent = message;
        code.focus();
      }
    } finally {
      if (!signal.aborted) {
        current = undefined;
        body.inert = false;
        const focusTarget = body.querySelector<HTMLElement>("[data-plugin-focus]");
        if (focusTarget) focusTarget.focus();
        else body.querySelector<HTMLElement>("button,input")?.focus({preventScroll:true});
      }
    }
  }
  async function request(signal:AbortSignal,path:string, payload?:Blob, revision?:string) {
    const headers:Record<string,string> = {Authorization:`Bearer ${token}`};
    if (revision) headers["X-TukTuk-Revision"] = revision;
    const res = await fetch(`/api/plugins/${path}`,{
      method:payload ? "POST" : "GET",headers,body:payload,signal,
      mode:"same-origin",credentials:"omit",redirect:"error",cache:"no-store",
    });
    if (res.status===422) throw new CardError((await res.text()).trim());
    if (res.status!==200) throw new CardError(rejected(res.status));
    return res;
  }
  reset();
  return {panel,stop:reset,body,button,status,error,run,request,unlocked:()=>token!=="",focusCode:()=>code.focus(),cancel() {
    if (!token && !current) return false;
    if (current || !back()) { reset(); code.focus(); }
    return true;
  }};
}

export function cardsPanel() {
  let reviewing = false;
  const session = pluginSession("Inspector cards","Preview, import or manage .tuk packages.","Manage cards",list,
    () => { if (!reviewing) return false; list(); return true; },() => { reviewing = false; });
  const {body,button,status,error,run,request} = session;
  function list() { void run(signal => inventory(signal,"")); }
  async function inventory(signal:AbortSignal, feedback:string) {
    const cards:Card[] = await (await request(signal,"cards")).json();
    signal.throwIfAborted();
    reviewing = false;
    status.textContent = feedback;
    const toolbar = el("div","","card-heading");
    toolbar.append(el("strong",`${cards.length} ${cards.length===1 ? "package" : "packages"}`),button("Refresh",list));
    const rows = el("div","","card-list");
    for (const item of cards) {
      const row = el("div","","card-row");
      const name = el("div");
      name.append(el("code",item.id),el("span",`v${item.version} · ${item.state}`));
      const open = button("Preview",() => void run(async signal => {
        const card:Preview = await (await request(signal,`${encodeURIComponent(item.id)}/preview`)).json();
        signal.throwIfAborted();
        preview(card);
      }));
      open.ariaLabel = `Preview ${item.id}`;
      row.append(name,open);
      rows.append(row);
    }
    if (!cards.length) rows.append(el("p","No cards yet. Import a package to review it before enabling."));
    body.replaceChildren(toolbar,rows,upload());
  }
  function upload(previous?:Preview) {
    const form = el("form","","card-upload");
    form.method = "dialog";
    const file = el("input");
    file.type = "file";
    file.accept = ".tuk";
    file.required = true;
    const field = el("label",previous ? "Replacement archive (.tuk)" : "Import archive (.tuk)");
    field.append(file);
    form.append(field,el("button",previous ? "Preview update" : "Preview import"));
    form.onsubmit = event => {
      event.preventDefault();
      const selected = file.files?.[0];
      if (!selected || !selected.name.toLowerCase().endsWith(".tuk") || !selected.size || selected.size>maxArchive) {
        error.textContent = "Choose a nonempty .tuk archive up to 1 MiB.";
        return;
      }
      void run(async signal => {
        // Keep the exact reviewed bytes even if the file is later changed.
        const archive = new Blob([await selected.arrayBuffer()],{type:"application/zip"});
        const card:Preview = await (await request(signal,"preview",archive)).json();
        signal.throwIfAborted();
        if (previous && (card.id!==previous.id || card.version!==previous.version)) {
          throw new CardError("The replacement must have the same ID and version.");
        }
        preview(card,archive,previous);
      });
    };
    return form;
  }
  function preview(card:Preview, archive?:Blob, previous?:Preview) {
    reviewing = true;
    status.textContent = "";
    const actions = el("footer");
    const detail = el("div","","card-detail");
    const scope = el("p",`Permissions: ${card.permissions.join(", ")}`);
    const title = el("strong",card.title);
    const text = el("pre",card.text);
    detail.append(title,text);
    body.replaceChildren(button("Back to packages",list),el("p",`${card.id} · v${card.version} · ${card.state}`),scope,detail);
    if (card.version===2) body.append(el("p","Raw text before transformation. Review both files on the server. Grant or revoke transforms offline.","card-policy"));
    const enabled = card.state==="enabled";
    const confirm = (kind:Action) => {
      const submit = button(labels[kind],() => void run(async signal => {
        const id = encodeURIComponent(card.id);
        const path = kind==="import" ? "import" : `${id}/${kind}`;
        if (kind==="export") {
          const blob = await (await request(signal,path)).blob();
          signal.throwIfAborted();
          if (blob.type!=="application/zip" || !blob.size || blob.size>maxArchive) throw new CardError("Invalid archive response.");
          download(blob,card.id);
        } else {
          await request(signal,path,archive ?? new Blob(),kind==="import" ? undefined : (previous ?? card).revision);
        }
        await inventory(signal,`${messages[kind]}: ${card.id}.`);
      }),kind==="remove" ? "danger-solid" : "primary");
      if (kind!=="export") {
        const note = {enable:"Allow this reviewed card and live text edits to display in both clients.",
          disable:"Withdraw display access and retain the package files.",remove:"Permanently delete this package and its two files.",
          update:"Replace the existing files without enabling the card.",import:"Stage this package without granting access."}[kind];
        const check = el("input");
        check.type = "checkbox";
        submit.disabled = true;
        check.onchange = () => { submit.disabled = !check.checked; };
        const label = el("label",note,"card-review");
        label.prepend(check);
        actions.replaceChildren(button("Cancel",() => archive ? list() : preview(card)),submit);
        actions.before(label);
        check.focus();
      } else actions.append(submit);
    };
    body.append(actions);
    if (archive) {
      confirm(previous ? "update" : "import");
    } else if (enabled) {
      if (card.version===1) actions.append(button("Disable",() => confirm("disable")));
      confirm("export");
    } else {
      actions.append(button("Remove",() => confirm("remove"),"danger"));
      if (card.version===1) actions.append(button("Enable",() => confirm("enable"),"primary"));
      body.append(upload(card));
    }
  }
  return session;
}
