// A minimal HTTP app for the shim's tests. Answers every request with 200 and prints
// `listening <port>` once ready, then `served <path>` once each response has finished (after the
// shim's own instrumentation has ended the request's span). Listens on argv[2], else a free port.

import http from 'node:http';

const server = http.createServer((req, res) => {
  res.on('finish', () => process.stdout.write(`served ${req.url}\n`));
  res.end('ok');
});
server.listen(Number(process.argv[2] ?? 0), '127.0.0.1', () => {
  process.stdout.write(`listening ${server.address().port}\n`);
});
