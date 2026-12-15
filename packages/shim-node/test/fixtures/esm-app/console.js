// An ES-module Express app for the console capture tests (test/console.test.mjs), run as `node
// console.js` with the shim. It writes one console.log as it starts, outside any request, and
// prints `listening <port>` through process.stdout.write once ready, on a free loopback port. Each
// route ends with one pino line, which arrives after the console records the route made.
//   GET /api/users    console.log, console.warn and console.error, like a handler listing users
//   GET /api/formats  every captured method, with format strings, several arguments and objects
//   GET /api/quiet    writes to process.stderr and process.stdout, logs an object whose own
//                     inspect calls console.log, and calls console.trace

import express from 'express';
import { inspect } from 'node:util';
import pino from 'pino';

const log = pino();
const app = express();

console.log('console app starting');

app.get('/api/users', (_req, res) => {
  console.log('listing users');
  console.warn('users query took %d ms', 120);
  console.error('x');
  log.info('users listed');
  res.json([{ id: 1, name: 'Ada' }]);
});

app.get('/api/formats', (_req, res) => {
  const user = { id: 7, roles: ['admin'], profile: { address: { city: { name: 'Pune' } } } };
  console.trace('trace %s', 'here');
  console.debug('debug line');
  console.log('%s=%d', 'n', 3);
  console.info('multiple', 'arguments', 42, true, null);
  console.log('user', user);
  console.dir(user, { depth: 0 });
  console.warn('warn line');
  console.error('error line');
  log.info('formats done');
  res.json({ ok: true });
});

app.get('/api/quiet', (_req, res) => {
  process.stderr.write('[rewynd] a message the shim writes to stderr\n');
  process.stdout.write('a line written to stdout\n');
  const loud = {
    [inspect.custom]() {
      console.log('inspecting loud');
      return 'loud';
    },
  };
  console.log(loud);
  console.trace('traced');
  log.info('quiet done');
  res.json({ ok: true });
});

const server = app.listen(0, '127.0.0.1', () => {
  process.stdout.write(`listening ${server.address().port}\n`);
});
