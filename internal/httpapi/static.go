package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const fallbackIndexHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>Bili-Cleaner · Go Federated Node</title>
  <style>
    body {
      margin: 0;
      min-height: 100vh;
      display: grid;
      place-items: center;
      background: #0b111d;
      color: #e2e8f0;
      font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
      padding: 24px;
    }
    .card {
      max-width: 600px;
      width: 100%;
      background: #0f172a;
      border: 1px solid rgba(34, 211, 238, 0.35);
      border-radius: 12px;
      padding: 24px;
      box-shadow: 0 12px 40px rgba(0, 0, 0, 0.45);
    }
    h1 { margin: 0 0 8px; color: #22d3ee; font-size: 20px; }
    p { margin: 0 0 16px; color: #94a3b8; font-size: 13px; line-height: 1.6; }
    code { color: #38bdf8; }
    a { color: #38bdf8; }
    pre {
      background: #0b111d;
      border: 1px solid #1e293b;
      border-radius: 8px;
      padding: 12px;
      font-size: 12px;
      overflow-x: auto;
      color: #cbd5e1;
    }
  </style>
</head>
<body>
  <div class="card">
    <h1>Bili-Cleaner · Go Federated Node</h1>
    <p>High-performance Go + SQLite WAL federated node serving both the native BilibiliSponsorBlock v0.18 protocol and LaughingGhost REST v1. Configure this origin in the Bili-Cleaner extension under <code>Options -&gt; Advanced</code>. Privacy policy: <a href="/privacy">/privacy</a>.</p>
    <pre id="stats">Loading /health ...</pre>
  </div>
  <script>
    fetch("/health")
      .then((r) => r.json())
      .then((d) => { document.getElementById("stats").textContent = JSON.stringify(d, null, 2); })
      .catch((e) => { document.getElementById("stats").textContent = "Error: " + e.message; });
  </script>
</body>
</html>
`

const fallbackPrivacyHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>Privacy Policy - Bili-Cleaner</title>
  <style>
    body {
      margin: 0;
      padding: 36px 20px;
      background: #0b111d;
      color: #e2e8f0;
      font-family: ui-sans-serif, system-ui, -apple-system, sans-serif;
      line-height: 1.65;
    }
    main {
      max-width: 720px;
      margin: 0 auto;
      background: #0f172a;
      border: 1px solid #1e293b;
      border-radius: 12px;
      padding: 28px 32px;
    }
    h1 { margin-top: 0; color: #22d3ee; font-size: 22px; }
    h2 { color: #f8fafc; font-size: 16px; margin-top: 22px; }
    p { color: #cbd5e1; font-size: 14px; }
    code { color: #38bdf8; }
  </style>
</head>
<body>
  <main>
    <h1>Privacy Policy - Bili-Cleaner</h1>
    <h2>1. Local-First Extension Storage</h2>
    <p>Your skip category actions, UI cleaner toggles, custom regex block patterns, frame-stepper FPS, and federated node URLs are stored locally in browser extension storage.</p>
    <h2>2. Privacy-Preserving Segment Lookups</h2>
    <p>When querying segments, the extension sends only a 4-character SHA-256 hash prefix of the public video ID (k-anonymity lookup). Submissions and votes transmit only the public video ID, timestamp range, category, and anonymous user ID.</p>
    <h2>3. Salted Vote Deduplication</h2>
    <p>This Go federated node deduplicates votes using a one-way salted SHA-256 hash; raw IP addresses are not persisted in SQLite. No cookies, accounts, or analytics trackers are used.</p>
  </main>
</body>
</html>
`

func (s *Server) serveStaticHTML(w http.ResponseWriter, filename, fallback string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	if s.staticDir != "" {
		clean := filepath.Clean(filename)
		if !strings.Contains(clean, "..") {
			fullPath := filepath.Join(s.staticDir, clean)
			if data, err := os.ReadFile(fullPath); err == nil {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(fallback))
}
