// Minimal server for the shim-overhead benchmark — trivial endpoints so we measure the shim's
// hot-path cost (instrumentation + async export), not app or DB work: the query endpoint runs the
// same query with and without the shim, so only the shim's share of it differs.
import express from 'express';
import pg from 'pg';

const app = express();
app.use(express.json());
app.get('/ping', (_req, res) => res.json({ ok: true }));
// The console variant: one console.log per request, which the shim also records as a log.
app.get('/log', (req, res) => {
  console.log('handled %s', req.path);
  res.json({ ok: true });
});
// The query variant: one parameterised pg query per request, on the Postgres overhead.mjs starts
// (DATABASE_URL), whose bound values the shim also records as the query's params.
const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, max: 1 });
app.get('/query', async (_req, res, next) => {
  try {
    const { rows } = await pool.query('SELECT $1::int AS id, $2::text AS name', [7, 'Ada']);
    res.json(rows[0]);
  } catch (err) {
    next(err);
  }
});

const port = Number(process.env.PORT || 4555);
app.listen(port, () => process.stdout.write('READY\n'));
