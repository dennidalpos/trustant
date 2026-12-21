// Copyright 2025-2026 Nuvolaris Inc
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Written by Trustant into the app's node_modules for app_show
// (spec/22-mcpserver.md). It loads the app's own vite.config.* and changes only
// the output: one page, one script and at most one stylesheet, which Trustant
// then puts into a single HTML file.
import path from "node:path";
import { loadConfigFromFile, mergeConfig } from "vite";

export default async (env) => {
  const root = process.cwd();
  const loaded = await loadConfigFromFile(env, undefined, root);
  const config = mergeConfig(loaded ? loaded.config : {}, {
    base: "./",
    logLevel: "warn",
    build: {
      outDir: path.join(root, "node_modules/.trustant-mcpapp/dist"),
      emptyOutDir: true,
      assetsInlineLimit: 1024 * 1024 * 1024,
      cssCodeSplit: false,
      modulePreload: false,
      copyPublicDir: false,
      sourcemap: false,
      rollupOptions: { output: { inlineDynamicImports: true } },
    },
  });
  // Chunking options of the app's config would split the script again.
  for (const output of [config.build.rollupOptions.output].flat()) {
    delete output.manualChunks;
    output.inlineDynamicImports = true;
  }
  return config;
};
