#!/usr/bin/env node
/**
 * Upload & publish an existing Chrome Web Store extension via Chrome Web Store API v2.
 *
 * Note: Google's Chrome Web Store API v2 does NOT support creating a brand-new item.
 * Perform the initial upload once in https://chrome.google.com/webstore/devconsole
 * to obtain CWS_PUBLISHER_ID and CWS_ITEM_ID, then use this script for all updates.
 *
 * Auth options (provide either):
 *   1) CWS_ACCESS_TOKEN
 *   2) CWS_CLIENT_ID + CWS_CLIENT_SECRET + CWS_REFRESH_TOKEN
 */
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const defaultZip = path.resolve(__dirname, "..", "dist", "bili-cleaner-lite-mv3.zip");

async function getAccessToken() {
  if (process.env.CWS_ACCESS_TOKEN) return process.env.CWS_ACCESS_TOKEN;

  const clientId = process.env.CWS_CLIENT_ID;
  const clientSecret = process.env.CWS_CLIENT_SECRET;
  const refreshToken = process.env.CWS_REFRESH_TOKEN;
  if (!clientId || !clientSecret || !refreshToken) {
    throw new Error(
      "Provide CWS_ACCESS_TOKEN, or CWS_CLIENT_ID + CWS_CLIENT_SECRET + CWS_REFRESH_TOKEN."
    );
  }

  const resp = await fetch("https://oauth2.googleapis.com/token", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      client_id: clientId,
      client_secret: clientSecret,
      refresh_token: refreshToken,
      grant_type: "refresh_token"
    })
  });
  const data = await resp.json();
  if (!resp.ok || !data.access_token) {
    throw new Error(`OAuth token refresh failed: ${JSON.stringify(data)}`);
  }
  return data.access_token;
}

async function main() {
  const publisherId = process.env.CWS_PUBLISHER_ID;
  const itemId = process.env.CWS_ITEM_ID;
  const zipPath = process.argv[2] ? path.resolve(process.argv[2]) : defaultZip;
  const shouldPublish = process.env.CWS_UPLOAD_ONLY !== "1";

  if (!publisherId || !itemId) {
    throw new Error("Missing CWS_PUBLISHER_ID or CWS_ITEM_ID.");
  }
  if (!fs.existsSync(zipPath)) {
    throw new Error(`Extension zip not found: ${zipPath} (run npm run pack first)`);
  }

  const token = await getAccessToken();
  const itemPath = `publishers/${encodeURIComponent(publisherId)}/items/${encodeURIComponent(itemId)}`;

  console.log(`Uploading ${path.basename(zipPath)} to Chrome Web Store API v2...`);
  const zipBytes = fs.readFileSync(zipPath);
  const uploadResp = await fetch(`https://chromewebstore.googleapis.com/upload/v2/${itemPath}:upload`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${token}`,
      "Content-Type": "application/zip"
    },
    body: zipBytes
  });
  const uploadData = await uploadResp.json();
  if (!uploadResp.ok) {
    throw new Error(`Upload failed (${uploadResp.status}): ${JSON.stringify(uploadData)}`);
  }
  console.log("Upload result:", JSON.stringify(uploadData, null, 2));

  if (!shouldPublish) {
    console.log("CWS_UPLOAD_ONLY=1 set; skipping publish.");
    return;
  }

  console.log("Submitting item for review via API v2...");
  const publishResp = await fetch(`https://chromewebstore.googleapis.com/v2/${itemPath}:publish`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${token}`,
      "Content-Type": "application/json"
    },
    body: JSON.stringify({ publishType: "DEFAULT_PUBLISH" })
  });
  const publishData = await publishResp.json();
  if (!publishResp.ok) {
    throw new Error(`Publish failed (${publishResp.status}): ${JSON.stringify(publishData)}`);
  }
  console.log("Publish result:", JSON.stringify(publishData, null, 2));
}

main().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
