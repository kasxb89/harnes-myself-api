import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";

const source = await readFile(new URL("./toapis-image-plugin.js", import.meta.url), "utf8");
const plugin = await import(`data:text/javascript;base64,${Buffer.from(source).toString("base64")}`);
const model = "yunshu-internal-gpt-image-2";
const references = Array.from({ length: 6 }, (_, index) => `https://synthetic.invalid/ref-${index}.png`);
const ratios = ["1:1", "3:2", "2:3", "4:3", "3:4", "5:4", "4:5", "16:9", "9:16", "2:1", "1:2", "21:9", "9:21"];
const context = (body, operation = "generate") => ({
  model,
  operation,
  body: { kind: "json", value: { model, prompt: "Contract fixture", ...body } },
});

test("claims the real image protocol with recoverable retained results", () => {
  assert.equal(plugin.meta.version, "1.2.2");
  assert.deepEqual(plugin.meta.protocols, [{ name: "openai_image", retainResult: true }]);
  assert.deepEqual(plugin.meta.routes.map(({ method, path }) => ({ method, path })), [
    { method: "POST", path: "/toapis/v1/images/generations" },
    { method: "GET", path: "/toapis/v1/images/generations/:task_id" },
  ]);
});

test("both protocol operations keep all 13 ratios, 3 resolutions and 6 ordered references", () => {
  for (const operation of ["generate", "edit"]) {
    for (const size of ratios) {
      for (const resolution of ["1k", "2k", "4k"]) {
        const request = context({ size, resolution, reference_images: references }, operation);
        const intent = plugin.protocols.openai_image.decodeRequest(request);
        assert.deepEqual(intent, plugin.native.decodeSubmit(request));
        assert.deepEqual(intent.requestBody, { model, prompt: "Contract fixture", n: 1, resolution, size, reference_images: references });
        const wire = plugin.buildSubmitRequest({ baseUrl: "https://synthetic.invalid", apiKey: "synthetic", requestBody: intent.requestBody });
        assert.equal(wire.url, "https://synthetic.invalid/v1/images/generations");
        assert.deepEqual(wire.body, { model: "gpt-image-2", prompt: "Contract fixture", n: 1, resolution, size, reference_images: references });
        assert.deepEqual(plugin.extractUsage({ requestBody: intent.requestBody }), { image_count: 1, resolution });
      }
    }
  }
});

test("unsupported count, reference overflow, resolution and ratio conflicts reject before any submission", () => {
  for (const body of [
    { n: 2 },
    { reference_images: [...references, "https://synthetic.invalid/overflow.png"] },
    { resolution: "8k" },
    { size: "99:99" },
    { size: "1:1", aspect_ratio: "16:9" },
    { reference_images: ["http://synthetic.invalid/private.png"] },
  ]) {
    assert.throws(() => plugin.protocols.openai_image.decodeRequest(context(body)));
  }
  assert.throws(() => plugin.protocols.openai_image.decodeRequest({ model, operation: "edit", body: { kind: "multipart", fields: {}, files: [] } }), /JSON body required/);
  assert.deepEqual(plugin.protocols.openai_image.decodeRequest(context({ size: "1024x1024" })).requestBody, {
    model, prompt: "Contract fixture", n: 1, resolution: "1k",
  });
});

test("protocol render and native query preserve all valid output images and original usage", () => {
  const delivered = [{ url: "https://synthetic.invalid/a.webp", revised_prompt: "a" }, { url: "https://synthetic.invalid/b.png" }];
  const data = { result: { data: [...delivered, { url: "" }, { url: "http://synthetic.invalid/rejected.png" }] } };
  const task = { task_id: "task_synthetic_original", status: "SUCCESS", data };
  assert.deepEqual(plugin.protocols.openai_image.render({}, task), { data: delivered });
  const legacy = plugin.native.renderTask({}, task);
  assert.equal(legacy.id, task.task_id);
  assert.equal(legacy.status, "completed");
  assert.deepEqual(legacy.result.data, delivered);
  assert.deepEqual(plugin.extractUsageOnComplete({ state: { resolution: "2k" } }, {}, data), { image_count: 2, resolution: "2k" });
  assert.deepEqual(plugin.extractUsageOnComplete({}, {}, data), { image_count: 2 });
});
