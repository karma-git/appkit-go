import { checkProgress } from "./progress.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import { chromium } from "playwright-core";
import { server, sign } from "./fixture.mjs";
import { mkdir } from "node:fs/promises";
function signed(age = 0, id = 42) {
  const date = Math.floor(Date.now() / 1000) - age,
    user = JSON.stringify({ id });
  return new URLSearchParams({
    user,
    auth_date: String(date),
    hash: sign("auth_date=" + date + "\nuser=" + user),
  }).toString();
}
test("fixture and static lesson", async (t) => {
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const url = "http://127.0.0.1:" + server.address().port;
  for (const path of ["/missing.js", "/api/missing", "/_expo/missing"])
    assert.equal((await fetch(url + path)).status, 404);
  for (const method of ["GET", "POST", "DELETE"])
    assert.equal((await fetch(url + "/api/answers", { method })).status, 401);
  const login = async (raw) =>
    (
      await fetch(url + "/api/session", {
        method: "POST",
        body: JSON.stringify({ mode: "telegram", raw }),
      })
    ).status;
  const raw = signed();
  for (const invalid of [
    "",
    raw + "x",
    signed(400),
    signed(-60),
    raw + "&user=x",
    raw.replace("42%7D", "43%7D"),
  ])
    assert.equal(await login(invalid), 401);
  assert.equal(await login(raw), 200);
  assert.equal(await login(raw), 401);
  const browser = await chromium.launch({ channel: "chrome" });
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.on("pageerror", (e) => console.error(e.message));
  page.setDefaultTimeout(6000);
  const see = (text) => page.getByText(text).waitFor(),
    click = (text) => page.getByText(text).click();
  await mkdir("shots", { recursive: true });
  const shot = (name) =>
    page.screenshot({ path: "shots/" + name + ".png", fullPage: true });
  await page.goto(url + "/lesson/start");
  await see("Καλημέρα!");
  await page.reload();
  await see("Καλημέρα!");
  await checkProgress(page, "Прогресс урока", 0, 3);
  await shot("wide");
  await click("Подсказка");
  await see(/начале дня/);
  await page.getByRole("radio").first().focus();
  await page.keyboard.press("Space");
  await page.getByRole("radio", { checked: true }).waitFor();
  await click(/Ночь/);
  await shot("wide-night");
  await page.setViewportSize({ width: 390, height: 844 });
  await shot("phone-night");
  await click(/День/);
  await shot("phone");
  await page.keyboard.press("Tab");
  await shot("focus");
  await click(/Проверить/);
  await see(/Неверно/);
  await checkProgress(page, "Прогресс урока", 1, 3);
  assert.ok(
    await page
      .getByRole("radio")
      .evaluateAll((nodes) => nodes.every((n) => n.tabIndex === -1)),
  );
  await shot("wrong");
  await click(/Далее/);
  await click(/Море/);
  await page.route("**/api/answers", (r) => r.abort(), { times: 1 });
  await click(/Проверить/);
  await click("Повторить");
  await click(/Море/);
  await click(/Проверить/);
  await see(/Верно!/);
  await shot("right");
  await click(/Далее/);
  await click(/Спасибо/);
  await click(/Проверить/);
  await click(/Далее/);
  await click("Загрузить результат");
  await see("2 из 3");
  await shot("score");
  await click("Начать заново");
  await see("Καλημέρα!");
  await checkProgress(page, "Прогресс урока", 0, 3);
  // Simulate a host bootstrap before Metro on exactly one document.
  function installBridge() {
    const events = new Map();
    window.Telegram = {
      WebApp: {
        initData: new URLSearchParams(location.hash.slice(1)).get(
          "tgWebAppData",
        ),
        colorScheme: "dark",
        ready() {
          window.changeTheme = () => {
            this.colorScheme = "light";
            events.get("themeChanged")();
          };
        },
        onEvent(name, fn) {
          events.set(name, fn);
        },
        offEvent(name) {
          events.delete(name);
        },
        BackButton: { show() {}, hide() {}, onClick() {}, offClick() {} },
      },
    };
  }
  await page.route(
    url + "/",
    async (route) => {
      const response = await route.fetch();
      const body = (await response.text()).replace(
        "<head>",
        "<head><script>(" + installBridge.toString() + ")()</script>",
      );
      await route.fulfill({ response, body });
    },
    { times: 1 },
  );
  await page.goto(url + "/#tgWebAppData=" + encodeURIComponent(signed(10)));
  await see(/День/);
  await see("Καλημέρα!");
  await page.evaluate(() => window.changeTheme());
  await see(/Ночь/);

  await click(/Доброе утро/);
  await click(/Проверить/);
  await see(/Верно!/);
  async function session(mode, raw = "") {
    const response = await fetch(url + "/api/session", {
      method: "POST",
      body: JSON.stringify({ mode, raw }),
    });
    assert.equal(response.status, 200);
    return (await response.json()).token;
  }
  const browserToken = await session("browser"),
    mobile = await session("mobile"),
    other = await session("telegram", signed(15, 43));
  assert.notEqual(browserToken, mobile);
  assert.equal(await login(signed(15, 99)), 403);
  async function answers(token, method = "GET", body, status = 200) {
    const response = await fetch(url + "/api/answers", {
      method,
      headers: { Authorization: "Bearer " + token },
      body: JSON.stringify(body),
    });
    assert.equal(response.status, status);
    return response.json();
  }
  const progress = { attempt: 2, scores: [1] };
  for (const token of [browserToken, mobile])
    assert.deepEqual(await answers(token), progress);
  assert.deepEqual(await answers(other), { attempt: 1, scores: [] });
  // Fresh pages have no injected bridge, even after the redirect and reload.
  async function launch(path, expected, count, mode = "telegram") {
    const tab = await browser.newPage();
    tab.setDefaultTimeout(5000);
    const exchanges = [];
    tab.on("response", (response) => {
      if (response.url().endsWith("/api/session"))
        exchanges.push([
          response.request().postDataJSON().mode,
          response.status(),
        ]);
    });
    await tab.goto(url + path);
    async function verify(text, n) {
      await tab.getByText(text).waitFor();
      await checkProgress(tab, "Прогресс урока", n, 3);
      if (text === denied)
        assert.equal(await tab.getByRole("radio").count(), 0);
      assert.equal(new URL(tab.url()).pathname, "/lesson/start");
      assert.equal(new URL(tab.url()).hash, "");
    }
    await verify(expected, count);
    await tab.reload();
    await verify(
      mode === "telegram" ? denied : expected,
      mode === "telegram" ? 0 : count,
    );
    assert.deepEqual(exchanges, [
      [mode, expected === denied ? 401 : 200],
      [mode, mode === "telegram" ? 401 : 200],
    ]);
    await tab.close();
  }
  const denied = /недоступен/;
  const data = (raw) => "#tgWebAppData=" + encodeURIComponent(raw);
  await launch("/#tgWebAppVersion=8&tgWebAppPlatform=web", denied, 0);
  await launch("/lesson/start#tgWebAppPlatform=web", denied, 0);
  await launch("/" + data("invalid"), denied, 0);
  await launch("/lesson/start" + data(""), denied, 0);
  await launch("/" + data(raw), denied, 0);
  await launch("/" + data(signed(40, 43)), "Καλημέρα!", 0);
  await launch("/lesson/start" + data(signed(50)), "Η θάλασσα", 1);
  await launch("/", "Η θάλασσα", 1, "browser");
  const first = { attempt: 2, step: 0, choice: 1 };
  assert.deepEqual(await answers(mobile, "POST", first), progress);
  await answers(mobile, "POST", { ...first, choice: 0 }, 409);
  await answers(other, "DELETE", { attempt: 1 });
  assert.deepEqual(await answers(browserToken), progress);
  await answers(browserToken, "DELETE", { attempt: 2 });
  await answers(mobile, "POST", first, 409);
  await answers(mobile, "DELETE", { attempt: 2 }, 409);
  await page.reload();
  await see(/недоступен/);
  assert.equal(await page.evaluate(() => Boolean(window.Telegram)), false);
});
