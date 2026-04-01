# Deploying Peiment to Hostinger VPS

This guide is written for a non-developer. Follow each step in order.

---

## What you need before you start

| Item | Where to get it |
|------|-----------------|
| Hostinger KVM Ubuntu VPS (any size) | Your Hostinger account |
| SSH access to the VPS | Hostinger hPanel → VPS → SSH details |
| A domain pointing at the VPS IP | Your DNS provider |
| Your Stripe secret key (`sk_live_...`) | [Stripe Dashboard → Developers → API keys](https://dashboard.stripe.com/apikeys) |

---

## Step 1 — SSH into your VPS

Open a terminal (Mac: Terminal app, Windows: PowerShell or PuTTY) and run:

```bash
ssh root@YOUR_VPS_IP_ADDRESS
```

Replace `YOUR_VPS_IP_ADDRESS` with the IP shown in Hostinger hPanel.

---

## Step 2 — Run the setup script

This installs Docker, Nginx, and clones the Peiment repository.

```bash
curl -fsSL https://raw.githubusercontent.com/typerory/peiment/main/deploy/setup.sh | sudo bash
```

The first run will create a `.env` file and then stop, asking you to fill it in. That's normal — continue to Step 3.

---

## Step 3 — Set your environment variables

Open the env file in a text editor:

```bash
nano /opt/peiment/.env
```

Fill in these three required values (replace the placeholders):

```
PEIMENT_DASHBOARD_TOKEN=<paste a strong password here>
STRIPE_API_KEY=sk_live_...
POSTGRES_PASSWORD=<paste another strong password here>
```

**Tip — generate strong random passwords:**

```bash
openssl rand -hex 32   # use this output for PEIMENT_DASHBOARD_TOKEN
openssl rand -hex 24   # use this output for POSTGRES_PASSWORD
```

Save and exit the editor: press `Ctrl+O`, then `Enter`, then `Ctrl+X`.

---

## Step 4 — Start Peiment

Run setup again — this time it will build the Docker image and start all services:

```bash
sudo bash /opt/peiment/deploy/setup.sh
```

You should see `Proxy health check: OK` and `Dashboard health check: OK`.

---

## Step 5 — Verify it's running

```bash
# Check that the proxy responds
curl http://localhost:8080/health

# Check that the dashboard responds
curl http://localhost:8081/health
```

Both should return `{"status":"ok"}`.

---

## Step 6 — Set up HTTPS (free SSL certificate)

Make sure your domain's DNS A record points to the VPS IP address first, then run:

```bash
sudo certbot --nginx -d peiment.com -d www.peiment.com
```

Follow the prompts. Certbot will automatically configure HTTPS and set up auto-renewal.

---

## Day-to-day operations

| Task | Command |
|------|---------|
| View live logs | `docker compose -f /opt/peiment/docker-compose.yml logs -f` |
| Restart services | `sudo systemctl restart peiment` |
| Stop services | `sudo systemctl stop peiment` |
| Update to latest code | `cd /opt/peiment && git pull && sudo systemctl restart peiment` |
| Open a shell inside the container | `docker exec -it peiment-peiment-1 sh` |

---

## Accessing the dashboard

Once running, open your browser and go to:

```
https://peiment.com/dashboard/
```

When prompted, enter your `PEIMENT_DASHBOARD_TOKEN` as the password.

---

## Troubleshooting

**Services won't start:**
```bash
docker compose -f /opt/peiment/docker-compose.yml logs
```

**Port already in use:**
Check what is using port 8080 or 8081:
```bash
sudo lsof -i :8080
sudo lsof -i :8081
```

**Certbot fails:**
Make sure your domain's DNS is pointing at the VPS IP and the server is reachable on port 80 before running Certbot.
