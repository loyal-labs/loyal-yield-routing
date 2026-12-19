# Access and deploy the Loyal services on AWS

This guide is for the Loyal team. It covers how to sign in to AWS, reach the Loyal box, deploy, and read service state.

## Before you touch a service

`loyal-main` is the AWS box that runs every Loyal service. It replaced the two Hetzner boxes `loyal-workers` and `loyal-db-primary`, which are retired. Leave those two boxes untouched until the owner deletes them: do not start, stop, or change anything on them.

Run this command to see which side is live:

	deploy/aws/team.sh status

The first line reads `loyal-main is LIVE`.

## What you have

| Thing | Value |
|---|---|
| AWS account | `loyal`, id `026852303320`, region `us-east-1` |
| Sign-in user | `main@askloyal.com`, shared by the team |
| Role | `loyal-team-admin`, AdministratorAccess in the `loyal` account only |
| Sign-in page | https://ssoins-7223c74d180d2e32.portal.us-east-1.app.aws |
| Box (`loyal-main`) | `loyal-main`, r7g.2xlarge, arm64, Ubuntu 24.04, public address `100.57.84.125` (no public TCP/22; SSM-only admin/SSH) |
| Box (`loyal-agent-mcp`) | `loyal-agent-mcp`, t4g.small, arm64, Ubuntu 24.04, private-only (zero public IP, zero EIP, zero inbound SG rules; SSM-only) |
| Backups | S3 bucket `loyal-pgbackrest-v2-026852303320` (Object Lock Governance 30d, append-only role with zero `s3:DeleteObject`) |
| Audit log | CloudTrail trail `loyal-audit`, bucket `loyal-cloudtrail-026852303320` |

The role does not reach the `main` account, which holds robinX and mnemonic, or the management account. The owner holds the Hetzner project (the retired boxes), the Cloudflare DNS zone, and the 1Password Environments. Ask the owner for the `main@askloyal.com` password.

The user `main@askloyal.com` was created without a password. The first time, whoever holds that mailbox opens the sign-in page, chooses "Forgot password", and sets one. Share it through the team's password manager.

Every action you take with the role is recorded in `loyal-audit` under the shared user. Say in the team channel when you change something on the box.

## Sign in from your terminal

You need AWS CLI version 2 (`brew install awscli`), the Session Manager plugin (`brew install --cask session-manager-plugin`), and `python3`.

1. Set the region for a new profile named `loyal-team`.

		aws configure set region us-east-1 --profile loyal-team

2. Sign in. A browser opens. Sign in as `main@askloyal.com` and pick the role `loyal-team-admin`. A session lasts at most 12 hours, so expect to sign in once a day.

		aws login --profile loyal-team

3. Check the session and the box.

		deploy/aws/team.sh check

	The check prints four `ok` lines and exits 0. When the session is missing or points at another account, the error names the command to run.

`team.sh` defaults to `loyal-main` and the profile `loyal-team`. Pass `--box <name>` before the subcommand to target another box (for example `deploy/aws/team.sh --box loyal-agent-mcp check`), and set `LOYAL_AWS_PROFILE` to use a profile with another name.

## Reach the box

All admin access (`run`, `ssh`, `deploy`) runs over AWS Session Manager. Neither `loyal-main` nor `loyal-agent-mcp` exposes public TCP/22, and `team.sh` never requires a public IP address.

Run one command as root through Session Manager (needs no ssh key and no open port):

	deploy/aws/team.sh run 'systemctl is-active postgresql@18-main'

Open a shell as `ubuntu` over SSM ProxyCommand (`AWS-StartSSHSession`). The `ubuntu` user has `sudo` without a password.

	deploy/aws/team.sh ssh

Target the private MCP box with `--box loyal-agent-mcp`:

	deploy/aws/team.sh --box loyal-agent-mcp ssh

Run one command over ssh:

	deploy/aws/team.sh ssh 'sudo journalctl -u loyal-web -n 50 --no-pager'

`team.sh ssh` uses your key at `~/.ssh/id_ed25519.pub`. Set `LOYAL_SSH_PUBKEY` to use another key. On each call the script does three things:

- It reads the box's host key through Session Manager and pins that key under the instance id in `~/.ssh/known_hosts.<box>`.
- It sends your public key to the box with EC2 Instance Connect. The box accepts the key for 60 seconds.
- It connects to `ubuntu@<instance-id>` using `ProxyCommand aws ssm start-session --target %h --document-name AWS-StartSSHSession --parameters 'portNumber=%p'`.

No key of yours stays on the box, so there is no key list to maintain when someone joins or leaves.

Do not stop, terminate, or resize the instance, and do not edit its security group. `deploy/aws/box.sh loyal-main` owns those settings.

## Deploy

A merge to `main` is the deploy. The workflow `.github/workflows/production.yml` builds the changed services, connects to the live box over a WireGuard tunnel, and activates the release as root with a deploy key that only CI holds. You need write access to `loyal-labs/loyal-yield-routing`. You do not need AWS access to deploy.

