import { cardsPanel } from "./cards.js";
import { builtinsPanel, type BuiltinCheckpoint } from "./builtins.js";
import { workspaceShortcuts } from "./omt.js";
import { el } from "./presentation.js";
import { request } from "./state.js";

interface Layout {
  theme: "light" | "dark";
  inspectorOpen: boolean;
  accent?: "forest" | "ocean";
  density?: "regular" | "compact";
}
interface Activity {
  id: string;
  taskId: string;
  planId: string;
  stepId: string;
  phase: string;
  decision: boolean;
}

function button(label: string, action: () => void) {
  const control = el("button", label);
  control.type = "button";
  control.onclick = action;
  return control;
}

function activityPanel(dialog: HTMLDialogElement) {
  const panel = el("section");
  const list = el("div", "", "activity-list");
  const status = el("p");
  status.role = "status";
  const search = el("input");
  search.type = "search";
  search.placeholder = "Search by workflow, step, phase or ID";
  search.ariaLabel = "Search tasks";
  const limit = 20;
  let offset = 0;
  let decisions = false;
  let current: AbortController | undefined;
  let timer: number | undefined;
  function stop() {
    window.clearTimeout(timer);
    current?.abort();
  }
  async function load(start: number) {
    stop();
    const {signal} = current = new AbortController();
    const query = new URLSearchParams({offset:String(start),limit:String(limit),q:search.value});
    if (decisions) query.set("decisions", "1");
    status.textContent = "Loading tasks…";
    list.replaceChildren();
    prev.disabled = next.disabled = true;
    try {
      const page = await request<{items: Activity[]; more: boolean}>(`v1/activity?${query}`,undefined,"GET",signal);
      if (signal.aborted) return;
      offset = start;
      for (const item of page.items) {
        const row = button("", () => {
          dialog.close();
          document.dispatchEvent(new CustomEvent("tuktuk:run", {detail:item.id}));
          document.dispatchEvent(new CustomEvent("tuktuk:task", {detail:item.taskId}));
        });
        row.append(el("strong",`${item.planId} / ${item.stepId}`),
          el("span",`${item.decision ? "Review · " : ""}${item.phase}`,item.decision ? "review-phase" : ""),
          el("code",`#${item.id.slice(0,8)} · ${item.taskId===item.id ? "Root task" : item.taskId}`));
        list.append(row);
      }
      prev.disabled = offset===0;
      next.disabled = !page.more;
      status.textContent = page.items.length ? `Tasks ${offset+1}–${offset+page.items.length} · Open a task to inspect it` : "No matching tasks.";
    } catch {
      if (!signal.aborted) status.textContent = "Unable to load tasks. Check the connection and refresh.";
    }
  }
  search.oninput = () => {
    stop();
    prev.disabled = next.disabled = true;
    list.replaceChildren();
    status.textContent = "Searching…";
    timer = window.setTimeout(() => void load(0), 150);
  };
  const prev = button("Previous", () => void load(Math.max(0,offset-limit)));
  const next = button("Next", () => void load(offset+limit));
  const controls = el("footer");
  controls.append(button("Refresh", () => void load(0)),prev,next);
  panel.append(search,status,list,controls);
  return {panel,stop,show(only: boolean) {
    decisions = only;
    search.value = "";
    void load(0);
  }};
}

function field(label: string, choices: Record<string,string>) {
  const wrapper = el("label",label);
  const select = el("select");
  for (const [value,text] of Object.entries(choices)) select.add(new Option(text,value));
  wrapper.append(select);
  return {wrapper,select};
}

function appearancePanel(layout: Layout, apply: () => void) {
  const panel = el("section");
  const theme = field("Theme",{light:"Light",dark:"Dark"});
  const accent = field("Accent",{forest:"Forest",ocean:"Ocean"});
  const density = field("Layout",{regular:"Comfortable",compact:"Compact"});
  const inspector = field("Desktop inspector",{open:"Open",closed:"Collapsed"});
  const controls = el("footer");
  const status = el("p");
  status.role = "status";
  function fill(value: Layout) {
    theme.select.value = value.theme;
    accent.select.value = value.accent ?? "forest";
    density.select.value = value.density ?? "regular";
    inspector.select.value = value.inspectorOpen ? "open" : "closed";
  }
  function read(): Layout {
    return {theme:theme.select.value==="dark" ? "dark" : "light",inspectorOpen:inspector.select.value==="open",
      accent:accent.select.value==="ocean" ? "ocean" : "forest",density:density.select.value==="compact" ? "compact" : "regular"};
  }
  function decorate() {
    document.documentElement.dataset.accent = layout.accent ?? "forest";
    document.documentElement.dataset.density = layout.density ?? "regular";
  }
  decorate();
  const file = el("input");
  file.type = "file";
  file.accept = ".json";
  file.hidden = true;
  file.onchange = async () => {
    const selected = file.files?.[0];
    if (!selected) return;
    file.value = "";
    try {
      if (selected.size>1024) throw Error();
      const data = JSON.parse(await selected.text());
      if (data.version!==1 || Object.keys(data).length!==5 || typeof data.inspectorOpen!=="boolean" ||
        !["dark","light"].includes(data.theme) || !["regular","compact"].includes(data.density) || !["forest","ocean"].includes(data.accent)) throw Error();
      fill(data);
      status.textContent = "Imported for preview. Choose Save layout to apply.";
    } catch { status.textContent = "Invalid layout. Choose a TukTuk layout file (up to 1 KiB)."; }
  };
  const download = button("Export", () => {
    const data = JSON.stringify({version:1,...read()},null,2);
    const link = el("a");
    link.href = URL.createObjectURL(new Blob([data],{type:"application/json"}));
    link.download = "tuktuk-layout.json";
    link.click();
    window.setTimeout(() => URL.revokeObjectURL(link.href),1000);
  });
  const save = button("Save layout", async () => {
    save.disabled = true;
    try {
      const stored = await request<Layout>("ui/layout",JSON.stringify(read()),"PUT");
      Object.assign(layout,stored);
      decorate();
      apply();
      status.textContent = "Layout saved.";
    } catch { status.textContent = "Could not save layout. Check the connection."; }
    finally { save.disabled = false; }
  });
  save.className = "primary";
  controls.append(button("Import",() => file.click()),download,save);
  panel.append(theme.wrapper,accent.wrapper,density.wrapper,inspector.wrapper,
    el("p","Layout files include only these settings. Move inspector cards separately as .tuk packages; access grants stay on this server."),file,status,controls);
  return {panel,show() { fill(layout); status.textContent = ""; }};
}

