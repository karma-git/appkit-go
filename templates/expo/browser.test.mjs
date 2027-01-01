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
  await page.getByText(/Grid/).click();
  await page.getByText("Preview").click();
  await page.getByText("Test · Grid").waitFor();
});
