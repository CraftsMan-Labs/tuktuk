import { el } from "./presentation.js";

// Keep controls visible, but preserve joiners and tag characters used in composed text and emoji.
const control = /(?![\n\t\u200c\u200d\u{e0020}-\u{e007f}])[\p{Cc}\p{Cf}\p{Cs}\u2028\u2029]/gu;
export function readableText(text: string) {
  return text.replace(/\r\n?/g,"\n").replace(control,char => {
    const code = char.codePointAt(0)!;
    return code <= 0xffff ? `\\u${code.toString(16).padStart(4,"0")}` : `\\u{${code.toString(16)}}`;
  });
}

export function appendText(target: HTMLElement, text: string) {
  if (!text) return;
  const last = target.lastChild;
  if (last instanceof Text && last.length + text.length <= 256) last.appendData(text);
  else target.append(text);
}

const punctuation = /[!-/:-@\[-`{-~]/;
const escapes = /\\([!-/:-@\[-`{-~])/g;
const special = /[\\`*_\[<]/;
const whitespace = /\s/;
const flank = /[\p{P}\p{S}]/u;
const autolink = /<(?:https?:\/\/|mailto:)[^<>\s]+>/iy;

// The next equal-length run is the only possible closer. Index once so a line
// of unmatched runs cannot make either inline code or table scanning quadratic.
export function codeClosers(text: string) {
  const result = new Map<number, number>();
  const last = new Map<number, number>();
  for (let end = text.length - 1; end >= 0; end--) {
    if (text[end] !== "`") continue;
    let start = end;
    while (start > 0 && text[start - 1] === "`") start--;
    const length = end - start + 1;
    const next = last.get(length);
    if (next !== undefined) result.set(start,next);
    last.set(length,start);
    end = start;
  }
  return result;
}

type Span = {tag: "em" | "strong" | "code" | "span"; end: number; start: number; close: number; url?: string};
type Delimiter = {marker: string; start: number; size: number};

// A deliberately local link grammar: nested parentheses in the destination,
// escapes and angle destinations. References/images never resolve or load.
function linkAt(text: string, start: number): Span | undefined {
  let close = start + 1;
  for (; close < text.length; close++) {
    if (text[close] === "]") break;
    if (text[close] === "[") return;
    if (text[close] === "\\" && punctuation.test(text[close + 1] ?? "")) close++;
  }
  if (text[close + 1] !== "(") return;
  let at = close + 2;
  const angled = text[at] === "<";
  const from = angled ? ++at : at;
  let nested = 0;
  for (; at < text.length; at++) {
    const char = text[at];
    if (char === "\\" && punctuation.test(text[at + 1] ?? "")) { at++; continue; }
    if (char === "[" || whitespace.test(char) || char === "<") return;
    if (angled) {
      if (char === ">") {
        if (text[at + 1] !== ")") return;
        break;
      }
    } else if (char === "(") {
      if (++nested > 8) return;
    } else if (char === ")") {
      if (!nested) break;
      nested--;
    }
  }
  if (at === text.length) return;
  return {tag:"span",start:start + 1,close,end:at + (angled ? 2 : 1),
    url:text.slice(from,at).replace(escapes,"$1")};
}

export function inline(target: HTMLElement, text: string) {
  if (!special.test(text)) { appendText(target,readableText(text)); return; }
  const spans = new Map<number, Span>();
  const delimiters: Delimiter[] = [];
  let closers: Map<number, number> | undefined;
  for (let at = 0; at < text.length;) {
    const char = text[at];
    if (char === "\\" && punctuation.test(text[at + 1] ?? "")) { at += 2; continue; }
    if (char === "[" || char === "<") {
      let link: Span | undefined;
      if (char === "[" && !(at > 0 && text[at - 1] === "!")) link = linkAt(text,at);
      else if (char === "<") {
        autolink.lastIndex = at;
        if (autolink.test(text)) link = {tag:"span",start:at + 1,close:autolink.lastIndex - 1,end:autolink.lastIndex};
      }
      if (link) { spans.set(at,link); at = link.end; continue; }
    }
    if (char !== "`" && char !== "*" && char !== "_") { at++; continue; }
    let end = at + 1;
    while (text[end] === char) end++;
    const size = end - at;
    if (char === "`") {
      const close = (closers ??= codeClosers(text)).get(at);
      if (close !== undefined) {
        spans.set(at,{tag:"code",start:end,close,end:close + size});
        end = close + size;
      }
    } else if (size <= 3) {
      const before = text[at - 1] ?? " ", after = text[end] ?? " ";
      const beforeSpace = whitespace.test(before), afterSpace = whitespace.test(after);
      const beforePunct = flank.test(before), afterPunct = flank.test(after);
      const left = !afterSpace && (!afterPunct || beforeSpace || beforePunct);
      const right = !beforeSpace && (!beforePunct || afterSpace || afterPunct);
      let use = at;
      if (right && (char === "*" || !left || afterPunct)) {
        while (use < end) {
          let i = delimiters.length - 1;
          while (i >= 0 && delimiters[i].marker !== char) i--;
          if (i < 0) break;
          const open = delimiters[i];
          const width = open.size >= 2 && end - use >= 2 ? 2 : 1;
          open.size -= width;
          const start = open.start + open.size;
          spans.set(start,{tag:width === 2 ? "strong" : "em",start:start + width,close:use,end:use + width});
          use += width;
          delimiters.length = open.size ? i + 1 : i;
        }
      }
      if (use < end && left && (char === "*" || !right || beforePunct) && delimiters.length < 12) {
        delimiters.push({marker:char,start:use,size:end - use});
      }
    }
    at = end;
  }

  const literal = (node: HTMLElement, from: number, to: number) => {
    if (from < to) appendText(node,readableText(text.slice(from,to).replace(escapes,"$1")));
  };
  function write(node: HTMLElement, from: number, to: number) {
    let plain = from;
    for (let at = from; at < to;) {
      const span = spans.get(at);
      if (!span || span.end > to) { at++; continue; }
      literal(node,plain,at);
      const child = el(span.tag,"",span.tag === "span" ? "chat-link" : "");
      if (span.tag === "code") {
        let code = text.slice(span.start,span.close);
        if (code.startsWith(" ") && code.endsWith(" ") && /[^ ]/.test(code)) code = code.slice(1,-1);
        child.textContent = readableText(code);
      } else if (span.tag === "span") {
        const label = text.slice(span.start,span.close);
        if (span.url !== undefined && label !== span.url) {
          inline(child,label);
          appendText(child,readableText(label ? ` (${span.url})` : span.url));
        } else {
          child.textContent = readableText(label);
        }
      } else write(child,span.start,span.close);
      node.append(child);
      at = plain = span.end;
    }
    literal(node,plain,to);
  }
  write(target,0,text.length);
}
