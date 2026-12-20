import { el } from "./presentation.js";
import { appendText, codeClosers, inline, readableText } from "./chat-inline.js";

export { readableText };

const blank = /^[ \t]*$/;
const fenceLine = /^ {0,3}(`{3,}|~{3,})/;
const headingLine = /^ {0,3}(#{1,6})(?:[ \t]+|$)/;
const quoteLine = /^ {0,3}>[ \t]?/;
const listLine = /^( {0,3})([-+*]|\d{1,9}[.)])(?:[ \t]+|$)/;
const maxContainerDepth = 8;
const maxTableColumns = 32;
const previewLimit = 512;

type Paragraph = {kind: "paragraph"; node: HTMLParagraphElement; first?: string; hardBreak?: true | Text};
type Quote = {kind: "quote"; flow: Flow};
type List = {kind: "list"; node: HTMLUListElement | HTMLOListElement; marker: string; indent: number; flow: Flow};
type Fence = {kind: "fence"; marker: string; size: number; header: HTMLElement; code: HTMLElement};
type Table = {kind: "table"; rows: HTMLTableSectionElement; align: Align[]};
type ListEntry = {offset: number; marker: string; start?: number; indent: number; content: string};
type Align = "left" | "center" | "right";

function trim(text: string) {
  let start = 0, end = text.length;
  while (start < end && (text[start] === " " || text[start] === "\t")) start++;
  while (end > start && (text[end - 1] === " " || text[end - 1] === "\t")) end--;
  return start === 0 && end === text.length ? text : text.slice(start,end);
}

function headingText(text: string) {
  const clean = trim(text);
  let end = clean.length;
  while (end > 0 && clean[end - 1] === "#") end--;
  if (end === clean.length) return clean;
  return !end || clean[end - 1] === " " || clean[end - 1] === "\t" ? trim(clean.slice(0,end)) : clean;
}

function paragraphText(paragraph: Paragraph, line: string, terminated: boolean) {
  paragraph.hardBreak = undefined;
  if (terminated && line.endsWith("\\")) {
    let start = line.length - 1;
    while (start && line[start - 1] === "\\") start--;
    if ((line.length - start) % 2) {
      inline(paragraph.node,line.slice(0,-1));
      // Keep the escape literal until another line really joins this paragraph.
      paragraph.hardBreak = document.createTextNode("\\");
      paragraph.node.append(paragraph.hardBreak);
      return;
    }
  }
  if (terminated && line.endsWith("  ")) paragraph.hardBreak = true;
  inline(paragraph.node,line);
}

function stripIndent(line: string, width: number, start = 0, column = 0) {
  while (start < line.length && column < width) {
    if (line[start] === " ") column++;
    else if (line[start] === "\t") column += 4 - column % 4;
    else break;
    start++;
  }
  if (column < width) return;
  return column === width ? line.slice(start) : " ".repeat(column - width) + line.slice(start);
}

function listEntry(line: string): ListEntry | undefined {
  const match = listLine.exec(line);
  if (!match) return;
  const [,space,marker] = match;
  const end = space.length + marker.length;
  let indent = end;
  for (let index = end; index < match[0].length; index++) indent += line[index] === "\t" ? 4 - indent % 4 : 1;
  let content = line.slice(match[0].length);
  if (indent === end || !content) indent = end + 1;
  else if (indent > end + 4) {
    indent = end + 1;
    content = stripIndent(line,indent,end,end)!;
  }
  return {offset:space.length,marker:marker.slice(-1),start:marker.length > 1 ? Number(marker.slice(0,-1)) : undefined,
    indent,content};
}

function tableCells(text: string, partial = false) {
  if (!text.includes("|")) return;
  const line = trim(text);
  const cells: string[] = [];
  let start = 0;
  let closes: Map<number, number> | undefined;
  for (let at = 0; at < line.length; at++) {
    if (line[at] === "\\" && /[\\|`]/.test(line[at + 1] ?? "")) { at++; continue; }
    if (line[at] === "`") {
      let end = at + 1;
      while (line[end] === "`") end++;
      const close = (closes ??= codeClosers(line)).get(at);
      at = (close === undefined ? end : close + end - at) - 1;
      continue;
    }
    if (line[at] !== "|") continue;
    if (at > 0) {
      if (cells.length === maxTableColumns) return;
      cells.push(trim(line.slice(start,at)));
    }
    start = at + 1;
  }
  if (!start) return;
  if (!partial && start < line.length) {
    if (cells.length === maxTableColumns) return;
    cells.push(trim(line.slice(start)));
  }
  if (cells.length) return cells;
}

