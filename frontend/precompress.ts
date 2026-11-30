import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import type { Plugin } from "vite";

// Compress at the highest levels once, at build time. The server sends the
// resulting bytes as-is, so requests cost no CPU for compression.
export function compressAsset(data: Buffer) {
  return {
    br: zlib.brotliCompressSync(data, {
      params: {
        [zlib.constants.BROTLI_PARAM_QUALITY]: zlib.constants.BROTLI_MAX_QUALITY,
      },
    }),
    gz: zlib.gzipSync(data, { level: zlib.constants.Z_BEST_COMPRESSION }),
  };
}

// Place .br/.gz next to every fingerprinted asset in the Vite output. They
// end up embedded in the Go binary by web/ and picked up by the /assets/
// handler via Accept-Encoding.
export function precompressAssets(): Plugin {
  let outDir = "";
  return {
    name: "precompress-assets",
    apply: "build",
    configResolved(config) {
      outDir = path.resolve(config.root, config.build.outDir);
    },
    closeBundle() {
      const assetsDir = path.join(outDir, "assets");
      if (!fs.existsSync(assetsDir)) return;
      for (const entry of fs.readdirSync(assetsDir, { withFileTypes: true })) {
        if (!entry.isFile() || /\.(br|gz)$/.test(entry.name)) continue;
        const file = path.join(assetsDir, entry.name);
        const { br, gz } = compressAsset(fs.readFileSync(file));
        fs.writeFileSync(`${file}.br`, br);
        fs.writeFileSync(`${file}.gz`, gz);
      }
    },
  };
}
