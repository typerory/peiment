#!/usr/bin/env bash
# deploy/setup.sh — One-shot Peiment VPS setup for Hostinger KVM Ubuntu
# Run as root (or with sudo) on a fresh Ubuntu server.
# Usage: sudo bash setup.sh

set -euo pipefail

REPO_URL="${PEIMENT_REPO_URL:-https://github.com/typerory/peiment.git}"
INSTALL_DIR="/opt/peiment"

echo "==> Peiment VPS setup starting..."

# ── 1. System packages ────────────────────────────────────────────────────────
echo "==> Updating apt and installing dependencies..."
apt-get update -y
apt-get install -y \
    curl \
    ca-certificates \
    gnupg \
    lsb-release \
    git \
    nginx \
    certbot \
    python3-certbot-nginx

# ── 2. Docker ─────────────────────────────────────────────────────────────────
if ! command -v docker &>/dev/null; then
    echo "==> Installing Docker..."
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg \
        | gpg --dearmor -o /etc/apt/keyrings/docker.gpg
    chmod a+r /etc/apt/keyrings/docker.gpg
    echo \
      "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.gpg] \
      https://download.docker.com/linux/ubuntu $(lsb_release -cs) stable" \
      > /etc/apt/sources.list.d/docker.list
    apt-get update -y
    apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
    systemctl enable --now docker
else
    echo "==> Docker already installed, skipping."
fi

# ── 3. Clone / update repository ─────────────────────────────────────────────
if [ -d "$INSTALL_DIR/.git" ]; then
    echo "==> Updating existing repo at $INSTALL_DIR..."
    git -C "$INSTALL_DIR" pull --ff-only
else
    echo "==> Cloning repository to $INSTALL_DIR..."
    git clone "$REPO_URL" "$INSTALL_DIR"
fi

# ── 4. Environment file ───────────────────────────────────────────────────────
cd "$INSTALL_DIR"

if [ ! -f .env ]; then
    echo "==> Creating .env from .env.example..."
    cp .env.example .env
    echo ""
    echo "  *** ACTION REQUIRED ***"
    echo "  Edit $INSTALL_DIR/.env and fill in:"
    echo "    PEIMENT_DASHBOARD_TOKEN  (run: openssl rand -hex 32)"
    echo "    STRIPE_API_KEY           (from your Stripe dashboard)"
    echo "    POSTGRES_PASSWORD        (run: openssl rand -hex 24)"
    echo ""
    echo "  Then re-run: sudo bash $INSTALL_DIR/deploy/setup.sh"
    echo ""
    exit 0
fi

# ── 5. Install nginx config ───────────────────────────────────────────────────
echo "==> Installing nginx config..."
cp "$INSTALL_DIR/deploy/nginx.conf" /etc/nginx/sites-available/peiment
ln -sf /etc/nginx/sites-available/peiment /etc/nginx/sites-enabled/peiment
rm -f /etc/nginx/sites-enabled/default
nginx -t
systemctl enable --now nginx
systemctl reload nginx

# ── 6. Build and start services ───────────────────────────────────────────────
echo "==> Building and starting Peiment services..."
cd "$INSTALL_DIR"
docker compose pull --ignore-buildable 2>/dev/null || true
docker compose up -d --build

# ── 7. Systemd service (restart on reboot) ────────────────────────────────────
echo "==> Installing systemd service..."
cat > /etc/systemd/system/peiment.service <<EOF
[Unit]
Description=Peiment payment proxy
Requires=docker.service
After=docker.service network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
WorkingDirectory=$INSTALL_DIR
ExecStart=/usr/bin/docker compose up -d --build
ExecStop=/usr/bin/docker compose down
TimeoutStartSec=120

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable peiment

# ── 8. Health check ───────────────────────────────────────────────────────────
echo "==> Waiting for services to come up..."
sleep 10
if curl -sf http://localhost:8080/health > /dev/null; then
    echo "==> Proxy health check: OK"
else
    echo "==> WARNING: Proxy health check failed — check 'docker compose logs peiment'"
fi
if curl -sf http://localhost:8081/health > /dev/null; then
    echo "==> Dashboard health check: OK"
else
    echo "==> WARNING: Dashboard health check failed — check 'docker compose logs peiment'"
fi

echo ""
echo "==> Setup complete!"
echo "    Proxy:     http://localhost:8080"
echo "    Dashboard: http://localhost:8081"
echo "    Logs:      docker compose -f $INSTALL_DIR/docker-compose.yml logs -f"