function tableAlign(line: string, columns: number) {
  const cells = tableCells(line);
  if (!cells || cells.length !== columns) return;
  const align: Align[] = [];
  for (const cell of cells) {
    if (!/^:?-+:?$/.test(cell)) return;
    align.push(cell.endsWith(":") ? (cell[0] === ":" ? "center" : "right") : "left");
  }
  return align;
}

function tableRow(cells: string[], align: Align[], header = false) {
  const row = el("tr");
  for (let i = 0; i < cells.length; i++) {
    const cell = el(header ? "th" : "td");
    cell.dataset.align = align[i];
    if (header) cell.scope = "col";
    inline(cell,cells[i]);
    row.append(cell);
  }
  // One spanning cell prevents short rows from multiplying into empty DOM cells.
  if (cells.length < align.length) {
    const empty = el("td");
    empty.colSpan = align.length - cells.length;
    row.append(empty);
  }
  return row;
}

function copyButton(fence: Fence) {
  if (!fence.code.firstChild || !window.isSecureContext || typeof navigator.clipboard?.writeText !== "function") return;
  const button = el("button","Copy","chat-code-copy");
  button.type = "button";
  button.ariaLabel = "Copy code";
  button.setAttribute("aria-live","polite");
  button.onclick = async () => {
    try {
      await navigator.clipboard.writeText(fence.code.textContent ?? "");
      button.textContent = "Copied";
      button.ariaLabel = "Code copied";
    } catch {
      button.textContent = "Copy failed";
      button.ariaLabel = "Copy failed; try again";
    }
  };
  fence.header.append(button);
}

const headingTags = ["h1","h2","h3","h4","h5","h6"] as const;

// Each active container keeps just its live child. A completed line commits once;
// the only block whose tag can change is a one-line paragraph before a table
// divider (or an underline heading). Open lists, quotes and fences grow in place.
class Flow {
  private active?: Paragraph | Quote | List | Table | Fence;

  constructor(private root: HTMLElement, private depth = 0) {}

