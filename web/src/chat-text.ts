import { el } from "./presentation.js";

// Keep model-provided direction overrides and terminal-style controls visible as text.
export function readableText(text: string) {
  return text.replace(/\r\n?/g,"\n").replace(/(?![\n\t])[\p{Cc}\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/gu,
    char => `\\u${char.charCodeAt(0).toString(16).padStart(4,"0")}`);
}

function inline(target: HTMLElement, text: string) {
  let index = 0;
  for (const token of text.matchAll(/`([^`\n]+)`|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*/g)) {
    const start = token.index!;
    if (start > index) target.append(text.slice(index,start));
    target.append(token[1] !== undefined ? el("code",token[1]) : token[2] !== undefined ? el("strong",token[2]) : el("em",token[3]));
    index = start + token[0].length;
  }
  if (index < text.length) target.append(text.slice(index));
  return target;
}

// This small text renderer deliberately has no raw HTML, images, or active links.
export function chatText(text: string, assistant: boolean) {
  const body = el("div","","chat-text");
  const clean = readableText(text);
  if (!assistant) {
    body.textContent = clean;
    return body;
  }
  const lines = clean.split("\n");
  const fence = /^ {0,3}(`{3,}|~{3,})\s*([\w.+-]{1,30})?\s*$/;
  const heading = /^ {0,3}#{1,6}\s+(.+)$/;
  const item = /^ {0,3}(?:([-*+])|(\d{1,7})[.)])[ \t]+(.+)$/;
  const quote = /^ {0,3}> ?(.*)$/;
  for (let index = 0; index < lines.length;) {
    const line = lines[index++];
    if (!line.trim()) continue;
    const block = fence.exec(line);
    if (block) {
      const [,run,language] = block;
      const start = index;
      while (index < lines.length) {
        const close = fence.exec(lines[index]);
        if (close && !close[2] && close[1][0] === run[0] && close[1].length >= run.length) break;
        index++;
      }
      const frame = el("div","","chat-code");
      const title = language ? `Code · ${language}` : "Code";
      const pre = el("pre");
      pre.tabIndex = 0;
      pre.ariaLabel = title;
      pre.append(el("code",lines.slice(start,index).join("\n")));
      frame.append(el("small",title),pre);
      body.append(frame);
      if (index < lines.length) index++;
      continue;
    }
    const section = heading.exec(line);
    if (section) {
      body.append(inline(el("h4"),section[1]));
      continue;
    }
    const entry = item.exec(line);
    if (entry) {
      const ordered = entry[2] !== undefined;
      const list = ordered ? el("ol") : el("ul");
      if (list instanceof HTMLOListElement) list.start = Number(entry[2]);
      list.append(inline(el("li"),entry[3]));
      while (index < lines.length) {
        const next = item.exec(lines[index]);
        if (!next || (next[2] !== undefined) !== ordered) break;
        list.append(inline(el("li"),next[3]));
        index++;
      }
      body.append(list);
      continue;
    }
    const citation = quote.exec(line);
    if (citation) {
      const content = [citation[1]];
      while (index < lines.length) {
        const next = quote.exec(lines[index]);
        if (!next) break;
        content.push(next[1]);
        index++;
      }
      body.append(inline(el("blockquote"),content.join("\n")));
      continue;
    }
    const start = index - 1;
    while (index < lines.length && lines[index].trim() && !fence.test(lines[index]) && !heading.test(lines[index]) &&
      !item.test(lines[index]) && !quote.test(lines[index])) index++;
    body.append(inline(el("p"),lines.slice(start,index).join("\n")));
  }
  return body;
}
