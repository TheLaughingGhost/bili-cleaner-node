# Chrome Web Store Submission Kit - Bili-Cleaner

Complete copy-and-paste submission kit for publishing **Bili-Cleaner** (`v1.0.0`) at https://chrome.google.com/webstore/devconsole.

---

## 1. Package Upload
- **File:** `bili-cleaner-chrome-v1.0.0.zip` (Manifest V3, `manifest.json` at zip root, version `1.0.0`)

## 2. Store Listing Tab
- **Name:** `Bili-Cleaner`
- **Summary (<= 132 chars):**  
  `Skip video sponsor segments, intros, and outros while cleaning feed ads, comments, and UI clutter on Bilibili.`
- **Category:** `Productivity`
- **Language:** `English`
- **Homepage URL:** `https://github.com/TheLaughingGhost/bili-cleaner`
- **Support URL:** `https://github.com/TheLaughingGhost/bili-cleaner/issues`

### Detailed Description
```
Bili-Cleaner is an open-source (GPL-3.0) Chrome extension combining community-driven video segment skipping with a fast, customizable UI elements cleaner and player toolkit.

Key Features:
- Video Fragments Skipper: Automatically skips or mutes sponsor reads, intros, outros, self-promotions, interaction reminders, filler, and highlights via a federated Cloudflare Workers + D1 edge node (312,000+ videos / 464,000+ segments).
- UI Elements Cleaner: Independently toggle CSS cleaners for sponsored/ad feed cards, video-page clutter, top-bar promotional popovers, compact dynamic feed layout, and search-bar trending placeholders.
- Content Filters & Custom Block Patterns: Event-driven MutationObserver + Shadow DOM filtering for spam comments, dynamic statuses, short videos (<30s configurable), video titles, and uploaders, with a live regex pattern editor.
- Frame-by-Frame Player Stepper: Press Comma (,) or Period (.) to step backward or forward frame-by-frame with configurable FPS.
- Clean Preferences UI: Toggle every feature individually across Cleaner & Filters, Video Skipper, Interface, Shortcuts, and Server & Cache tabs with Auto/Light/Dark theme support.
```

### Graphic Assets (in `store-assets/`)
- **Store Icon (128x128):** `extension/icons/icon128.png`
- **Screenshot #1 (1280x800):** `store-assets/screenshot-1280x800.png`
- **Small Promo Tile (440x280):** `store-assets/promo-small-440x280.png`
- **Marquee Promo Tile (1400x560):** `store-assets/promo-marquee-1400x560.png`

---

## 3. Privacy Practices Tab (Exact Permission Justifications)

- **Privacy Policy URL:** `https://bili-cleaner.thelaughingghost.workers.dev/privacy`
- **Single Purpose Description:**  
  `Skips crowdsourced video segments (sponsors, intros, outros) and cleans promotional UI elements and spam comments on Bilibili video and feed pages.`

- **`storage` justification:**  
  `Stores user preferences (enabled skip categories, UI cleaner toggles, custom regex block patterns, custom server node URLs, and frame-stepper FPS) in chrome.storage.sync and local caches in chrome.storage.local.`

- **`scripting` justification:**  
  `Injects lightweight page-bridge helpers needed to synchronize playback timeline markers and player state on supported Bilibili pages.`

- **`webNavigation` (optional) justification:**  
  `Requested only when the user enables optional SPA navigation tracking for cross-page state synchronization.`

- **Host permissions (`https://*.bilibili.com/*`, `https://bili-cleaner.thelaughingghost.workers.dev/*` + optional `*://*/*`):**  
  `Runs content scripts on Bilibili pages to skip marked video segments and hide promotional UI clutter, queries the federated Cloudflare edge node using privacy-preserving 4-char SHA-256 video ID prefixes, and allows optional user-configured custom mirror servers.`

- **Remote Code:** `No, I am not using Remote code` (all JS/CSS is compiled and bundled inside the package via Webpack).

- **Data Usage Certification:**
  - Does NOT collect personally identifiable information, health, financial, authentication, or personal communication data.
  - Check all three Chrome Web Store limited-use certifications.

---

## 4. Automating Future Updates (`v1.0.1+`) via Chrome Web Store API v2
After completing the mandatory one-time initial submission in the Developer Dashboard (and lifting the local release freeze):
1. Copy your **Publisher ID** (from *Account*) and 32-character **Extension ID** (from the item URL).
2. Enable **Chrome Web Store API** in Google Cloud Console and mint OAuth credentials with scope `https://www.googleapis.com/auth/chromewebstore`.
3. Add GitHub Actions Repository Secrets on `TheLaughingGhost/bili-cleaner`:
   - `CWS_PUBLISHER_ID`
   - `CWS_ITEM_ID`
   - `CWS_CLIENT_ID`, `CWS_CLIENT_SECRET`, `CWS_REFRESH_TOKEN` (or `CWS_ACCESS_TOKEN`)
4. Re-enable release triggers in `.github/workflows/build-and-release.yml` and push a version tag (e.g. `v1.0.1`).
