# Polywire `legacy-bridge` (Track 2 On-Demand UDS Plugin)

Transitional Track 2 Unix Domain Socket plugin covering all 33 Wave 2–4 legacy `copilot-api` protocols on Day 1 while maintaining **0 MB idle RAM** (`lifecycle: "on-demand"`, `idleTtlSeconds: 300`).

## Installation

Copy or symlink this directory into `<POLYWIRE_DATA_DIR>/plugins/legacy-bridge/` and trigger `POST /api/v1/plugins/reload` (or restart `polywire serve`).

## Environment Variables

- `POLYWIRE_LEGACY_COPILOT_API_URL` (optional): URL of a running `copilot-api` instance to delegate legacy protocol calls to. If unset, `legacy-bridge` falls back to forwarding to `connection.baseUrl`.
