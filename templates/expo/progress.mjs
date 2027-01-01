import assert from "node:assert/strict";

// Inspect the browser's accessibility tree, including the computed range.
export async function checkProgress(page, label, value, max) {
  await page.getByRole("progressbar", { name: label }).waitFor();
  const client = await page.context().newCDPSession(page);
  try {
    const { nodes } = await client.send("Accessibility.getFullAXTree");
    const bar = nodes.find(
      (node) => node.role.value === "progressbar" && node.name.value === label,
    );
    assert.ok(bar);
    assert.equal(bar.value.value, value);
    for (const [name, expected] of [
      ["valuemin", 0],
      ["valuemax", max],
    ]) {
      assert.equal(
        bar.properties.find((p) => p.name === name)?.value.value,
        expected,
      );
    }
  } finally {
    await client.detach();
  }
}
