import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const dist = new URL('../../internal/web/dist/', import.meta.url);
const fixture = `<!doctype html>
<meta charset="utf-8">
<link id="bench-style" rel="stylesheet" href="/styles.css">
<main id="chat-panel"><div id="chat-viewport"><section class="chat-content">
<ol id="chat-messages"><li class="chat-turn"><article id="answer" class="chat-message chat-answer">
<h3>Assistant</h3><div id="response"></div>
</article></li></ol></section></div></main>
<pre id="bench-result" hidden></pre>
<script type="module" src="/bench.js"></script>`;

// This function runs in the browser; only its result crosses back to Node.
function measure(chatText, streamText) {
  const result = document.getElementById('bench-result');
  try {
    if (!document.getElementById('bench-style').sheet) throw new Error('Could not load built styles.css.');
    const section = [
      '## Connection report', '',
      'Service in 東京 is **ready**; key `user_id` is stored. Café 🚦', '',
      '- Verify the connection.', '- Record the receipt.', '',
      '| Region | Result |', '| :--- | ---: |', '| 東京 | **Ready** |', '',
      '```go', 'return result, nil', '```', '', '',
    ].join('\n');
    const source = section.repeat(16) + 'Wrap up: **all checks complete**.';
    const chunks = [];
    for (let i = 0; i < source.length; i += 39) chunks.push(source.slice(i, i + 39));
    const host = document.getElementById('response');
    const layout = () => { void host.offsetHeight; };

    function renderSettled() {
      const body = chatText(source, true);
      host.append(body);
      layout();
      return body;
    }
    function renderStream() {
      const body = document.createElement('div');
      body.className = 'chat-text';
      host.append(body);
      const append = streamText(body);
      for (const chunk of chunks) {
        append(chunk);
        layout();
      }
      append('');
      layout();
      return body;
    }

    const settled = renderSettled();
    if (!settled.offsetHeight || !settled.querySelector('h2') || !settled.querySelector('li') ||
        settled.querySelector('td')?.textContent !== '東京' ||
        settled.querySelector('pre code')?.textContent.trim() !== 'return result, nil' ||
        !settled.textContent.includes('Café 🚦') ||
        settled.lastElementChild?.querySelector('strong')?.textContent !== 'all checks complete') {
      throw new Error('Settled renderer did not produce the expected Markdown and layout.');
    }
    const expected = settled.innerHTML;
    host.replaceChildren();
    const streamed = renderStream();
    if (streamed.innerHTML !== expected) throw new Error('Streamed result differs from settled Markdown.');
    const elements = 1 + streamed.querySelectorAll('*').length;

    const warmups = 3, samples = 20;
    const settledTimes = [], streamTimes = [];
    function time(render) {
      host.replaceChildren();
      layout();
      const start = performance.now();
      render();
      return performance.now() - start;
    }
    for (let i = 0; i < warmups + samples; i++) {
      const settledTime = time(renderSettled);
      const streamTime = time(renderStream);
      if (i >= warmups) {
        settledTimes.push(settledTime);
        streamTimes.push(streamTime);
      }
    }
    host.replaceChildren();
    function percentiles(times) {
      times.sort((a, b) => a - b);
      return [times[Math.ceil(times.length * 0.5) - 1], times[Math.ceil(times.length * 0.95) - 1]];
    }
    result.textContent = encodeURIComponent(JSON.stringify({
      bytes: new TextEncoder().encode(source).length, chunks: chunks.length, elements, warmups, samples,
      settled: percentiles(settledTimes), stream: percentiles(streamTimes),
    }));
  } catch (error) {
    result.textContent = encodeURIComponent(JSON.stringify({ error: error.message }));
  }
}

