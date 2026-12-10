# Chrome Web Store Submission Kit - Bili-Cleaner

Complete copy-and-paste submission kit for publishing **Bili-Cleaner** (`v1.0.0`) at https://chrome.google.com/webstore/devconsole.

---

## 1. Package Upload
- **File:** `bili-cleaner-chrome-v1.0.0.zip` from [Bili-Cleaner v1.0.0 Release](https://github.com/TheLaughingGhost/bili-cleaner/releases/tag/v1.0.0) (Manifest V3, `manifest.json` at zip root, version `1.0.0`)

## 2. Store Listing Tab
- **Name:** `Bili-Cleaner`
- **Summary (<= 132 chars):**  
  `Skip unwanted video segments automatically and keep Bilibili pages clean with granular visual toggles and local content filters.`
- **Category:** `Productivity`
- **Language:** `English`
- **Homepage URL:** `https://github.com/TheLaughingGhost/bili-cleaner`
- **Support URL:** `https://github.com/TheLaughingGhost/bili-cleaner/issues`

### Detailed Description
```text
Bili-Cleaner is an open-source (GPL-3.0) Chrome extension for Bilibili that skips unwanted video segments automatically and keeps Bilibili pages clean and focused.

Key Features:
- Video Cleaner: Automatically skips, mutes, or fast-forwards sponsor reads, intros, outros, self-promotions, interaction reminders, filler, and highlights. Includes 1-click built-in Bilibili chapter marking, Channel Whitelist management, and keyboard frame-by-frame stepping (, / .).
- UI Cleaner: 18 granular switches—each with a live visual preview—to hide promotional top-bar icons, search bar placeholders, homepage ad/course/promo cards, watch-page banners, and dynamic feed clutter, plus individual toggles for player toolbar icons.
- Content Cleaner & Blocking Rules: Automatically hides unwanted comments, dynamic feed posts, short videos below your duration threshold, and recommended videos by title or uploader using your custom blocking rules with a live rule tester.
- Bilingual & Adaptive Theme: Full English and Traditional Chinese (zh-TW) support with Auto, Light, and Dark themes.
- Privacy-First: All page cleanup and content filtering run locally with zero telemetry; segment lookups use 4-character SHA-256 video ID prefixes.
```

### Graphic Assets (in `store-assets/`)
- **Store Icon (128x128, shared):** `store-assets/icon-128x128.png`
- **English (`en`):**
  - **Screenshot #1 (1280x800, Dark — Page Elements):** `store-assets/screenshot-1280x800.png`
  - **Screenshot #2 (1280x800, Light — Page Elements):** `store-assets/screenshot-light-1280x800.png`
  - **Screenshot #3 (1280x800, Dark — Segment Skipping):** `store-assets/screenshot-skipper-1280x800.png`
  - **Small Promo Tile (440x280, Light):** `store-assets/promo-small-440x280.png`
  - **Marquee Promo Tile (1400x560, Light):** `store-assets/promo-marquee-1400x560.png`
- **Traditional Chinese (`zh-TW`):**
  - **Screenshot #1 (1280x800, Dark — Page Elements):** `store-assets/zh-TW/screenshot-1280x800.png`
  - **Screenshot #2 (1280x800, Light — Page Elements):** `store-assets/zh-TW/screenshot-light-1280x800.png`
  - **Screenshot #3 (1280x800, Dark — Segment Skipping):** `store-assets/zh-TW/screenshot-skipper-1280x800.png`
  - **Small Promo Tile (440x280, Light):** `store-assets/zh-TW/promo-small-440x280.png`
  - **Marquee Promo Tile (1400x560, Light):** `store-assets/zh-TW/promo-marquee-1400x560.png`

---

## 3. Privacy Practices Tab (Exact Permission Justifications)

- **Privacy Policy URL:** `https://bili-cleaner.thelaughingghost.workers.dev/privacy`
- **Single Purpose Description:**  
  `Automatically skips or mutes marked video segments (such as sponsors, intros, and outros) and lets users hide promotional UI elements and filter unwanted comments, posts, and recommended videos on Bilibili.`

- **Host permission justification (`https://*.bilibili.com/*`, `https://bili-cleaner.thelaughingghost.workers.dev/*`, optional `*://*/*`):**  
  `Host permissions for https://*.bilibili.com/* are required to run content scripts on Bilibili pages to hide user-selected UI clutter, filter matching content locally, display segment markers on the player timeline, and skip or mute matched segments. Host permission for https://bili-cleaner.thelaughingghost.workers.dev/* is used to fetch and submit crowdsourced segment timestamps using privacy-preserving 4-character SHA-256 video ID prefixes. Optional host permissions (*://*/*) are requested only when a user explicitly configures a custom primary or fallback segment server URL in settings.`

- **`scripting` justification:**  
  `Used to inject the bundled local page-helper script into Bilibili video pages so the extension can read video chapter/player metadata and synchronize timeline overlays with the Bilibili player. All scripts are locally bundled in the extension package; no remote code is executed.`

- **`storage` justification:**  
  `Used to persist user settings (skip categories, UI cleaner switches, custom blocking rules, channel whitelist, keyboard shortcuts, theme, language, and server preferences) via chrome.storage.sync and to store temporary segment response caches locally via chrome.storage.local.`

- **`webNavigation` (optional) justification:**  
  `Declared as an optional permission and only requested if needed to detect single-page navigation transitions on Bilibili video pages so segment overlays and page cleaners re-initialize cleanly when switching videos without a full page reload.`

- **Remote Code:** `No, I am not using Remote code` (all JS/CSS is compiled and bundled inside the package via Webpack).

- **Data Usage Certification:**
  - Leave all personal-data collection checkboxes unchecked (Bili-Cleaner collects no PII, browsing history, auth, financial, or communication data).
  - Check all three Chrome Web Store limited-use certifications.

---

## 4. Automating Future Updates (`v1.0.1+`) via Chrome Web Store API v2
After completing the mandatory one-time initial submission in the Developer Dashboard:
1. Copy your **Publisher ID** (from *Account*) and 32-character **Extension ID** (from the item URL).
2. Enable **Chrome Web Store API** in Google Cloud Console and mint OAuth credentials with scope `https://www.googleapis.com/auth/chromewebstore`.
3. Add GitHub Actions Repository Secrets on `TheLaughingGhost/bili-cleaner`:
   - `CWS_PUBLISHER_ID`
   - `CWS_ITEM_ID`
   - `CWS_CLIENT_ID`, `CWS_CLIENT_SECRET`, `CWS_REFRESH_TOKEN` (or `CWS_ACCESS_TOKEN`)
4. Trigger **Cut & Publish Extension Release** (`prepare-release.yml`) or push a `v1.0.1+` tag to build, release on GitHub, and submit to Chrome Web Store automatically.