The workflow finds the box through two settings of the GitHub environment `production`: the variable `LOYAL_WORKERS_HOST` and the secret `LOYAL_WORKERS_KNOWN_HOSTS`. Both name `loyal-main`.

### Deploy by hand

Deploy by hand only when the workflow cannot, and say so in the team channel first. The manual path takes one service at a time. Its services are `backyard`, `earn-max`, `retail`, `observer`, `telegram`, `web`, `admin` and `stats`. It deploys a commit that is already on `main` and that CI built and verified for that service. When the head of `main` changed no code of the service, `bun run deploy <service>` refuses with "no green Workers v2 verification". Then deploy the newest commit whose production run built that service. Find it with `gh run list --workflow production.yml` and read the build jobs of each run.

If a deploy is cut off while it is switching a service (the box loses power, or the activation is killed), the service can be left stopped. A rerun then refuses with "is inactive before the deploy" or "already runs <sha> (inactive)". That refusal is on purpose: a stopped engine is never started by a deploy, because the deploy cannot tell an interrupted switch from a service someone stopped deliberately. Check the team channel that nobody stopped it, read `sudo journalctl -u loyal-<service> -n 50 --no-pager` and the log in `/var/log/loyal-deploy/`, then start it by hand with `deploy/aws/team.sh run 'systemctl start loyal-<service>'` and rerun the deploy.

With your AWS sign-in, run it through `team.sh`:

	deploy/aws/team.sh deploy <service> [sha] [--migrations-applied] [--stopped]

`team.sh deploy` lets your key in with EC2 Instance Connect and opens one multiplexed SSM-tunneled ssh connection (`HostName <instance-id>`, `ProxyCommand aws ssm start-session ...`, `ControlMaster auto`, `ControlPersist yes`) to the box as `ubuntu`. Then it runs `scripts/deploy-workers.sh` (`bun run deploy`) over that connection. The connection is closed when the deploy ends. The `sha` defaults to the head of `main`.

If your machine has an ssh alias `loyal-main` that logs in to the box, run `bun run deploy <service> [sha] [flags]` directly. The script reads the alias name from `deploy/aws/boxes/loyal-main.conf`. To use another alias, set `LOYAL_WORKERS_SSH`.

The script reads the uid of the login. When the login is not root, every command that changes the box runs under `sudo -n`, and files are uploaded to a `/tmp` directory first. Before the first change it checks four things:

- The box has `cloudflared.service` enabled, which means it is the live box.
- The commit has a green verification on `main`.
- The release it replaces is the one the box is running now.
- The `migrations/` folder has not changed since that release. When it has, apply the migrations first, then rerun with `--migrations-applied`.

The `web`, `admin` and `stats` services take neither `--migrations-applied` nor `--stopped`. For `web`, run the command under `op run --env-file=.env.1password --` so that the build can read the public settings.

`LOYAL_DEPLOY_DRY_RUN=1` runs every read and check, then stops before the first change. For `web`, `admin` and `stats`, a dry run builds the binary on your machine and makes no change on the box.

`realtime` has no `bun run deploy` path; CI deploys it. See the realtime section of [`../hetzner/README.md`](../hetzner/README.md).

## Read service state on the box

These commands read state and are safe at any time.

| Question | Command on the box |
|---|---|
| Is a service up? | `systemctl status loyal-web` |
| What did a service log? | `sudo journalctl -u loyal-web -n 100 --no-pager` |
| Is the web app healthy? | `curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:10080/readyz` |
| Is Postgres up? | `systemctl is-active postgresql@18-main` |
| Which release is installed? | `ls -l /opt/loyal/releases` |

Health ports on `127.0.0.1`:

| Service | Port and path |
|---|---|
| `loyal-web` | `10080/readyz` |
| `loyal-admin` | `10081/readyz` |
| `loyal-stats` | `10082/readyz` |
| `loyal-telegram` | `10083/healthz` |
| `loyal-realtime` | `10000/readyz` |
| `loyal-observer` | `9101/metrics` |
| `loyal-retail` | `9102/metrics` |
| `loyal-backyard` | `9103/metrics` |

Postgres 18 listens on port 5432 on the box only. PgBouncer listens on port 6432 on the box only, and serves the apps. Open a database shell with `sudo -u postgres psql -d loyal_app`. The databases are `loyal_app`, `loyal_yield_prod`, and `kamino_timescale`.

Service settings are in `/etc/loyal`. Secrets are sealed systemd credentials in `/etc/credstore.encrypted` and are readable only by the unit that loads them.

Caddy on `loyal-main` serves two names:

- `realtime.askloyal.com`, the realtime API.
- `observability.askloyal.com`, the ClickStack dashboards.

## Where the rest is written

- [`README.md`](README.md) in this directory describes `box.sh`, the box configs, and the backup scripts.
- [`../hetzner/README.md`](../hetzner/README.md) describes the units, the tunnel, and the monitoring stack. It still names the Hetzner boxes where it describes their history.
- `deploy/aws/db/cutover.sh` and `deploy/aws/switch/s4-loyal.sh` ran the switch. The owner ran them. Do not run them with a team session.
