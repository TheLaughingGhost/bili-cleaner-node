import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");
const extDir = path.join(rootDir, "extension");
const distDir = path.join(rootDir, "dist");
const outZip = path.join(distDir, "bili-cleaner-lite-mv3.zip");

const manifestPath = path.join(extDir, "manifest.json");
const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));

if (manifest.manifest_version !== 3) {
  throw new Error("manifest_version must be 3");
}

// Verify all referenced extension files exist
const requiredFiles = [
  manifest.background?.service_worker,
  manifest.action?.default_popup,
  ...Object.values(manifest.icons || {}),
  ...manifest.content_scripts.flatMap((cs) => [...(cs.js || []), ...(cs.css || [])])
].filter(Boolean);

for (const rel of requiredFiles) {
  const abs = path.join(extDir, rel);
  if (!fs.existsSync(abs)) {
    throw new Error(`Missing referenced extension file: ${rel}`);
  }
}

fs.mkdirSync(distDir, { recursive: true });
if (fs.existsSync(outZip)) fs.unlinkSync(outZip);

execFileSync("zip", ["-rq", outZip, "."], { cwd: extDir });
const stats = fs.statSync(outZip);
console.log(`Packed ${outZip} (${stats.size} bytes)`);
