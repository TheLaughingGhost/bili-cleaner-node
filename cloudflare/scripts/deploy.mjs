#!/usr/bin/env node
/**
 * Automated Cloudflare Workers + D1 deployment script.
 * Requires CLOUDFLARE_API_TOKEN in environment (CLOUDFLARE_ACCOUNT_ID auto-discovered if unset).
 */
import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const cfDir = path.resolve(__dirname, "..");
const wranglerTomlPath = path.join(cfDir, "wrangler.toml");
const shardsManifest = path.join(cfDir, "public", "shards", "manifest.json");
const DB_NAME = process.env.CF_D1_NAME || "laughing-ghost-skip-db";

async function cfApi(apiPath, options = {}) {
  const token = process.env.CLOUDFLARE_API_TOKEN;
  if (!token) {
    throw new Error("Missing CLOUDFLARE_API_TOKEN environment variable.");
  }
  const resp = await fetch(`https://api.cloudflare.com/client/v4${apiPath}`, {
    ...options,
    headers: {
      Authorization: `Bearer ${token}`,
      "Content-Type": "application/json",
      ...(options.headers || {})
    }
  });
  const data = await resp.json();
  if (!resp.ok || !data.success) {
    const msg = (data.errors || []).map((e) => `${e.code}: ${e.message}`).join("; ") || resp.statusText;
    throw new Error(`Cloudflare API ${apiPath} failed: ${msg}`);
  }
  return data.result;
}

async function resolveAccountId() {
  if (process.env.CLOUDFLARE_ACCOUNT_ID) return process.env.CLOUDFLARE_ACCOUNT_ID;
  const accounts = await cfApi("/accounts");
  if (!accounts || accounts.length === 0) {
    throw new Error("No Cloudflare accounts accessible with this API token.");
  }
  return accounts[0].id;
}

async function ensureD1Database(accountId) {
  const existing = await cfApi(`/accounts/${accountId}/d1/database?name=${encodeURIComponent(DB_NAME)}`);
  const match = (existing || []).find((db) => db.name === DB_NAME);
  if (match) {
    console.log(`Found existing D1 database: ${match.name} (${match.uuid})`);
    return match.uuid;
  }
  const created = await cfApi(`/accounts/${accountId}/d1/database`, {
    method: "POST",
    body: JSON.stringify({ name: DB_NAME })
  });
  console.log(`Created D1 database: ${created.name} (${created.uuid})`);
  return created.uuid;
}

function writeWranglerConfigWithD1(databaseId) {
  const base = `name = "bili-cleaner"
main = "src/worker.js"
compatibility_date = "2026-01-01"

[assets]
directory = "./public"
binding = "ASSETS"
run_worker_first = ["/health", "/api/*"]

[vars]
NODE_NAME = "bili-cleaner-cf-node"
VOTER_SALT = "laughing-ghost-cf-salt-v1"

[[d1_databases]]
binding = "DB"
database_name = "${DB_NAME}"
database_id = "${databaseId}"
`;
  fs.writeFileSync(wranglerTomlPath, base, "utf8");
}

function runWrangler(args, envExtra = {}) {
  execFileSync("npx", ["--yes", "wrangler@latest", ...args], {
    cwd: cfDir,
    stdio: "inherit",
    env: { ...process.env, CI: "1", ...envExtra }
  });
}

async function resolveWorkerSubdomain(accountId) {
  try {
    const res = await cfApi(`/accounts/${accountId}/workers/subdomain`);
    if (res && res.subdomain) return res.subdomain;
  } catch (_) {}
  return null;
}

async function ensureWorkersSubdomain(accountId) {
  const existing = await resolveWorkerSubdomain(accountId);
  if (existing) {
    console.log(`Using existing workers.dev subdomain: ${existing}.workers.dev`);
    return existing;
  }

  const candidates = [
    process.env.CF_SUBDOMAIN,
    "thelaughingghost",
    "bili-cleaner",
    `bili-cleaner-${accountId.slice(0, 6)}`
  ].filter(Boolean);

  for (const candidate of candidates) {
    try {
      const res = await cfApi(`/accounts/${accountId}/workers/subdomain`, {
        method: "PUT",
        body: JSON.stringify({ subdomain: candidate })
      });
      const sub = (res && res.subdomain) || candidate;
      console.log(`Registered workers.dev subdomain: ${sub}.workers.dev`);
      return sub;
    } catch (err) {
      console.log(`Subdomain "${candidate}" unavailable (${err.message}), trying next...`);
    }
  }
  throw new Error("Could not register a workers.dev subdomain automatically.");
}

const SEGMENT_COLUMN_MIGRATIONS = [
  { name: "locked", ddl: "ALTER TABLE segments ADD COLUMN locked INTEGER NOT NULL DEFAULT 0" },
  { name: "submitter_hash", ddl: "ALTER TABLE segments ADD COLUMN submitter_hash TEXT NOT NULL DEFAULT ''" },
  { name: "ip_hash", ddl: "ALTER TABLE segments ADD COLUMN ip_hash TEXT NOT NULL DEFAULT ''" }
];

async function queryD1(accountId, databaseId, sql) {
  const result = await cfApi(`/accounts/${accountId}/d1/database/${databaseId}/query`, {
    method: "POST",
    body: JSON.stringify({ sql })
  });
  return (Array.isArray(result) && result[0]?.results) || [];
}

async function migrateExistingD1Columns(accountId, databaseId) {
  const columns = await queryD1(accountId, databaseId, "PRAGMA table_info(segments)");
  if (columns.length === 0) {
    return;
  }
  const existing = new Set(columns.map((c) => c.name));
  for (const col of SEGMENT_COLUMN_MIGRATIONS) {
    if (!existing.has(col.name)) {
      console.log(`Migrating D1 segments table: adding column "${col.name}"...`);
      await queryD1(accountId, databaseId, col.ddl);
    }
  }
}

async function main() {
  if (!fs.existsSync(shardsManifest)) {
    console.log("Building 256 archive edge shards...");
    execFileSync("python3", [path.join(__dirname, "build-shards.py")], { stdio: "inherit" });
  }

  const accountId = await resolveAccountId();
  console.log(`Using Cloudflare Account ID: ${accountId}`);

  const dbId = await ensureD1Database(accountId);
  writeWranglerConfigWithD1(dbId);

  console.log("Checking D1 column migrations...");
  await migrateExistingD1Columns(accountId, dbId);

  console.log("Applying D1 schema...");
  runWrangler(["d1", "execute", DB_NAME, "--remote", "--file=schema.sql"], {
    CLOUDFLARE_ACCOUNT_ID: accountId
  });

  const subdomain = await ensureWorkersSubdomain(accountId);

  console.log("Deploying Cloudflare Worker + 256 Edge Shards...");
  runWrangler(["deploy"], { CLOUDFLARE_ACCOUNT_ID: accountId });

  const workerUrl = `https://bili-cleaner.${subdomain}.workers.dev`;
  console.log(`\nLive Node URL: ${workerUrl}`);
  console.log(`Health check:  ${workerUrl}/health`);
}

main().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
