// A mail server that takes everything and delivers nothing: each message it is given is
// written to a file, one JSON object a line, for the specs to follow its links and codes.
// It speaks just enough SMTP for Prospector's client on this machine, which needs no TLS.
import { appendFileSync, writeFileSync } from "node:fs";
import { createServer, type Server } from "node:net";

export type Mail = { to: string[]; subject: string; body: string };

// Quoted-printable's soft breaks and escapes undone, so a link wrapped across lines reads whole.
const unquote = (s: string) => s.replace(/=\r?\n/g, "").replace(/=([0-9A-F]{2})/g, (_, h: string) => String.fromCharCode(parseInt(h, 16)));

function parse(to: string[], data: string): Mail {
  const split = data.indexOf("\r\n\r\n");
  const head = split < 0 ? data : data.slice(0, split);
  const body = split < 0 ? "" : data.slice(split + 4);
  const subject = head.replace(/\r\n[ \t]+/g, " ").match(/^Subject: (.*)$/m)?.[1] ?? "";
  return { to, subject: subject.trim(), body: unquote(body) };
}

export function smtpSink(port: number, file: URL): Server {
  writeFileSync(file, "");
  const server = createServer((socket) => {
    let buffered = "";
    let to: string[] = [];
    let data: string[] | null = null;
    let auth = 0;
    const say = (line: string) => socket.write(line + "\r\n");
    say("220 a11y-sink ESMTP");
    socket.on("data", (chunk) => {
      buffered += chunk.toString("latin1");
      let at: number;
      while ((at = buffered.indexOf("\r\n")) >= 0) {
        const line = buffered.slice(0, at);
        buffered = buffered.slice(at + 2);
        if (data) {
          if (line === ".") {
            appendFileSync(file, JSON.stringify(parse(to, data.join("\r\n"))) + "\n");
            data = null;
            to = [];
            say("250 kept");
          } else data.push(line.startsWith("..") ? line.slice(1) : line);
          continue;
        }
        if (auth > 0) {
          auth--;
          say(auth > 0 ? "334 UGFzc3dvcmQ6" : "235 fine");
          continue;
        }
        const verb = line.slice(0, 4).toUpperCase();
        if (verb === "EHLO") say("250-a11y-sink\r\n250-AUTH PLAIN LOGIN\r\n250 8BITMIME");
        else if (verb === "HELO" || verb === "MAIL" || verb === "RSET" || verb === "NOOP") say("250 ok");
        else if (verb === "RCPT") {
          to.push(line.match(/<([^>]*)>/)?.[1] ?? "");
          say("250 ok");
        } else if (verb === "DATA") {
          data = [];
          say("354 go on");
        } else if (verb === "AUTH") {
          const [, kind, initial] = line.split(" ");
          if (kind?.toUpperCase() === "LOGIN") {
            auth = 2;
            say("334 VXNlcm5hbWU6");
          } else if (initial) say("235 fine");
          else {
            auth = 1;
            say("334 ");
          }
        } else if (verb === "QUIT") {
          say("221 bye");
          socket.end();
        } else say("502 not here");
      }
    });
    socket.on("error", () => socket.destroy());
  });
  server.listen(port, "127.0.0.1");
  return server;
}
