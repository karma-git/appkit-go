import { Buffer } from "node:buffer";
import { createServer } from "node:http";
import { randomBytes, createHmac, timingSafeEqual } from "node:crypto";
import { readFile } from "node:fs/promises";
import { extname } from "node:path";
const key = randomBytes(32);
const accounts = new Map([
  ["learner", { attempt: 1, choices: [] }],
  ["other", { attempt: 1, choices: [] }],
]);
const bindings = new Map([
  ["browser", "learner"],
  ["mobile", "learner"],
  ["telegram:42", "learner"],
  ["telegram:43", "other"],
]);
const seen = new Set(),
  sessions = new Map();
const hmac = (k, data) => createHmac("sha256", k).update(data).digest();
// Disposable signer available only to in-process tests.
export function sign(raw) {
  return hmac(hmac("WebAppData", key), raw).toString("hex");
}
function validate(raw) {
  if (typeof raw !== "string") return false;
  const q = new URLSearchParams(raw),
    hash = q.get("hash"),
    age = Date.now() / 1000 - Number(q.get("auth_date"));
  if (
    new Set(q.keys()).size !== q.size ||
    !hash ||
    !/^[a-f0-9]{64}$/.test(hash) ||
    seen.has(hash) ||
    !(age >= 0 && age <= 300) ||
    !q.get("user")
  )
    return false;
  q.delete("hash");
  q.sort();
  if (
    !timingSafeEqual(
      Buffer.from(hash),
      Buffer.from(sign([...q].map(([k, v]) => k + "=" + v).join("\n"))),
    )
  )
    return false;
  seen.add(hash);
  try {
    const id = JSON.parse(q.get("user")).id;
    return Number.isSafeInteger(id) ? "telegram:" + id : false;
  } catch {
    return false;
  }
}
export const server = createServer(async (req, res) => {
  function send(status, value = null) {
    res.writeHead(status, {
      "Content-Type": "application/json",
      "Cache-Control": "no-store",
    });
    res.end(JSON.stringify(value));
  }
  try {
    const path = req.url.split("?")[0],
      method = req.method;
    if (path === "/api/session" || path === "/api/answers") {
      let raw = "";
      for await (const chunk of req) {
        raw += chunk;
        if (raw.length > 16000) return send(413);
      }
      const body = JSON.parse(raw || "{}");

      if (!body || typeof body !== "object" || Array.isArray(body))
        return send(400);
      if (path === "/api/session") {
        if (method !== "POST") return send(405);
        const principal =
          body.mode === "telegram"
            ? validate(body.raw)
            : ["browser", "mobile"].includes(body.mode) &&
              body.raw === "" &&
              body.mode;
        if (!principal) return send(401);
        const account = bindings.get(principal);
        if (!account) return send(403);
        const token = randomBytes(32).toString("hex");
        sessions.set("Bearer " + token, account);
        return send(200, { token });
      }
      const record = accounts.get(sessions.get(req.headers.authorization));
      if (!record) return send(401);
      if (!["GET", "DELETE", "POST"].includes(method)) return send(405);
      if (method !== "GET") {
        if (!Number.isInteger(body.attempt) || body.attempt < 1)
          return send(400);
        if (body.attempt !== record.attempt) return send(409);
        if (method === "DELETE") {
          record.choices = [];
          record.attempt++;
        } else {
          const { step, choice } = body;
          if (![0, 1, 2].includes(step) || ![0, 1, 2].includes(choice))
            return send(400);
          if (step === record.choices.length) record.choices.push(choice);
          else if (record.choices[step] !== choice) return send(409);
        }
      }
      return send(200, {
        attempt: record.attempt,
        scores: record.choices.map((choice, i) =>
          Number(choice === [1, 0, 2][i]),
        ),
      });
    }
    if (
      method !== "GET" ||
      !/^\/[\w./-]*$/.test(path) ||
      path.includes("..") ||
      /^\/api(\/|$)/.test(path)
    )
      return send(404);
    const file = ["/", "/lesson/start"].includes(path) ? "/index.html" : path;
    const data = await readFile("dist" + file);
    res.setHeader(
      "Content-Type",
      {
        ".html": "text/html; charset=utf-8",
        ".js": "application/javascript",
        ".css": "text/css",
        ".png": "image/png",
      }[extname(file)] || "application/octet-stream",
    );
    res.end(data);
  } catch (e) {
    send(e instanceof SyntaxError ? 400 : 404);
  }
});
if (import.meta.main) server.listen(4173, "127.0.0.1");
