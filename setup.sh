#!/usr/bin/env bash
set -e
echo "[*] Checking Node..."
node -v || { echo "install node first"; exit 1; }

echo "[*] Installing JS deps (only if needed)..."
cd "$(dirname "$0")"
[ -f package.json ] || npm init -y
# install common base + safe fallback
npm install --no-audit --no-fund http2-wrapper fake-useragent randomstring 2>/dev/null || true

echo "[*] Compiling Go files..."
if [ -f Slayer.go ]; then go build -o slayer Slayer.go; fi
if [ -f local_stresser.go ]; then go build -o local_stresser local_stresser.go; fi

echo "[*] Installing Python deps..."
pip install --quiet python-telegram-bot==20.7 requests aiohttp pysocks wget cloudscraper urllib3 scapy fake-useragent rich colorama || true

echo "[*] Done. Run: BOT_TOKEN=xxx python3 bot.py"
