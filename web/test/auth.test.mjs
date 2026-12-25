import assert from "node:assert/strict";
import test from "node:test";
import { createServer } from "vite";

test("TOS portal, direct and proxy APIs", async t => {
  const vite = await createServer({
    configFile: false, server: { middlewareMode: true, hmr: false, watch: null },
    optimizeDeps: { noDiscovery: true },
  });
  t.after(() => vite.close());
  const api = await vite.ssrLoadModule("/src/api.ts");
  const location = new URL("http://nas:18260/");
  assert.equal(api.tosLoginUrl(location), "http://nas:8181/tos/?id=pagent#/");
  assert.equal(api.tosLoginUrl(new URL("https://nas:5443/pagent/")), "https://nas:5443/tos/?id=pagent#/");
  const calls = [];
  let reply = () => Response.json({ authenticated: true, user: { name: "member" } });
  globalThis.document = { cookie: "X-Csrf-Token=check" };
  t.after(() => { delete globalThis.document; });
  t.mock.method(globalThis, "fetch", async (path, init) => {
    calls.push(path);
    assert.equal(init.credentials, "include");
    assert.equal(init.headers.get("X-Csrf-Token"), "check");
    return reply(path);
  });
  for (const prefix of ["", "/pagent", "/v2/proxy/pagent"]) {
    assert.equal((await api.initApiBase(prefix + "/")).state, "ready");
    await api.request("/api/models");
    assert.deepEqual(calls.splice(0), [prefix + "/api/auth", prefix + "/api/models"]);
  }
  reply = path => path.startsWith("/pagent/") ? new Response("404", {status:404}) : Response.json({is_login:false});
  assert.equal((await api.initApiBase("/pagent/")).state, "login");
  assert.deepEqual(calls.splice(0), ["/pagent/api/auth", "/v2/proxy/pagent/api/auth"]);
  for (const resp of [new Response("<html>"), new Response("", {status:503}), new Error("offline")]) {
    reply = () => { if (resp instanceof Error) throw resp; return resp; };
    assert.equal((await api.initApiBase("/")).state, "offline");
  }
  let locked = false;
  api.setForbiddenHandler(() => { locked = true; });
  reply = () => Response.json({error:"admin only"}, {status:403});
  await assert.rejects(api.request("/api/models"), /admin only/);
  assert.equal(locked, false);
  reply = () => Response.json({reason:"app_not_authorized"}, {status:403});
  assert.equal((await api.initApiBase("/")).state, "forbidden");
  await assert.rejects(api.request("/api/models"));
  assert.equal(locked, true);
});
