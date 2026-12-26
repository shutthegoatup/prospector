// Playwright's webServer: builds the server, gives a database of its own one member and
// one organisation, and serves the built app from it on 127.0.0.1. The database is made
// on PROSPECTOR_TEST_PG's server, as the Go tests make theirs, and dropped at the end.
import { execFileSync, spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { smtpSink } from "./smtp-sink.ts";
import { base, mailbox, member, org, port, reader, smtpPort } from "./world.ts";

const server = process.env.PROSPECTOR_TEST_PG;
if (!server) {
  console.error("set PROSPECTOR_TEST_PG to a Postgres server this may create a database on (see CLAUDE.md)");
  process.exit(1);
}
const name = `prospector_a11y_${randomBytes(4).toString("hex")}`;
const sql = (statement: string) => execFileSync("psql", [server, "-qc", statement], { stdio: "inherit" });
const database = new URL(server);
database.pathname = `/${name}`;

const dir = mkdtempSync(join(tmpdir(), "prospector-a11y-"));
const bin = join(dir, "prospector");
// A public address and a mail server, so the pages that need them (a forgotten password,
// single sign-on, the front page's form, signing) are there. The mail server is the sink
// below: an agreement's links and codes go through it, and land in mailbox.
const env: NodeJS.ProcessEnv = {
  ...process.env,
  DATABASE_URL: database.href,
  PROSPECTOR_URL: base,
  SMTP_ADDR: `127.0.0.1:${smtpPort}`,
  MAIL_FROM: "Prospector <a11y@prospector.example>",
  PROSPECTOR_OPERATORS: member.email,
};
const root = new URL("../..", import.meta.url).pathname;
const cli = (args: string[], input?: string) =>
  execFileSync(bin, args, { env, input, stdio: ["pipe", "pipe", "inherit"] })
    .toString()
    .trim();
const cleanUp = () => {
  sql(`drop database if exists ${name} with (force)`);
  rmSync(dir, { recursive: true, force: true });
};

try {
  execFileSync("go", ["build", "-o", bin, "./cmd/prospector"], { cwd: root, stdio: "inherit" });
  sql(`create database ${name}`);
  env.PROSPECTOR_SECRET_KEYS = cli(["secret-key"]);
  cli(["user", "add", member.email, member.name], member.password + "\n");
  cli(["org", "add", org.slug, org.name, `--owner=${member.email}`]);
  cli(["user", "add", reader.email, reader.name], reader.password + "\n");
  cli(["member", "add", org.slug, reader.email, "member"]);
} catch (err) {
  cleanUp();
  throw err;
}

// This server's own mail server: agreements' links and codes land in mailbox.
const sink = smtpSink(smtpPort, mailbox);
const serving = spawn(bin, ["serve", `127.0.0.1:${port}`], { env, stdio: "inherit" });
for (const signal of ["SIGINT", "SIGTERM"] as const) process.on(signal, () => serving.kill(signal));
serving.on("exit", (code) => {
  sink.close();
  cleanUp();
  process.exit(code ?? 0);
});
