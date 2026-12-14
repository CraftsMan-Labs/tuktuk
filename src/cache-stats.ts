import type { ExtensionAPI } from '@earendil-works/pi-coding-agent';

export function cacheStats(pi: ExtensionAPI) {
  pi.registerFlag('cache-stats', {
    type: 'boolean',
    description: 'Write Pi input and cache token counts per assistant message as JSON lines to stderr',
  });

  pi.on('session_start', (_event, ctx) => {
    if (ctx.mode === 'tui') {
      ctx.ui.setTitle('TukTuk');
      ctx.ui.setStatus('tuktuk', 'TukTuk');
    }
  });

  pi.on('message_end', ({ message }, ctx) => {
    if (message.role !== 'assistant') return;
    // Pi reports disjoint input counts. A zero cache count may also mean not reported.
    const { input, cacheRead, cacheWrite } = message.usage;
    const totalInput = input + cacheRead + cacheWrite;
    if (ctx.mode === 'tui') {
      const detail = cacheRead ? ` · cache ${cacheRead}/${totalInput} input tokens` : '';
      ctx.ui.setStatus('tuktuk', `TukTuk${detail}`);
    }
    if (pi.getFlag('cache-stats') === true) {
      const { provider, model } = message;
      console.error(JSON.stringify({ type: 'cache-stats', provider, model, input, cacheRead, cacheWrite, totalInput }));
    }
  });
}