export function setupWorkspace(layout: Layout, apply: () => void, appendContext: (text:string)=>boolean,
  applyCheckpoint:(checkpoint:BuiltinCheckpoint, context:string)=>boolean) {
  const dialog = el("dialog", "", "workspace-tools");
  dialog.ariaLabel = "Workspace";
  dialog.id = "workspace-dialog";
  const activity = activityPanel(dialog);
  const appearance = appearancePanel(layout,apply);
  const cards = cardsPanel();
  const plugins = builtinsPanel(text => {
    if (!appendContext(text)) return false;
    dialog.close();
    return true;
  },(checkpoint,context) => {
    if (!applyCheckpoint(checkpoint,context)) return false;
    dialog.close();
    return true;
  },navigate);
  const top = el("div","","workspace-dialog-head");
  const headControls = el("div");
  headControls.append(button("Agent workspace",() => openAgent()),button("Close",() => dialog.close()));
  top.append(el("h2","Workspace"),headControls);
  const menu = el("div");
  menu.role = "group";
  menu.ariaLabel = "Workspace tools";
  const buttons = ["Activity","Approvals","Appearance","Cards","Plugins","Shortcuts"].map((label,i) => button(label,() => show(i)));
  function show(which: number) {
    buttons.forEach((control,i) => control.setAttribute("aria-pressed",String(i===which)));
    appearance.panel.hidden = which!==2;
    activity.panel.hidden = which>=2;
    cards.panel.hidden = which!==3;
    if (cards.panel.hidden) cards.stop();
    plugins.panel.hidden = which!==4;
    if (plugins.panel.hidden) plugins.stop();
    if (activity.panel.hidden) activity.stop();
    else activity.show(which===1);
    if (!appearance.panel.hidden) appearance.show();
    shortcuts.panel.hidden = which!==5;
    if (!shortcuts.panel.hidden) shortcuts.show();
  }
  function navigate(key:string) {
    const section = key==="activity" ? 0 : key==="appearance" ? 2 : key==="shortcuts" ? 5 : -1;
    if (section>=0) {
      show(section);
      if (section!==5) buttons[section].focus();
    } else if (key==="all-runs") {
      dialog.close();
      document.querySelector<HTMLButtonElement>("#workflows-mode")?.click();
    } else if (key.startsWith("run:") && /^[a-zA-Z0-9_-]{1,64}$/.test(key.slice(4))) {
      dialog.close();
      document.dispatchEvent(new CustomEvent("tuktuk:run",{detail:key.slice(4)}));
    }
  }
  function openAgent(query="") {
    show(4);
    if (!dialog.open) dialog.showModal();
    plugins.selectWorkspace(query);
  }
  const launcher = button("",() => openAgent());
  launcher.id = "agent-workspace";
  launcher.title = launcher.ariaLabel = "Agent workspace";
  launcher.setAttribute("aria-haspopup","dialog");
  launcher.setAttribute("aria-controls",dialog.id);
  const shortcuts = workspaceShortcuts(launcher,() => openAgent());
  document.addEventListener("tuktuk:omt",event => {
    const query: unknown = (event as CustomEvent<unknown>).detail;
    if (typeof query==="string" && query.length<=256 && !document.querySelector("dialog[open]")) openAgent(query);
  });
  menu.append(...buttons);
  dialog.append(top,menu,activity.panel,appearance.panel,cards.panel,plugins.panel,shortcuts.panel);
  dialog.oncancel = event => {
    if (cards.cancel() || plugins.cancel()) event.preventDefault();
  };
  dialog.onclose = () => {
    if (dialog.open) return;
    activity.stop();
    cards.stop();
    plugins.stop();
  };
  const open = button("",() => { show(0);dialog.showModal();buttons[0].focus(); });
  open.id = "workspace-tools";
  open.title = open.ariaLabel = "Activity, approvals, appearance, cards and plugins";
  open.setAttribute("aria-haspopup","dialog");
  open.setAttribute("aria-controls",dialog.id);
  const ns = "http://www.w3.org/2000/svg";
  const icon = document.createElementNS(ns,"svg");
  icon.setAttribute("viewBox","0 0 24 24");
  icon.setAttribute("aria-hidden","true");
  const line = document.createElementNS(ns,"path");
  line.setAttribute("d","M2 12h5l3-8 4 16 3-8h5");
  icon.append(line);
  open.append(icon);
  const glyph = document.createElementNS(ns,"svg");
  glyph.setAttribute("viewBox","0 0 24 24");
  glyph.setAttribute("aria-hidden","true");
  const path = document.createElementNS(ns,"path");
  path.setAttribute("d","m4 6 6 6-6 6m9 0h7");
  glyph.append(path);
  launcher.append(glyph,el("span","Agent workspace"));
  document.querySelector("#theme")!.before(open,launcher);
  document.body.append(dialog);
}
