// Opt-in macOS host regression. From the repository root, set INSPECTOR_ROOT,
// PLAYWRIGHT_ROOT and CHROMIUM to the already-installed package/binary paths,
// then run: node engine/internal/apps/testdata/inspector/check.cjs
const assert = require("node:assert/strict");
const { spawn, execFileSync } = require("node:child_process");
const { randomBytes, randomUUID } = require("node:crypto");
const fs = require("node:fs");
const net = require("node:net");
const path = require("node:path");
const { createInterface } = require("node:readline");
const { setTimeout: delay } = require("node:timers/promises");

const cases = [
  ["mail", "mail_search_messages", "Search mail", "Synthetic dispatch", {}],
  ["calendar", "calendar_search_events", "Search events", "Synthetic appointment", { start: "2026-12-10", end: "2026-12-11" }],
  ["notes", "notes_search_notes", "Search notes", "Synthetic notebook", {}],
  ["reminders", "reminders_search_reminders", "Search reminders", "Synthetic errand", { status: "all" }],
  ["whatsapp", "whatsapp_get_unread", "Unread WhatsApp messages", "Synthetic group", {}],
  ["whatsapp", "whatsapp_search_chats", "Search WhatsApp chats", "Synthetic friend", {}],
];

const children = [];
const calls = [];
let step = "startup";
let context;
let workspace;

async function until(test) {
  for (let i = 0; i < 80; i++) {
    if (await test()) return;
    await delay(100);
  }
  throw new Error("condition not met");
}

function child(cmd, args, opts) {
  const proc = spawn(cmd, args, opts);
  children.push(proc);
  return proc;
}

async function freePort() {
  const server = net.createServer();
  await new Promise((ok, fail) => server.once("error", fail).listen(0, "127.0.0.1", ok));
  const port = server.address().port;
  await new Promise(ok => server.close(ok));
  return port;
}

async function click(control, op) {
  const start = calls.length;
  await control.click();
  await until(() => calls.slice(start).includes(op));
}

async function idle(card) {
  await until(async () => !(await card.locator('[aria-busy="true"]').count()));
}

async function whatsapp(card, tool) {
  const button = label => card.getByRole("button", { name: label, exact: true }).first();
  const chat = name => card.getByRole("button", { name: new RegExp("^" + name) });
  // Narrow cards show the chat list and one chat in turn.
  const narrow = (await card.locator(".split.narrow").count()) > 0;
  const said = text => card.locator(".wall").getByText(text, { exact: true });
  const back = async () => { if (narrow) await card.getByRole("button", { name: "Back to chats" }).first().click(); };
  if (tool === "whatsapp_search_chats") {
    if (!narrow) await card.getByText("Choose a chat to read it here.", { exact: true }).waitFor();
    await card.getByRole("searchbox", { name: "Filter chats" }).fill("friend");
    assert(!(await chat("Synthetic group").isVisible()));
    await click(chat("Synthetic friend"), "whatsapp.get_chat");
    await said("Synthetic older text").waitFor();
    await card.getByRole("region", { name: "Synthetic friend" }).getByText("Start of chat", { exact: true }).waitFor();
    return { narrow };
  }
  // Unread messages arrive with the result; the photo loads through get_attachment as image content.
  if (narrow) await chat("Synthetic group").click();
  await said("3 unread messages").waitFor();
  await said("🎤 Synthetic voice transcript").waitFor();
  const thumb = card.locator(".thumb[data-image]");
  await thumb.waitFor();
  // Inspector 2.18 sets img-src 'none' for views without resource domains, unlike the MCP Apps
  // spec's img-src data:, so the card's placeholder for blocked images is what shows there.
  const image = await thumb.getAttribute("data-image");
  assert(["shown", "blocked"].includes(image));
  assert(calls.includes("whatsapp.get_attachment"));
  // A marked-unread chat shows its latest message; Earlier reads further back.
  await back();
  await chat("Synthetic friend").click();
  await said("Synthetic newer text").waitFor();
  await click(button("Earlier"), "whatsapp.get_chat");
  await said("Synthetic older text").waitFor();
  await card.getByRole("region", { name: "Synthetic friend" }).getByText("Start of chat", { exact: true }).waitFor();
  assert.equal(await said("Synthetic newer text").count(), 1);
  // A reply is sent only when the owner presses Send, to the chat on screen.
  const reply = card.getByRole("textbox", { name: "Reply to Synthetic friend" });
  const send = card.getByRole("button", { name: "Send to Synthetic friend" });
  assert(await send.isDisabled());
  await reply.fill("Synthetic reply");
  await click(send, "whatsapp.send");
  await card.getByText(/In WhatsApp on this Mac/).waitFor();
  assert.equal(await reply.inputValue(), "");
  return { narrow, image };
}

