import { el } from "./presentation.js";

const shortcutStorage = "tuktuk-omt-shortcut";
const bindings = {off:"Off",KeyK:"Alt + Shift + K",KeyO:"Alt + Shift + O"} as const;
type Binding = keyof typeof bindings;

function savedBinding(): Binding {
  try {
    const value = localStorage.getItem(shortcutStorage) ?? "off";
    if (Object.hasOwn(bindings,value)) return value as Binding;
  } catch {} // A browser can prohibit storage; the dialog still works.
  return "off";
}

export function workspaceShortcuts(launcher:HTMLButtonElement, open:()=>void) {
  let binding = savedBinding();
  const panel = el("section","","omt-shortcuts");
  const label = el("label","Open agent workspace");
  const select = el("select");
  for (const [key,text] of Object.entries(bindings)) select.add(new Option(text,key));
  label.append(select);
  const status = el("p");
  status.role = "status";
  function describe() {
    if (binding === "off") {
      launcher.removeAttribute("aria-keyshortcuts");
      launcher.title = "Agent workspace (/omt)";
    } else {
      launcher.setAttribute("aria-keyshortcuts",`Alt+Shift+${binding.at(-1)}`);
      launcher.title = `Agent workspace (${bindings[binding]})`;
    }
  }
  select.onchange = () => {
    binding = select.value as Binding;
    describe();
    try {
      localStorage.setItem(shortcutStorage,binding);
      status.textContent = binding === "off" ? "Workspace shortcut disabled." : `Workspace shortcut: ${bindings[binding]}.`;
    } catch { status.textContent = "Shortcut changed for this page only."; }
  };
  document.addEventListener("keydown",event => {
    if (event.code !== binding || event.defaultPrevented || event.repeat || event.isComposing || !event.altKey || !event.shiftKey ||
      event.ctrlKey || event.metaKey || document.querySelector("dialog[open]")) return;
    event.preventDefault();
    open();
  });
  panel.append(el("h3","Workspace shortcuts"),label,
    el("p","Use /omt in the chat composer or select Agent workspace. In the palette, type to search, use the arrows to move and Enter to open. Escape goes back."),
    el("p","This optional key binding applies only to this browser. Your desktop may reserve a key combination before it reaches TukTuk."),status);
  describe();
  return {panel,show() { select.value = binding; status.textContent = ""; select.focus(); }};
}

export interface WorkspaceChoice {
  label:string;
  aliases:string;
  state?:string;
  open:()=>void;
}

export function workspacePalette(choices:WorkspaceChoice[], initial:string, intro:string) {
  const hero = el("div","","omt-hero");
  const title = el("strong","Agent workspace");
  hero.append(el("span","OH-MY-TUKTUK / COMMAND PALETTE","omt-overline"),title,el("p",intro.split("\n")[1] ?? intro));
  const query = el("input");
  query.type = "search";
  query.placeholder = "Find a command…";
  query.ariaLabel = "Search workspace commands";
  query.autocomplete = "off";
  query.maxLength = 256;
  query.value = initial;
  query.dataset.pluginFocus = "";
  const root = el("section","","omt-palette");
  root.ariaLabel = "Agent workspace commands";
  const results = el("div","","omt-palette-results");
  const feedback = el("p","","omt-palette-feedback");
  feedback.role = "status";
  const rows = choices.map(choice => {
    const control = el("button");
    control.type = "button";
    control.append(el("strong",choice.label));
    if (choice.state) control.append(el("span",choice.state,"omt-choice-state"));
    control.onclick = choice.open;
    results.append(control);
    return {search:`${choice.label} ${choice.aliases} ${choice.state ?? ""}`.toLowerCase(),control};
  });
  const visible:HTMLButtonElement[] = [];
  function filter() {
    const term = query.value.trim().toLowerCase();
    visible.length = 0;
    for (const {search,control} of rows) {
      control.hidden = !search.includes(term);
      if (!control.hidden) visible.push(control);
    }
    const count = visible.length;
    feedback.textContent = count ? `${count} ${count === 1 ? "command" : "commands"} · ↑ ↓ select · Enter open` : "No matching commands.";
  }
  query.oninput = filter;
  root.onkeydown = event => {
    if (event.isComposing || !["ArrowDown","ArrowUp","Enter"].includes(event.key)) return;
    if (!visible.length) return;
    const focused = document.activeElement;
    if (event.key === "Enter") {
      if (focused !== query) return;
      event.preventDefault();
      if (visible.length === 1) visible[0].click();
      else visible[0].focus();
      return;
    }
    event.preventDefault();
    const index = focused instanceof HTMLButtonElement ? visible.indexOf(focused) : -1;
    const next = index < 0 ? (event.key === "ArrowDown" ? 0 : visible.length-1) : index+(event.key === "ArrowDown" ? 1 : -1);
    (visible[next] ?? query).focus();
  };
  filter();
  root.append(hero,query,feedback,results);
  return root;
}