  push(line: string, terminated: boolean) {
    const active = this.active;
    const empty = blank.test(line);
    if (active?.kind === "fence") {
      const fence = fenceLine.exec(line);
      if (fence && fence[1][0] === active.marker && fence[1].length >= active.size && blank.test(line.slice(fence[0].length))) {
        copyButton(active);
        this.active = undefined;
      } else appendText(active.code,readableText(line) + (terminated ? "\n" : ""));
      return;
    }
    const quote = quoteLine.exec(line);
    if (active?.kind === "quote") {
      if (quote) {
        active.flow.push(line.slice(quote[0].length),terminated);
        return;
      }
      active.flow.finish();
      this.active = undefined;
    }
    const entry = this.depth < maxContainerDepth ? listEntry(line) : undefined;
    if (active?.kind === "list") {
      const continuation = empty ? "" : stripIndent(line,active.indent);
      if (continuation !== undefined) {
        active.flow.push(continuation,terminated);
        return;
      }
      active.flow.finish();
      if (entry && entry.marker === active.marker && entry.offset < active.indent) {
        active.flow = this.addItem(active.node,entry,terminated);
        active.indent = entry.indent;
        return;
      }
      this.active = undefined;
    }
    if (active?.kind === "table") {
      const cells = tableCells(line);
      if (cells && cells.length <= active.align.length) {
        active.rows.append(tableRow(cells,active.align));
        return;
      }
      this.active = undefined;
    }
    if (empty) { this.active = undefined; return; }

    const paragraph = this.active?.kind === "paragraph" ? this.active : undefined;
    if (paragraph?.first !== undefined) {
      if (line.includes("-") && line.includes("|")) {
        const cells = tableCells(paragraph.first);
        const align = cells && tableAlign(line,cells.length);
        if (cells && align) {
          const frame = el("div","","chat-table");
          frame.tabIndex = 0;
          frame.setAttribute("role","region");
          frame.ariaLabel = "Table";
          const table = el("table"), head = el("thead"), rows = el("tbody");
          head.append(tableRow(cells,align,true));
          table.append(head,rows);
          frame.append(table);
          paragraph.node.replaceWith(frame);
          this.active = {kind:"table",rows,align};
          return;
        }
      }
      const underline = /^ {0,3}(=+|-+)[ \t]*$/.exec(line);
      if (underline) {
        const heading = el(underline[1][0] === "=" ? "h1" : "h2");
        while (paragraph.node.firstChild) heading.append(paragraph.node.firstChild);
        paragraph.node.replaceWith(heading);
        this.active = undefined;
        return;
      }
    }
    const fence = fenceLine.exec(line);
    if (fence) {
      const info = trim(line.slice(fence[0].length));
      if (fence[1][0] === "~" || !info.includes("`")) {
        const title = info ? `Code · ${readableText(info)}` : "Code";
        const frame = el("div","","chat-code"), header = el("div","","chat-code-header");
        const pre = el("pre"), code = el("code");
        pre.tabIndex = 0;
        pre.ariaLabel = title;
        header.append(el("small",title));
        pre.append(code);
        frame.append(header,pre);
        this.root.append(frame);
        this.active = {kind:"fence",marker:fence[1][0],size:fence[1].length,header,code};
        return;
      }
    }
    const heading = headingLine.exec(line);
    if (heading) {
      const node = el(headingTags[heading[1].length - 1]);
      inline(node,headingText(line.slice(heading[0].length)));
      this.root.append(node);
      this.active = undefined;
      return;
    }
    if (quote && this.depth < maxContainerDepth) {
      const node = el("blockquote");
      const flow = new Flow(node,this.depth + 1);
      flow.push(line.slice(quote[0].length),terminated);
      this.root.append(node);
      this.active = {kind:"quote",flow};
      return;
    }
    if (entry) {
      const node = entry.start === undefined ? el("ul") : el("ol");
      if (node instanceof HTMLOListElement) node.start = entry.start!;
      const flow = this.addItem(node,entry,terminated);
      this.root.append(node);
      this.active = {kind:"list",node,marker:entry.marker,indent:entry.indent,flow};
      return;
    }
    if (paragraph) {
      paragraph.first = undefined;
      if (paragraph.hardBreak) {
        if (paragraph.hardBreak !== true) paragraph.hardBreak.remove();
        paragraph.node.append(el("br"));
      } else appendText(paragraph.node,"\n");
      paragraphText(paragraph,line,terminated);
    } else {
      const node = el("p");
      const next: Paragraph = {kind:"paragraph",node,first:line};
      paragraphText(next,line,terminated);
      this.root.append(node);
      this.active = next;
    }
  }

  private addItem(target: HTMLElement, entry: ListEntry, terminated: boolean) {
    const item = el("li");
    const flow = new Flow(item,this.depth + 1);
    let content = entry.content;
    const task = /^\[([ xX])\](?:[ \t]+|$)/.exec(content);
    if (task) {
      const box = el("input");
      box.type = "checkbox";
      box.checked = task[1] !== " ";
      box.disabled = true;
      box.ariaLabel = box.checked ? "Completed task" : "Incomplete task";
      item.className = "chat-task";
      item.append(box);
      content = content.slice(task[0].length);
    }
    flow.push(content,terminated);
    target.append(item);
    return flow;
  }

