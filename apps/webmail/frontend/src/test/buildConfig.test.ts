// @vitest-environment node

// Build-shape guard for the service worker.
//
// The SW is the one artifact whose module format is load-bearing:
// registerServiceWorker() calls navigator.serviceWorker.register("/sw.js")
// without `{ type: "module" }`, so /sw.js has to be a classic script. It
// once was not -- listing it as a second input of the app build made
// Rollup emit ES modules and split shared code into a chunk, so sw.js
// opened with an `import` statement and every registration died with
// "Cannot use import statement outside a module": no offline shell, no
// push, on every deploy.
//
// The assertion that actually catches the original regression is the
// app-config one at the bottom: the ES-module sw.js came from the app
// build owning the SW entry. The build assertions below are the standing
// invariants -- one executable chunk, no module syntax, parseable as a
// classic script -- which is what a future chunk-splitting change would
// break.

import { fileURLToPath } from "node:url";
import { Script } from "node:vm";

import { beforeAll, describe, expect, it } from "vitest";
import { build, resolveConfig, type Rollup } from "vite";

const root = fileURLToPath(new URL("../..", import.meta.url));

type BuildOutput = Array<Rollup.OutputAsset | Rollup.OutputChunk>;

async function buildServiceWorker(): Promise<BuildOutput> {
  const result = (await build({
    root,
    configFile: `${root}/vite.config.sw.ts`,
    logLevel: "silent",
    build: { write: false },
  })) as Rollup.RollupOutput | Rollup.RollupOutput[];

  const outputs = Array.isArray(result) ? result : [result];
  return outputs.flatMap((output) => output.output);
}

function serviceWorkerChunk(output: BuildOutput): Rollup.OutputChunk {
  const sw = output.find(
    (c): c is Rollup.OutputChunk =>
      c.type === "chunk" && c.fileName === "sw.js",
  );
  if (!sw) {
    throw new Error(
      `sw.js missing from build output: ${output.map((c) => c.fileName).join(", ")}`,
    );
  }
  return sw;
}

describe("service worker build", () => {
  let output: BuildOutput;
  let sw: Rollup.OutputChunk;

  beforeAll(async () => {
    output = await buildServiceWorker();
    sw = serviceWorkerChunk(output);
  });

  it("emits one executable chunk and its source map", () => {
    expect(output.map((item) => item.fileName)).toEqual([
      "sw.js",
      "sw.js.map",
    ]);
    expect(
      output.filter((item) => item.type === "chunk").map((item) => item.fileName),
    ).toEqual(["sw.js"]);
  });

  it("emits no module syntax a classic worker cannot evaluate", () => {
    expect(sw.code).not.toMatch(/^\s*import[\s{('"*]/m);
    expect(sw.code).not.toMatch(/^\s*export[\s{*]/m);
  });

  it("parses as a classic script", () => {
    expect(() => new Script(sw.code)).not.toThrow();
  });
});

describe("app build config", () => {
  // The app build owning the SW entry is what produced the ES-module
  // sw.js in the first place, so keep it out. Resolving the config is
  // enough here -- no need to run the (slow) app build to know which
  // entries it would emit.
  it("does not list the service worker as an entry", async () => {
    const config = await resolveConfig(
      { root, configFile: `${root}/vite.config.ts` },
      "build",
    );

    const input = config.build.rollupOptions?.input;
    expect(JSON.stringify(input ?? null)).not.toContain("sw.ts");
    expect(Object.keys((input ?? {}) as Record<string, string>)).toEqual([
      "index",
    ]);
  });
});
