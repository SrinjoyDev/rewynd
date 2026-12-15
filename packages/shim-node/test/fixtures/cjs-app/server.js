// A CommonJS Express app for the shim's end-to-end tests, run as `rewynd run node server.js
// <payments url>`. POST /api/orders/:id/pay makes one outbound call to the payments service,
// writes one pino log line and answers 202. It prints `listening <port>` once ready, on a free
// loopback port. The ES-module twin in ../esm-app does exactly the same through import.

const express = require('express');
const pino = require('pino');

const [payments] = process.argv.slice(2);
const log = pino();
const app = express();

app.post('/api/orders/:id/pay', async (req, res, next) => {
  try {
    const charge = await fetch(`${payments}/charges`, { method: 'POST' });
    await charge.arrayBuffer(); // the outbound span ends once its body is read
    log.info({ orderId: req.params.id, charge: charge.status }, 'payment submitted');
    res.status(202).json({ orderId: req.params.id });
  } catch (err) {
    next(err);
  }
});

const server = app.listen(0, '127.0.0.1', () => {
  process.stdout.write(`listening ${server.address().port}\n`);
});
