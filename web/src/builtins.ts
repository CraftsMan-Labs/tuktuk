import { pluginSession } from "./cards.js";
import { readableText } from "./chat-text.js";
import { el } from "./presentation.js";
import { workspacePalette, type WorkspaceChoice } from "./omt.js";

type Plugin = {id:string; title:string; description:string; permission:string; installed:boolean; enabled:boolean};
export type BuiltinCheckpoint = {id:string; account:string; model:string; binding:string; messages?:string[]; fork?:boolean};
type Action = {label:string; op:string; key?:string; prompt?:string; confirm?:string};
type Page = {text:string; actions:Action[]; context?:string; checkpoint?:BuiltinCheckpoint};
const json = (value:unknown) => new Blob([JSON.stringify(value)],{type:"application/json"});
const workspaceID = "omt-workspace";
const bundles = { "oh-my-tuktuk":"Default", "oh-my-tuktuk/minimal":"Minimal", "oh-my-tuktuk/developer":"Developer",
  "oh-my-tuktuk/agents":"Agents", "oh-my-tuktuk/research":"Research", "oh-my-tuktuk/full":"Full" };
type DistributionAction = "install" | "update" | "remove";
const distributionVerbs = {install:"Install",update:"Update",remove:"Remove"};

export function builtinsPanel(appendContext:(text:string)=>boolean, applyCheckpoint:(checkpoint:BuiltinCheckpoint, context:string)=>boolean,
  navigate:(key:string)=>void) {
  let detail = false;
  let fromWorkspace = false;
  let launch: string | undefined;
  let catalogItems: Plugin[] = [];
  let bundleName = "oh-my-tuktuk";
  let monitor: AbortController | undefined;
  function back() {
    if (fromWorkspace) { selectWorkspace(); return true; }
    if (!detail) return false;
    list();
    return true;
  }
  const session = pluginSession("Built-in plugins","Install individual tools or a bundle for this TukTuk home. Review each permission separately to enable access.","Manage plugins",list,
    back,() => { stopMonitor(); detail = fromWorkspace = false; launch = undefined; catalogItems = []; });
  const {body,button,status,error,run,request} = session;
  body.className = "builtin-panel";

  function stopMonitor() {
    monitor?.abort();
    monitor = undefined;
  }
  function list() {
    stopMonitor();
    let next: (()=>void) | undefined;
    void run(async signal => {
      const items:Plugin[] = await (await request(signal,"builtins")).json();
      signal.throwIfAborted();
      catalogItems = items;
      const query = launch;
      launch = undefined;
      const workspace = items.find(item => item.id===workspaceID);
      if (query !== undefined && workspace?.enabled) {
        const page = await readPage(signal,workspace,"open");
        signal.throwIfAborted();
        next = renderPalette(workspace,page,query);
        return;
      }
      catalog(items,query !== undefined);
    }).then(() => next?.());
  }
  function selectWorkspace(query="") {
    fromWorkspace = false;
    launch = query;
    if (session.unlocked()) list();
    else {
      status.textContent = "Unlock built-in plugins to open Agent workspace.";
      session.focusCode();
    }
  }
  function catalog(items:Plugin[], selectAgentWorkspace=false, focusID="") {
    catalogItems = items;
    detail = false;
    status.textContent = "";
    const heading = el("div","","card-heading");
    const installed = items.filter(item => item.installed).length;
    heading.append(el("strong",`${installed} installed / ${items.filter(item=>item.enabled).length} enabled`),button("Refresh",list));
    if (fromWorkspace) heading.prepend(button("Agent workspace",() => selectWorkspace()));
    const workspace = items.find(item => item.id===workspaceID);
    if (selectAgentWorkspace) {
      status.textContent = workspace ? workspace.installed ?
        "Review the oh-my-tuktuk permission to open Agent workspace." :
        "Install oh-my-tuktuk, then review its permission to open Agent workspace." :
        "Agent workspace is not available on this server.";
    }
    const bundle = el("section","","builtin-bundles");
    const bundleLabel = el("label","oh-my-tuktuk bundle");
    const select = el("select");
    for (const [name,label] of Object.entries(bundles)) select.add(new Option(label,name));
    select.value = bundleName;
    select.onchange = () => { bundleName = select.value; };
    bundleLabel.append(select);
    const bundleControls = el("div","","builtin-controls");
    for (const verb of ["install","update","remove"] as const) {
      const control = button(distributionVerbs[verb],() => {
        distribution(select.value,`oh-my-tuktuk · ${select.selectedOptions[0].textContent}`,verb);
      },verb==="remove" ? "danger" : "");
      control.ariaLabel = `${distributionVerbs[verb]} selected bundle`;
      bundleControls.append(control);
    }
    bundle.append(bundleLabel,bundleControls,el("p","Bundles install tools without granting access. Enable each plugin separately."));
    const search = el("input","","builtin-search");
    search.type = "search";
    search.placeholder = "Filter built-in plugins…";
    search.ariaLabel = "Filter built-in plugins";
    search.maxLength = 256;
    const rows = el("div","","builtin-inventory");
    const entries: [HTMLElement,string][] = [];
    for (const item of items) {
      const row = el("article","","builtin-row");
      const info = el("div","","builtin-info");
      const identity = el("div","","builtin-identity");
      identity.append(el("strong",item.title),el("span",item.enabled ? "Enabled" : item.installed ? "Inactive" : "Not installed",
        item.enabled ? "builtin-state is-enabled" : "builtin-state"));
      info.append(identity,el("code",item.permission),el("p",item.description));
      const controls = el("div","","builtin-controls");
      const control = button(item.enabled ? "Open" : item.installed ? "Enable" : "Install",
        () => item.enabled ? open(item) : item.installed ? permission(item) : distribution(item.id,item.title,"install"),"primary");
      control.ariaLabel = `${control.textContent} ${item.title}`;
      controls.append(control);
      if (item.id===focusID || selectAgentWorkspace && item===workspace) control.dataset.pluginFocus = "";
      if (item.enabled) {
        const disable = button("Disable",() => permission(item),"danger");
        disable.ariaLabel = `Disable ${item.title}`;
        controls.append(disable);
      }
      if (item.installed) {
        for (const verb of ["update","remove"] as const) {
          const action = button(distributionVerbs[verb],() => distribution(item.id,item.title,verb),verb==="remove" ? "danger" : "");
          action.ariaLabel = `${distributionVerbs[verb]} ${item.title}`;
          controls.append(action);
        }
      }
      row.append(info,controls);
      entries.push([row,`${item.title} ${item.id} ${item.permission} ${item.description}`.toLowerCase()]);
      rows.append(row);
    }
    const empty = el("p","No matching plugins.");
    empty.hidden = !!entries.length;
    search.oninput = () => {
      const term = search.value.trim().toLowerCase();
      let found = false;
      for (const [row,text] of entries) {
        row.hidden = !text.includes(term);
        found ||= !row.hidden;
      }
      empty.hidden = found;
    };
    body.replaceChildren(heading,bundle,search,rows,empty);
  }
  function distribution(name:string, label:string, verb:DistributionAction) {
    stopMonitor();
    detail = true;
    error.textContent = status.textContent = "";
    const title = el("strong",`${distributionVerbs[verb]} ${label}?`);
    const isBundle = name.startsWith("oh-my-tuktuk");
    const controls = el("footer");
    const submit = button(`${distributionVerbs[verb]} ${isBundle ? "bundle" : "plugin"}`,() => void run(async signal => {
      const items:Plugin[] = await (await request(signal,"builtins/distribution",json({name,action:verb}))).json();
      signal.throwIfAborted();
      catalog(items,false,isBundle ? "" : name);
      status.textContent = verb==="remove" ? `${label} removed.` :
        `${label} ${verb === "install" ? "installed" : "updated"}. Review permissions separately.`;
    }),verb==="remove" ? "danger-solid" : "primary");
    const cancel = button("Cancel",() => catalog(catalogItems));
    controls.append(cancel,submit);
    const note = verb==="remove" ?
      "This removes the selected distribution and revokes its plugin access. It does not undo past effects." +
      (isBundle ? " Bundle removal includes members shared with other presets or installed individually." : "") :
      verb==="update" ? "Reconcile with this executable. This does not download code or grant access." :
      "New plugins are installed inactive. This action does not grant permissions.";
    body.replaceChildren(title,el("p",note),controls);
    cancel.focus();
  }
  function heading(item:Plugin) {
    detail = true;
    error.textContent = status.textContent = "";
    const top = el("div","","card-heading");
    top.append(button(fromWorkspace ? "Agent workspace" : "All plugins",() => { if (fromWorkspace) selectWorkspace(); else list(); }),el("strong",item.title));
    body.replaceChildren(top);
  }
  function permission(item:Plugin) {
    stopMonitor();
    heading(item);
    const verb = item.enabled ? "Disable" : "Enable";
    const submit = button(`${verb} plugin`,() => void run(async signal => {
      const res = await request(signal,`builtins/${item.id}/permission`,json({enabled:!item.enabled,permission:item.permission}));
      const items:Plugin[] = await res.json();
      signal.throwIfAborted();
      catalog(items,false,item.id);
      status.textContent = `${item.title} ${item.enabled ? "disabled" : "enabled"}.`;
    }),item.enabled ? "danger-solid" : "primary");
    const actions = el("footer");
    actions.append(button("Cancel",list),submit);
    body.append(el("code",item.permission),el("p",item.description),el("p",item.enabled ?
      "Stop new requests. Disabling does not undo previous actions or delete saved data." :
      "This permission applies to both clients and persists after restart."),actions);
    submit.focus();
  }
  async function readPage(signal:AbortSignal,item:Plugin,op:string,key="",input=""):Promise<Page> {
    return (await request(signal,`builtins/${item.id}/run`,json({op,key,input}))).json();
  }
  function open(item:Plugin, op="open", key="", input="") {
    stopMonitor();
    void run(async signal => {
      const page = await readPage(signal,item,op,key,input);
      signal.throwIfAborted();
      if (item.id===workspaceID && op==="open") renderPalette(item,page,"");
      else render(item,page);
      if (op==="open" && (item.id==="usage" || item.id==="agents")) watch(item,page);
    });
  }
  function workspaceNavigation(key:string) {
    stopMonitor();
    fromWorkspace = true;
    if (key === "permissions") { list(); return; }
    navigate(key);
  }
  function activatePlugin(item:Plugin) {
    fromWorkspace = true;
    if (item.enabled) open(item);
    else if (item.installed) permission(item);
    else distribution(item.id,item.title,"install");
  }
  function renderPalette(item:Plugin,page:Page,query:string) {
    fromWorkspace = false;
    heading(item);
    const choices: WorkspaceChoice[] = [];
    for (const choice of page.actions) {
      if (choice.op==="workspace-nav") {
        if (choice.prompt || choice.confirm || !choice.key || choice.key.startsWith("terminal:")) continue;
        const {key} = choice;
        choices.push({label:readableText(choice.label),aliases:key==="permissions" ? "permissions plugins marketplace" :
          key==="appearance" ? "appearance theme themes layout" : key,open:() => workspaceNavigation(key)});
      } else {
        choices.push({label:readableText(choice.label),aliases:choice.op,open:() => {
          fromWorkspace = true;
          if (choice.prompt || choice.confirm) review(item,page,choice);
          else open(item,choice.op,choice.key);
        }});
      }
    }
    for (const plugin of catalogItems) {
      if (plugin.id===workspaceID) continue;
      const alias = plugin.id.replace(/^omt-/,"");
      choices.push({label:readableText(plugin.title),aliases:alias==="git" ? "git changes" :
        alias==="files" ? "files explorer" : alias==="planner" ? "planner plan" : alias,
        state:plugin.enabled ? "Ready" : plugin.installed ? "Needs permission" : "Not installed",
        open:() => activatePlugin(plugin)});
    }
    const needle = query.trim().toLowerCase();
    const exact = needle ? choices.find(choice => choice.aliases.split(" ").includes(needle)) : undefined;
    const root = workspacePalette(choices,exact ? "" : query,readableText(page.text));
    const footer = el("footer");
    footer.append(button("Disable workspace",() => permission(item),"danger"));
    body.append(root,footer);
    if (exact) return () => { if (body.contains(root)) exact.open(); };
    return undefined;
  }
  // Poll only the read-only landing pages. Never replay a tool call or
  // replace a pending review, even if a prior refresh finishes late.
  function watch(item:Plugin, previous:Page) {
    const {signal} = monitor = new AbortController();
    let timer:number;
    const poll = async () => {
      if (!document.hidden) {
        try {
          const next:Page = await (await request(signal,`builtins/${item.id}/run`,json({op:"open"}))).json();
          if (signal.aborted) return;
          if (next.text!==previous.text || JSON.stringify(next.actions)!==JSON.stringify(previous.actions)) {
            render(item,next);
            previous = next;
          }
        } catch {
          if (!signal.aborted) {
            session.stop();
            error.textContent = "Live updates stopped. Unlock plugins to check access.";
          }
          return;
        }
      }
      timer = window.setTimeout(poll,5000);
    };
    timer = window.setTimeout(poll,5000);
    signal.addEventListener("abort",()=>clearTimeout(timer),{once:true});
  }
  function render(item:Plugin, page:Page) {
    heading(item);
    const commands = el("div","","builtin-commands");
    for (const choice of page.actions) {
      commands.append(button(readableText(choice.label),() => {
        stopMonitor();
        if (choice.prompt || choice.confirm) review(item,page,choice);
        else if (item.id===workspaceID && choice.op==="workspace-nav" && choice.key) workspaceNavigation(choice.key);
        else open(item,choice.op,choice.key);
      }));
    }
    const actions = el("footer");
    actions.append(button("Disable",() => permission(item),"danger"),button("Reload home",() => open(item)));
    const context = page.context;
    const checkpoint = page.checkpoint;
    if (checkpoint) actions.append(button(context ? "Apply as draft" : checkpoint.fork ? "Apply fork" : "Resume in chat",() => {
      if (!applyCheckpoint(checkpoint,context ?? "")) error.textContent = "Finish any pending chat request and clear the existing draft before applying this checkpoint.";
    },"primary"));
    else if (context) actions.append(button("Add to draft",() => {
      if (!appendContext(context)) error.textContent = "Finish any pending chat request and leave enough space in the 16 KiB draft.";
    },"primary"));
    body.append(el("pre",readableText(page.text)),commands,actions);
  }
  function review(item:Plugin, page:Page, choice:Action) {
    heading(item);
    const cancel = button("Cancel",() => render(item,page));
    const actions = el("footer");
    const title = el("strong",readableText(choice.label));
    const confirm = (value:string) => {
      if (!choice.confirm) { open(item,choice.op,choice.key,value); return; }
      const approve = button("Confirm action",() => open(item,choice.op,choice.key,value),"primary");
      body.replaceChildren(title);
      if (!choice.prompt) body.append(el("pre",readableText(page.text)));
      body.append(el("p",readableText(choice.confirm)));
      if (choice.prompt) body.append(el("pre",readableText(JSON.stringify(value))));
      actions.replaceChildren(cancel,approve);
      body.append(actions);
      cancel.focus();
    };
    if (!choice.prompt) { confirm(""); return; }
    const label = el("label",readableText(choice.prompt));
    const field = el("textarea");
    field.rows = 5;
    field.spellcheck = false;
    field.autocomplete = "off";
    label.append(field);
    actions.append(cancel,button(choice.confirm ? "Review" : "Continue",() => {
      if (new TextEncoder().encode(field.value).length>16384) {
        error.textContent = "Input must fit within 16 KiB.";
        return;
      }
      error.textContent = "";
      confirm(field.value);
    },"primary"));
    body.append(title,label,actions);
    field.focus();
  }
  return {...session,selectWorkspace};
}