async function exercise(card, name, tool) {
  if (name === "whatsapp") return whatsapp(card, tool);
  const summary = card.locator("summary").first();
  const button = label => card.getByRole("button", { name: label, exact: true }).first();
  const open = async app => {
    const op = { Mail: "mail.open", Calendar: "calendar.open_event", Notes: "notes.open", Reminders: "reminders.open" }[app];
    await click(button("Open in " + app), op);
    await card.locator("..").getByRole("status").getByText("Opened in " + app, { exact: true }).waitFor();
  };
  if (name === "mail") {
    await click(summary, "mail.get");
    await card.getByText("Mail body from fixture", { exact: true }).waitFor();
    await open("Mail");
    const header = card.locator("header");
    assert.match(await header.textContent(), /1 unread/);
    assert.match(await summary.textContent(), /Unread\./);
    await click(button("Mark as read"), "mail.mutate");
    await button("Mark as unread").waitFor();
    assert.doesNotMatch(await header.textContent(), /unread/);
    assert.doesNotMatch(await summary.textContent(), /Unread\./);
    await click(button("Mark as unread"), "mail.mutate");
    await idle(card);
    assert(await button("Mark as unread").isVisible());
    assert((await card.getByRole("alert").allTextContents()).some(t => t.trim()));
    assert.doesNotMatch(await header.textContent(), /unread/);
  } else if (name === "calendar") {
    await summary.click();
    await card.getByText("When", { exact: true }).waitFor();
    await open("Calendar"); // Fixture accepts only the matching recurring occurrence.
  } else if (name === "notes") {
    await click(summary, "notes.read");
    await card.getByText("Note body from fixture", { exact: true }).waitFor();
    await open("Notes");
  } else {
    const check = card.getByRole("checkbox", { name: "Completed: Synthetic errand" });
    const header = card.locator("header");
    assert.match(await header.textContent(), /1 open/);
    await card.getByRole("heading", { name: /^Fixture inbox/ }).waitFor();
    for (const [value, count] of [["true", "0 open"], ["false", "1 open"]]) {
      await click(check, "reminders.complete");
      await idle(card);
      assert.equal(await check.getAttribute("aria-checked"), value);
      assert((await header.textContent()).includes(count));
    }
    await summary.click();
    await open("Reminders");
  }
}

