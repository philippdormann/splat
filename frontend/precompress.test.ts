import { describe, expect, test } from "bun:test";
import zlib from "node:zlib";
import { compressAsset } from "./precompress";

// Verify the build step produces byte-identical originals after decompression
// at the highest brotli/gzip levels.
describe("precompressAssets", () => {
  const plain = Buffer.from("hello precompressed assets\n".repeat(128));

  test("brotli round-trips byte-for-byte", () => {
    const { br } = compressAsset(plain);
    expect(zlib.brotliDecompressSync(br).equals(plain)).toBe(true);
  });

  test("gzip round-trips byte-for-byte", () => {
    const { gz } = compressAsset(plain);
    expect(zlib.gunzipSync(gz).equals(plain)).toBe(true);
  });
});
