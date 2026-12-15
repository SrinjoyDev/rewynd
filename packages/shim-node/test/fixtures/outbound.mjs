// A short script for the shim's tests: one outbound GET to the URL in argv[2], then it ends on
// its own, or with `exit` in argv[3] it calls process.exit() as soon as the response is read.

import http from 'node:http';

const [url, mode] = process.argv.slice(2);
http.get(url, (res) => {
  res.resume();
  res.on('end', () => {
    process.stdout.write(`status ${res.statusCode}\n`);
    if (mode === 'exit') process.exit(0);
  });
});