function dumpDOM(url, work) {
  return new Promise((resolve, reject) => {
    const browser = process.env.CHROME_BIN || 'chromium';
    const child = spawn(browser, [
      '--headless', '--dump-dom', '--window-size=1200,900', '--no-first-run',
      '--no-default-browser-check', '--disable-background-networking', '--disable-component-update',
      '--disable-breakpad', '--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
      `--user-data-dir=${join(work, 'profile')}`, url,
    ], {
      detached: true,
      stdio: ['ignore', 'pipe', 'pipe'],
      env: {
        PATH: process.env.PATH, LANG: 'C.UTF-8', HOME: work, TMPDIR: work,
        XDG_CONFIG_HOME: work, XDG_CACHE_HOME: work, XDG_DATA_HOME: work, XDG_STATE_HOME: work,
      },
    });
    let stdout = '', stderr = '', failure;
    child.stdout.setEncoding('utf8').on('data', text => { stdout += text; });
    child.stderr.setEncoding('utf8').on('data', text => { stderr = (stderr + text).slice(-4000); });
    child.once('error', error => {
      failure = error.code === 'ENOENT'
        ? new Error(`Could not find ${browser}; install Chromium or set CHROME_BIN to its executable.`)
        : error;
    });
    function stop(message) {
      failure ??= new Error(message);
      if (child.pid) {
        // Terminate renderer subprocesses along with the browser on failure.
        try { process.kill(-child.pid, 'SIGKILL'); }
        catch (error) { if (error.code !== 'ESRCH') failure = error; }
      }
    }
    const timeout = setTimeout(() => stop('Chromium timed out after 25 seconds.'), 25_000);
    const interrupt = () => stop('Chromium benchmark interrupted.');
    process.on('SIGINT', interrupt);
    process.on('SIGTERM', interrupt);
    child.once('close', (code, signal) => {
      clearTimeout(timeout);
      process.off('SIGINT', interrupt);
      process.off('SIGTERM', interrupt);
      if (failure) reject(failure);
      else if (code !== 0) reject(new Error(`Chromium failed (${signal ?? `exit ${code}`}): ${stderr.trim()}`));
      else resolve({ stdout, stderr });
    });
  });
}

async function main() {
  const [major, minor] = process.versions.node.split('.').map(Number);
  if (major < 22 || (major === 22 && minor < 19)) throw new Error('Node.js 22.19 or later is required.');
  const work = await mkdtemp(join(tmpdir(), 'tuktuk-render-'));
  let assetError;
  // Serve only the fixture and built assets, not the tuktuk app or API.
  const server = createServer(async (req, res) => {
    const path = req.url;
    if (req.method === 'GET' && path === '/') {
      res.writeHead(200, {
        'Content-Type': 'text/html; charset=utf-8',
        'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'",
      }).end(fixture);
      return;
    }
    if (req.method === 'GET' && path === '/bench.js') {
      res.writeHead(200, { 'Content-Type': 'text/javascript; charset=utf-8' }).end(
        `import { chatText, streamText } from './chat-text.js';\n(${measure})(chatText, streamText);`,
      );
      return;
    }
    if (req.method === 'GET' && (path === '/styles.css' || /^\/[a-z0-9-]+\.js$/.test(path))) {
      try {
        const css = path === '/styles.css';
        const asset = await readFile(new URL(path.slice(1), dist), 'utf8');
        res.writeHead(200, { 'Content-Type': css ? 'text/css; charset=utf-8' : 'text/javascript; charset=utf-8' })
          .end(css ? `${asset}\n#chat-panel { height: 100dvh; padding: 0 }` : asset);
        return;
      } catch (error) {
        assetError = `Could not read internal/web/dist${path} (${error.code}); run make web.`;
      }
    }
    res.writeHead(404).end();
  });
  try {
    await once(server.listen(0, '127.0.0.1'), 'listening');
    const { stdout, stderr } = await dumpDOM(`http://127.0.0.1:${server.address().port}/`, work);
    if (assetError) throw new Error(assetError);
    const encoded = /<pre id="bench-result" hidden(?:="")?>([^<]+)<\/pre>/.exec(stdout)?.[1];
    if (!encoded) throw new Error(`Chromium returned no benchmark result. ${stderr.trim()}`.trim());
    const result = JSON.parse(decodeURIComponent(encoded));
    if (result.error) throw new Error(result.error);
    console.log(`Web renderer (Chromium): ${result.bytes} UTF-8 bytes, ${result.chunks} chunks, ` +
      `${result.elements} final DOM elements; ${result.warmups} warm-ups and ${result.samples} samples per mode`);
    for (const [mode, times] of [['settled', result.settled], ['stream', result.stream]]) {
      const [p50, p95] = times.map(time => time.toFixed(2));
      console.log(`  ${mode} render + layout: p50 ${p50} ms/response, p95 ${p95} ms/response`);
    }
  } finally {
    server.close();
    server.closeAllConnections();
    await rm(work, { recursive: true, force: true });
  }
}

main().catch(error => {
  console.error(`Web renderer benchmark: ${error.message}`);
  process.exitCode = 1;
});