async function run() {
  const inspector = path.resolve(process.env.INSPECTOR_ROOT);
  const pw = path.resolve(process.env.PLAYWRIGHT_ROOT);
  const executablePath = path.resolve(process.env.CHROMIUM);
  const version = require(path.join(inspector, "package.json")).version;
  assert.equal(version, "2.18.0");
  const launcher = path.join(inspector, "clients/launcher/build/index.js");
  const build = path.resolve(".build");
  fs.mkdirSync(build, { recursive: true });
  workspace = path.join(build, "inspector-" + randomUUID());
  fs.mkdirSync(workspace, { mode: 0o700 });
  function dir(name) {
    const p = path.join(workspace, name);
    fs.mkdirSync(p, { mode: 0o700 });
    return p;
  }
  const home = dir("home"), work = dir("work"), store = dir("fixture"), profile = dir("profile");
  const bin = path.join(workspace, "synthetic");
  step = "offline fixture build";
  execFileSync("go", ["build", "-o", bin, path.join(__dirname, "fixture.go")], {
    env: { ...process.env, GOPROXY: "off", GOTMPDIR: work, TMPDIR: work }, stdio: "inherit",
  });
  const env = {
    HOME: home, TMPDIR: work, TMP: work, TEMP: work, LANG: "en_US.UTF-8", TZ: "UTC",
    PATH: path.dirname(process.execPath) + ":/usr/bin:/bin", HOST: "127.0.0.1",
    MCP_STORAGE_DIR: dir("inspector"), MCP_INSPECTOR_SECRET_STORE: "memory", MCP_AUTO_OPEN_ENABLED: "false",
  };
  const fixture = child(bin, [], { cwd: store, env, stdio: ["pipe", "pipe", "ignore"] });
  createInterface({ input: fixture.stdout }).on("line", line => calls.push(line));
  await until(() => calls.includes("ready"));
  const conf = mode => path.join(store, mode + ".json");
  const endpoint = JSON.parse(fs.readFileSync(conf("on"))).mcpServers.Synthetic.url;
  assert.equal((await fetch(endpoint, { method: "POST" })).status, 401);
  function cli(mode, method, extra = []) {
    const stdout = execFileSync(process.execPath, [launcher, "--cli", "--config", conf(mode), "--method", method, ...extra, "--format", "json"], {
      cwd: home, env, timeout: 15000, stdio: ["ignore", "pipe", "pipe"],
    });
    const json = JSON.parse(stdout);
    return json.result ?? json;
  }
  step = "UI-off Inspector CLI controls";
  const { tools } = cli("off", "tools/list");
  assert(tools.length > 0 && tools.every(t => !t._meta?.ui?.resourceUri && !t._meta?.["ui/resourceUri"]));
  for (const [name, tool, , title, args] of cases) {
    step = name + " plain control";
    const result = cli("off", "tools/call", ["--tool-name", tool, "--tool-args-json", JSON.stringify(args)]);
    assert(!result.isError);
    assert.deepEqual(result.structuredContent, JSON.parse(result.content[0].text));
    assert(result.structuredContent.items.some(row => (row.subject ?? row.title ?? row.name) === title));
    step = name + " resource metadata";
    const { appInfo: info } = cli("on", "tools/call", ["--tool-name", tool, "--app-info", "--advertise-apps"]);
    assert(info.hasApp && info.resourceUri === `ui://footbridge/${name}.html`);
    assert.equal(info.resourceMimeType, "text/html;profile=mcp-app");
    assert.deepEqual(info.csp.connectDomains, []);
    assert.deepEqual(info.csp.resourceDomains, []);
    console.log("PASS plain payload and rich resource metadata", tool);
  }
  step = "loopback Inspector web host";
  const ports = await Promise.all([freePort(), freePort(), freePort()]);
  const host = child(process.execPath, [launcher, "--web", "--config", conf("on")], {
    cwd: home, stdio: "ignore", env: {
      ...env, CLIENT_PORT: String(ports[0]), MCP_SANDBOX_PORT: String(ports[1]), MCP_APP_ORIGIN_PORT: String(ports[2]),
      MCP_INSPECTOR_API_TOKEN: randomBytes(32).toString("hex"),
    },
  });
  const origin = "http://127.0.0.1:" + ports[0];
  await until(async () => { try { return (await fetch(origin)).ok; } catch { return false; } });
  assert([401, 403].includes((await fetch(origin + "/api/mcp/sessions")).status));
  const listeners = execFileSync("/usr/sbin/lsof", ["-anP", "-p", String(host.pid), "-iTCP", "-sTCP:LISTEN"], { encoding: "utf8" })
    .split("\n").filter(l => l.includes("LISTEN"));
  assert(listeners.length >= 2 && listeners.every(l => l.includes("127.0.0.1:")));

  step = "isolated browser";
  process.env.TMPDIR = work; // Playwright's own browser support files.
  const { chromium } = require(pw);
  context = await chromium.launchPersistentContext(profile, {
    executablePath, env, headless: true, chromiumSandbox: true, acceptDownloads: false, serviceWorkers: "block",
    viewport: { width: 1380, height: 960 },
    args: ["--no-proxy-server", "--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost"],
  });
  const versions = { inspector: version, chromium: context.browser().version(), playwright: require(path.join(pw, "package.json")).version, node: process.version };
  console.log(versions);
  context.setDefaultTimeout(6000);
  await context.route("**/*", route => {
    const u = new URL(route.request().url());
    return (["data:", "about:", "blob:"].includes(u.protocol) ||
      (u.protocol === "http:" && ["localhost", "127.0.0.1"].includes(u.hostname) && ports.includes(Number(u.port))))
      ? route.continue() : route.abort();
  });
  const page = context.pages()[0];
  await page.goto(origin, { waitUntil: "domcontentloaded" });
  await page.getByRole("switch", { name: 'Connect or disconnect "Synthetic"' }).press("Space");
  await page.locator('[data-testid="connection-status"][data-status="connected"]').waitFor();
  await page.getByText("Apps", { exact: true }).first().click();

  const evidence = process.env.CARD_SCREENSHOTS;
  if (evidence) fs.mkdirSync(evidence, { mode: 0o700, recursive: true });
  const cards = [];
  for (const [name, tool, title, row, args] of cases) {
    const first = calls.length;
    step = name + " Apps form";
    await page.getByPlaceholder("Search apps...").fill(tool);
    await page.getByText(title, { exact: true }).first().click();
    const form = page.getByTestId("apps-form");
    if (name === "calendar") {
      await form.getByRole("textbox").nth(0).fill(args.start);
      await form.getByRole("textbox").nth(1).fill(args.end);
    } else if (name === "reminders") {
      await form.getByLabel("status", { exact: true }).click();
      await page.getByRole("option", { name: "all", exact: true }).click();
    }
    await page.getByTestId("open-app").click();
    await page.locator('[data-testid="apps-form"][data-app-status="ready"]').waitFor();
    const card = page.frameLocator("iframe").first().frameLocator("iframe").first().locator(`main[data-view="${name}"]`);
    await card.getByText(row, { exact: true }).first().waitFor();
    step = name + " card actions";
    const observed = await exercise(card, name, tool);
    cards.push({ name, tool, title: row, nativeCalls: calls.slice(first), ...observed });
    if (evidence) await card.screenshot({ path: path.join(evidence, tool + ".png") });
    console.log("PASS rendered and clicked", name);
  }
  if (evidence) fs.writeFileSync(path.join(evidence, "result.json"), JSON.stringify({
    versions, result: "passed", plainTextMatchesStructured: true, isolatedFixture: true, cards,
  }, null, 2) + "\n", { mode: 0o600 });
}

run().catch(() => {
  // Host subprocess errors and URLs can contain access tokens. Never echo them.
  console.error("FAILED:", step);
  process.exitCode = 1;
}).finally(async () => {
  if (context) await context.close().catch(() => {});
  for (const p of children.reverse()) {
    if (p.exitCode !== null || p.signalCode) continue;
    p.kill("SIGTERM");
    await Promise.race([new Promise(ok => p.once("exit", ok)), delay(1200)]);
    if (p.exitCode === null && !p.signalCode) p.kill("SIGKILL");
  }
  if (workspace) fs.rmSync(workspace, { recursive: true, force: true });
});
