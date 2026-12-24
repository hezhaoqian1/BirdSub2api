// 图片 / 视频成片下载服务（Cloudflare Worker）。
//
// 网关把上游链接用 AES-256-GCM 加密后放进 https://<下载域名>/<token>/<文件名>，
// 这里解密、检查有效期，再把文件直接转给客户。客户看不到上游地址，文件也不经过网关。
// 加密格式见 backend/internal/service/media_download_link.go，改动要两边一起改。

const AAD = new TextEncoder().encode("media-download-v1");
const PASS_REQUEST = ["range", "if-range"];
const PASS_RESPONSE = [
  "content-type",
  "content-length",
  "content-range",
  "accept-ranges",
  "etag",
  "last-modified",
];

function fail(status, message) {
  return new Response(JSON.stringify({ error: { message } }), {
    status,
    headers: { "content-type": "application/json; charset=utf-8", "cache-control": "no-store" },
  });
}

function decodeBase64Url(text) {
  const raw = atob(text.replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(raw, (char) => char.charCodeAt(0));
}

async function openToken(token, secret) {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(secret));
  const key = await crypto.subtle.importKey("raw", digest, "AES-GCM", false, ["decrypt"]);
  const sealed = decodeBase64Url(token);
  const plain = await crypto.subtle.decrypt(
    { name: "AES-GCM", iv: sealed.subarray(0, 12), additionalData: AAD },
    key,
    sealed.subarray(12),
  );
  return JSON.parse(new TextDecoder().decode(plain));
}

export default {
  async fetch(request, env) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      return fail(405, "只支持 GET (method not allowed)");
    }
    const [, token, fileName = "file"] = new URL(request.url).pathname.split("/");
    if (!token || !env.MEDIA_DOWNLOAD_SECRET) {
      return fail(404, "链接无效 (invalid link)");
    }
    let payload;
    try {
      payload = await openToken(token, env.MEDIA_DOWNLOAD_SECRET);
    } catch {
      return fail(404, "链接无效 (invalid link)");
    }
    if (!(payload.e > Date.now() / 1000)) {
      return fail(410, "链接已过期，请重新查询任务获取新链接 (link expired, query the task again)");
    }

    const headers = new Headers();
    for (const name of PASS_REQUEST) {
      const value = request.headers.get(name);
      if (value) headers.set(name, value);
    }
    let upstream;
    try {
      upstream = await fetch(payload.u, { method: request.method, headers });
    } catch {
      return fail(502, "下载失败，请稍后重试 (download failed, please retry later)");
    }
    if (!upstream.ok && upstream.status !== 416) {
      await upstream.body?.cancel();
      return upstream.status === 404 || upstream.status === 403 || upstream.status === 410
        ? fail(410, "文件已过期 (file is no longer available)")
        : fail(502, "下载失败，请稍后重试 (download failed, please retry later)");
    }

    const out = new Headers({
      "cache-control": "private, max-age=3600",
      "access-control-allow-origin": "*",
      "x-content-type-options": "nosniff",
    });
    for (const name of PASS_RESPONSE) {
      const value = upstream.headers.get(name);
      if (value) out.set(name, value);
    }
    const safeName = decodeURIComponent(fileName).replace(/[^\w.-]/g, "_");
    out.set("content-disposition", `inline; filename="${safeName}"`);
    return new Response(upstream.body, { status: upstream.status, headers: out });
  },
};
