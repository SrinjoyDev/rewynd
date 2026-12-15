// A real Postgres for the parameter capture tests (test/params.test.mjs): the embedded Postgres the
// express-postgres example runs on, here on a free loopback port in a temporary directory, holding
// the users and posts that params.js reads. It listens on TCP only and creates no Unix socket, so
// it writes nothing outside that directory.

import { mkdtemp, rm } from 'node:fs/promises';
import net from 'node:net';
import { tmpdir } from 'node:os';
import path from 'node:path';
import EmbeddedPostgres from 'embedded-postgres';
import pg from 'pg';

const SCHEMA = `
  CREATE TABLE users (id SERIAL PRIMARY KEY, email TEXT NOT NULL, password TEXT NOT NULL);
  CREATE TABLE posts (id SERIAL PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), title TEXT NOT NULL);
  INSERT INTO users (email, password) VALUES ('ada@example.com', 'correct horse');
  INSERT INTO posts (user_id, title) VALUES (1, 'first post'), (1, 'second post');
`;

// Starts the server and resolves with { url, stop }; stop() shuts it down and deletes its data.
export async function startPostgres() {
  const dir = await mkdtemp(path.join(tmpdir(), 'rewynd-pg-'));
  const port = await freePort();
  const output = [];
  const server = new EmbeddedPostgres({
    databaseDir: dir,
    port,
    user: 'rewynd',
    password: 'rewynd',
    persistent: false,
    postgresFlags: ['-c', 'unix_socket_directories='],
    onLog: (m) => output.push(String(m)),
    onError: (m) => output.push(String(m)),
  });
  const stop = async () => {
    await server.stop();
    await rm(dir, { recursive: true, force: true, maxRetries: 10 });
  };
  try {
    await server.initialise();
    await server.start();
    await server.createDatabase('app');
    const url = `postgresql://rewynd:rewynd@127.0.0.1:${port}/app`;
    const client = new pg.Client({ connectionString: url });
    await client.connect();
    try {
      await client.query(SCHEMA);
    } finally {
      await client.end();
    }
    return { url, stop };
  } catch (err) {
    await stop().catch(() => {});
    throw new Error(`Postgres did not start: ${err?.message ?? err}\n${output.join('')}`);
  }
}

const freePort = () =>
  new Promise((resolve) => {
    const server = net.createServer().listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