  previewState(line: string): {kind: "table"; table: Table; line: string} | {kind: "fence"} | undefined {
    const active = this.active;
    if (active?.kind === "table") return {kind:"table",table:active,line};
    if (active?.kind === "fence") {
      const possible = /^ {0,3}(`+|~+)[ \t]*$/.exec(line);
      if (possible?.[1][0] === active.marker) return {kind:"fence"};
    }
    if (active?.kind === "quote") {
      const quote = quoteLine.exec(line);
      if (quote) return active.flow.previewState(line.slice(quote[0].length));
    }
    if (active?.kind === "list") {
      const continuation = stripIndent(line,active.indent);
      if (continuation !== undefined) return active.flow.previewState(continuation);
    }
  }

  provisional() {
    if (this.active?.kind === "fence") {
      const node = el("span","","chat-provisional");
      this.active.code.append(node);
      return node;
    }
    if (this.active?.kind === "paragraph") {
      const node = el("span",this.active.hardBreak ? "" : "\n","chat-provisional");
      if (this.active.hardBreak) node.append(el("br"));
      this.active.node.append(node);
      return node;
    }
    const node = el("p","","chat-provisional");
    this.root.append(node);
    return node;
  }

  finish() {
    if (this.active?.kind === "fence") copyButton(this.active);
    if (this.active?.kind === "list" || this.active?.kind === "quote") this.active.flow.finish();
    this.active = undefined;
  }
}

class Writer {
  private flow: Flow;
  private pending = "";
  private afterCR = false;
  private high = "";
  private preview?: HTMLElement;
  private held?: "table" | "fence";
  private previewCells?: string[];
  private breaks = /[\r\n]/g;

  constructor(body: HTMLElement) { this.flow = new Flow(body); }

  append(delta: string, preview: boolean) {
    let start = this.afterCR && delta[0] === "\n" ? 1 : 0;
    this.breaks.lastIndex = start;
    this.afterCR = delta.endsWith("\r");
    for (let end = this.breaks.exec(delta); end; end = this.breaks.exec(delta)) {
      this.clearPreview();
      this.flow.push(this.pending + delta.slice(start,end.index),true);
      this.pending = "";
      if (end[0] === "\r" && delta[this.breaks.lastIndex] === "\n") this.breaks.lastIndex++;
      start = this.breaks.lastIndex;
    }
    if (start === delta.length) return;
    const rest = delta.slice(start);
    const before = this.pending;
    this.pending = before + rest;
    if (!preview) return;
    // A line can become a table row as soon as it gains a pipe. While the
    // table is open, preview only delimited cells, in the actual table. Stop
    // rescanning a long incomplete line; commit it in full at its boundary.
    if (before.length < previewLimit) {
      const prefix = before + rest.slice(0,previewLimit - before.length);
      const state = this.flow.previewState(prefix);
      if (state?.kind === "table") {
        const parsed = tableCells(state.line,true);
        const cells = parsed && parsed.length <= state.table.align.length ? parsed : undefined;
        if (this.held !== "table" || cells?.length !== this.previewCells?.length ||
            cells?.some((cell,index) => cell !== this.previewCells?.[index])) {
          this.clearPreview();
          if (cells) {
            const row = tableRow(cells,state.table.align);
            row.className = "chat-provisional";
            state.table.rows.append(row);
            this.preview = row;
            this.previewCells = cells;
          }
          this.held = "table";
        }
        return;
      }
      if (state?.kind === "fence") {
        if (this.held !== "fence") this.clearPreview();
        this.held = "fence";
        return;
      }
    } else if (this.held) return;
    // A trailing high surrogate may be the first half of the next delta's
    // printable character. Do not show it as a control escape prematurely.
    let visible = this.held ? this.pending : this.high + rest;
    if (this.held) this.clearPreview();
    const last = visible.charCodeAt(visible.length - 1);
    this.high = last >= 0xd800 && last <= 0xdbff ? visible.slice(-1) : "";
    if (this.high) visible = visible.slice(0,-1);
    if (visible) appendText(this.preview ??= this.flow.provisional(),readableText(visible));
  }

  private clearPreview() {
    this.preview?.remove();
    this.preview = undefined;
    this.high = "";
    this.held = undefined;
    this.previewCells = undefined;
  }

  finish() {
    this.clearPreview();
    if (this.pending) this.flow.push(this.pending,false);
    this.flow.finish();
  }
}

// Empty input explicitly settles the final incomplete line; no artificial
// newline is appended to code and the settled DOM is retained in place.
export function streamText(body: HTMLElement): (delta: string) => void {
  let writer: Writer | undefined = new Writer(body);
  return delta => {
    if (delta) writer?.append(delta,true);
    else {
      writer?.finish();
      writer = undefined;
    }
  };
}

export function chatText(text: string, assistant: boolean) {
  const body = el("div","","chat-text");
  if (assistant && text) {
    const writer = new Writer(body);
    writer.append(text,false);
    writer.finish();
  } else body.textContent = readableText(text);
  return body;
}
