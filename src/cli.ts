#!/usr/bin/env node
import { homedir } from 'node:os';
import { join } from 'node:path';
import { main } from '@earendil-works/pi-coding-agent';
import { cacheStats } from './cache-stats.ts';

process.title = 'tuktuk';
process.env.PI_CODING_AGENT = 'true';
process.env.AI_AGENT = 'tuktuk';
process.env.PI_CODING_AGENT_DIR ??= join(homedir(), '.tuktuk', 'agent');

await main(process.argv.slice(2), {
  extensionFactories: [{ name: 'tuktuk', factory: cacheStats }],
});
