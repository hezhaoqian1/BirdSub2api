import assert from "node:assert/strict";
import { webcrypto } from "node:crypto";
import { afterEach, test } from "node:test";
import worker from "./worker.js";

const SECRET = "test-secret-test-secret-test-secret!";
const env = { MEDIA_DOWNLOAD_SECRET: SECRET };
const realFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = realFetch; });

async function link(payload, secret = SECRET) {
  const encoder = new TextEncoder();
  const digest = await webcrypto.subtle.digest("SHA-256", encoder.encode(secret));
  const key = await webcrypto.subtle.importKey("raw", digest, "AES-GCM", false, ["encrypt"]);
  const iv = webcrypto.getRandomValues(new Uint8Array(12));
  const sealed = await webcrypto.subtle.encrypt(
    { name: "AES-GCM", iv, additionalData: encoder.encode("media-download-v1") }, key, encoder.encode(JSON.stringify(payload)));
  return `https://dl.example.com/${Buffer.concat([iv, Buffer.from(sealed)]).toString("base64url")}/task_1.mp4`;
}
const later = () => Math.floor(Date.now() / 1000) + 60;

test("streams the file with range and hides upstream headers", async () => {
  let seen;
  globalThis.fetch = async (url, init) => {
    seen = { url, range: init.headers.get("range"), auth: init.headers.get("authorization") };
    return new Response("abc", { status: 206, headers: { "content-type": "video/mp4", "content-range": "bytes 0-2/9", server: "vendor", "set-cookie": "a=b" } });
  };
  const response = await worker.fetch(new Request(await link({ u: "https://cdn.vendor.example/v.mp4", e: later() }), { headers: { range: "bytes=0-2", authorization: "Bearer sk" } }), env);
  assert.deepEqual(seen, { url: "https://cdn.vendor.example/v.mp4", range: "bytes=0-2", auth: null });
  assert.equal(response.status, 206);
  assert.equal(await response.text(), "abc");
  assert.equal(response.headers.get("content-range"), "bytes 0-2/9");
  assert.equal(response.headers.get("server"), null);
  assert.equal(response.headers.get("set-cookie"), null);
  assert.equal(response.headers.get("content-disposition"), 'inline; filename="task_1.mp4"');
});

test("rejects expired, tampered and foreign links without calling upstream", async () => {
  globalThis.fetch = async () => assert.fail("must not call upstream");
  const status = async (url) => (await worker.fetch(new Request(url), env)).status;
  assert.equal(await status(await link({ u: "https://a.example/v", e: 1 })), 410);
  assert.equal(await status(await link({ u: "https://a.example/v", e: later() }, "another-secret-another-secret-1234")), 404);
  assert.equal(await status("https://dl.example.com/not-a-token/x.mp4"), 404);
  assert.equal(await status("https://dl.example.com/"), 404);
});

test("does not leak upstream errors", async () => {
  globalThis.fetch = async () => new Response("vendor.example says no", { status: 403 });
  const response = await worker.fetch(new Request(await link({ u: "https://vendor.example/v", e: later() })), env);
  assert.equal(response.status, 410);
  assert.ok(!(await response.text()).includes("vendor"));
});

// 用网关实际生成的链接验证两边格式一致：GATEWAY_LINK 由 Go 测试产出。
test("opens a link built by the gateway", { skip: !process.env.GATEWAY_LINK }, async () => {
  let seen;
  globalThis.fetch = async (url) => { seen = url; return new Response("ok"); };
  const response = await worker.fetch(new Request(process.env.GATEWAY_LINK), env);
  assert.equal(response.status, 200);
  assert.equal(seen, "https://cdn.vendor.example/a/b.mp4?sig=1&x=2");
});
