// An ES-module Express app for the parameter capture tests (test/params.test.mjs), run as `node
// params.js <postgres url>` with the shim, or under rewynd run. Each route runs one parameterised pg
// query on the Postgres of ./postgres.js. It prints `listening <port>` once ready, on a free
// loopback port.
//   GET  /api/users/:id/posts  SELECT … FROM posts WHERE user_id = $1
//   POST /api/login            SELECT … FROM users WHERE email = $1 AND password = $2, with the
//                              email and password of its JSON body; 200 when they match, else 401

import express from 'express';
import pg from 'pg';

const [databaseUrl] = process.argv.slice(2);
const pool = new pg.Pool({ connectionString: databaseUrl });
const app = express();
app.use(express.json());

app.get('/api/users/:id/posts', async (req, res, next) => {
  try {
    const { rows } = await pool.query('SELECT id, title FROM posts WHERE user_id = $1', [Number(req.params.id)]);
    res.json(rows);
  } catch (err) {
    next(err);
  }
});

app.post('/api/login', async (req, res, next) => {
  try {
    const { email, password } = req.body;
    const { rows } = await pool.query('SELECT id FROM users WHERE email = $1 AND password = $2', [email, password]);
    res.status(rows.length ? 200 : 401).json({ signedIn: rows.length > 0 });
  } catch (err) {
    next(err);
  }
});

const server = app.listen(0, '127.0.0.1', () => {
  process.stdout.write(`listening ${server.address().port}\n`);
});
