import { checkProgress } from "./progress.mjs";
import assert from "node:assert/strict";
import test from "node:test";
import { chromium } from "playwright-core";
import { resolve } from "node:path";
test("preview a named workspace", async (t) => {
  const browser = await chromium.launch({ channel: "chrome" });
  t.after(() => browser.close());
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  await page.route("http://localhost/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    return route.fulfill({
      path: resolve("dist" + (path === "/" ? "/index.html" : path)),
    });
  });
  await page.goto("http://localhost/");
  await page.getByRole("textbox").fill("Test");
  await checkProgress(page, "Workspace preview", 0, 1);
  await page.keyboard.press("Tab");
  const radios = page.getByRole("radio");
  assert.equal(
    await radios.evaluateAll(
      (nodes) => nodes.filter((n) => n.tabIndex === 0).length,
    ),
    1,
  );
  await page.keyboard.press("ArrowDown");
  await page.getByRole("radio", { checked: true, name: /Grid/ }).waitFor();
  assert.ok(await radios.last().evaluate((n) => n === document.activeElement));
  await page.keyboard.press("ArrowRight");
  await page.getByRole("radio", { checked: true, name: /List/ }).waitFor();
  await page.keyboard.press("ArrowUp");
  await page.getByRole("radio", { checked: true, name: /Grid/ }).waitFor();
  await page.getByText("Preview").click();
  await page.getByText("Test · Grid").waitFor();
  await checkProgress(page, "Workspace preview", 1, 1);
  await page.getByRole("textbox").fill("");
  await checkProgress(page, "Workspace preview", 0, 1);
});
